//go:build e2e

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	clientImage   = "t2s-e2e-client:latest"
	sshdImage     = "t2s-e2e-sshd:latest"
	debianImage   = "debian:13-slim"
	gostImage     = "ghcr.io/go-gost/gost:latest"
	singBoxImage  = "ghcr.io/sagernet/sing-box:latest"
	ssserverImage = "ghcr.io/shadowsocks/ssserver-rust:latest"
	chiselImage   = "ghcr.io/jpillora/chisel:latest"
)

type suite struct {
	t2sBin        string
	targetBin     string
	dnsProbe      string
	dnsForward    string
	ssServer      string
	dnsttServer   string
	loadGen       string
	containerWait time.Duration
}

var e2e *suite

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "t2s-e2e-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp dir: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)

	t2sBin := os.Getenv("T2S_BIN")
	if t2sBin == "" {
		t2sBin, err = filepath.Abs(filepath.Join("..", "bin", "t2s"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve t2s binary: %v\n", err)
			return 1
		}
	} else {
		t2sBin, err = filepath.Abs(t2sBin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve T2S_BIN: %v\n", err)
			return 1
		}
	}
	if st, err := os.Stat(t2sBin); err != nil || st.IsDir() {
		if err == nil {
			err = errors.New("is a directory")
		}
		fmt.Fprintf(os.Stderr, "t2s binary %s not found (%v); run task build first\n", t2sBin, err)
		return 1
	}

	if _, err := dockerOutput(2*time.Minute, "version", "--format", "{{.Server.Version}}"); err != nil {
		fmt.Fprintf(os.Stderr, "docker is not available: %v\n", err)
		return 1
	}

	if out, err := dockerOutput(5*time.Minute, "build", "-q", "-t", clientImage, "-f", "testdata/client.Dockerfile", "testdata"); err != nil {
		fmt.Fprintf(os.Stderr, "build client image: %v\n%s\n", err, out)
		return 1
	}
	if out, err := dockerOutput(5*time.Minute, "build", "-q", "-t", sshdImage, "-f", "testdata/sshd.Dockerfile", "testdata"); err != nil {
		fmt.Fprintf(os.Stderr, "build sshd image: %v\n%s\n", err, out)
		return 1
	}

	targetBin := filepath.Join(dir, "target")
	if out, err := goBuild(targetBin, "./testdata/target"); err != nil {
		fmt.Fprintf(os.Stderr, "build target: %v\n%s\n", err, out)
		return 1
	}

	dnsProbe := filepath.Join(dir, "dnsprobe")
	if out, err := goBuild(dnsProbe, "./testdata/dnsprobe"); err != nil {
		fmt.Fprintf(os.Stderr, "build dnsprobe: %v\n%s\n", err, out)
		return 1
	}

	dnsForward := filepath.Join(dir, "dnsforward")
	if out, err := goBuild(dnsForward, "./testdata/dnsforward"); err != nil {
		fmt.Fprintf(os.Stderr, "build dnsforward: %v\n%s\n", err, out)
		return 1
	}

	ssServer := filepath.Join(dir, "ssserver")
	if out, err := goBuild(ssServer, "./testdata/ssserver"); err != nil {
		fmt.Fprintf(os.Stderr, "build ssserver: %v\n%s\n", err, out)
		return 1
	}

	dnsttServer := filepath.Join(dir, "dnstt-server")
	if out, err := goBuild(dnsttServer, "www.bamsoftware.com/git/dnstt.git/dnstt-server"); err != nil {
		fmt.Fprintf(os.Stderr, "build dnstt-server: %v\n%s\n", err, out)
		return 1
	}

	loadGen := filepath.Join(dir, "loadgen")
	if out, err := goBuild(loadGen, "./testdata/loadgen"); err != nil {
		fmt.Fprintf(os.Stderr, "build loadgen: %v\n%s\n", err, out)
		return 1
	}

	e2e = &suite{
		t2sBin:        t2sBin,
		targetBin:     targetBin,
		dnsProbe:      dnsProbe,
		dnsForward:    dnsForward,
		ssServer:      ssServer,
		dnsttServer:   dnsttServer,
		loadGen:       loadGen,
		containerWait: 45 * time.Second,
	}
	return m.Run()
}

func goBuild(output, pkg string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", output, pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func dockerOutput(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func mustDocker(t testing.TB, args ...string) string {
	t.Helper()
	out, err := dockerOutput(2*time.Minute, args...)
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func ignoreDocker(args ...string) {
	_, _ = dockerOutput(20*time.Second, args...)
}

func randomSuffix() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func newName(prefix, label string) string {
	return fmt.Sprintf("t2s-e2e-%s-%s-%s", prefix, label, randomSuffix())
}

func newNetwork(t testing.TB, label string) string {
	t.Helper()
	name := newName("net", label)
	mustDocker(t, "network", "create", "--driver", "bridge", name)
	t.Cleanup(func() { ignoreDocker("network", "rm", name) })
	return name
}

func startContainer(t testing.TB, name, image, network string, opts []string, cmd ...string) {
	t.Helper()
	args := []string{"run", "-d", "--name", name, "--network", network}
	args = append(args, opts...)
	args = append(args, image)
	args = append(args, cmd...)
	mustDocker(t, args...)
	t.Cleanup(func() { ignoreDocker("rm", "-f", name) })
}

func connectNetwork(t testing.TB, name, network string) {
	t.Helper()
	mustDocker(t, "network", "connect", network, name)
}

func containerIP(t testing.TB, name, network string) string {
	t.Helper()
	format := fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, network)
	ip := mustDocker(t, "inspect", "-f", format, name)
	if net.ParseIP(ip) == nil {
		t.Fatalf("container %s has invalid IP %q on network %s", name, ip, network)
	}
	return ip
}

func containerRunning(t testing.TB, name string) bool {
	t.Helper()
	out, err := dockerOutput(10*time.Second, "inspect", "-f", "{{.State.Running}}", name)
	return err == nil && out == "true"
}

func waitTCP(t testing.TB, ip string, port int, timeout time.Duration, logs ...string) {
	t.Helper()
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		lastErr = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s: %v%s", addr, lastErr, formatLogs(logs))
}

func waitLog(t testing.TB, container, substr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastLogs string
	for time.Now().Before(deadline) {
		out, err := dockerOutput(10*time.Second, "logs", container)
		if err == nil || out != "" {
			lastLogs = out
			if strings.Contains(out, substr) {
				return
			}
		}
		if !containerRunning(t, container) {
			t.Fatalf("container %s exited before logging %q%s", container, substr, formatLogs([]string{container}))
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in %s logs\n%s", substr, container, lastLogs)
}

func waitTunnel(t testing.TB, client, targetURL, expectedIP string, timeout time.Duration, logs ...string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		out, err := dockerOutput(10*time.Second, "exec", client, "ip", "route", "show", "default")
		if err == nil && strings.Contains(out, "dev tun0") {
			break
		}
		if !containerRunning(t, client) {
			t.Fatalf("t2s client exited before installing tunnel route%s", formatLogs(logs))
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for default route via tun0: %v\n%s%s", err, out, formatLogs(logs))
		}
		time.Sleep(100 * time.Millisecond)
	}

	want := "ok " + expectedIP
	var lastOut string
	var lastErr error
	for time.Now().Before(deadline) {
		out, err := dockerOutput(15*time.Second, "exec", client, "curl", "-fsS",
			"--connect-timeout", "3", "--max-time", "5", targetURL)
		lastOut, lastErr = out, err
		if err == nil && strings.TrimSpace(out) == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("HTTP request through tunnel failed: want %q, got %q (err=%v)%s",
		want, lastOut, lastErr, formatLogs(logs))
}

func formatLogs(containers []string) string {
	if len(containers) == 0 {
		return ""
	}
	var b strings.Builder
	for _, name := range containers {
		out, _ := dockerOutput(10*time.Second, "logs", name)
		fmt.Fprintf(&b, "\n--- docker logs %s ---\n%s", name, out)
	}
	return b.String()
}

func writeConfig(t testing.TB, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func startClient(t testing.TB, network, configPath string, extraMounts ...string) string {
	t.Helper()
	return startClientWith(t, network, configPath, nil, extraMounts...)
}

func startClientWith(t testing.TB, network, configPath string, extraOpts []string, extraMounts ...string) string {
	t.Helper()
	name := newName("client", "t2s")
	opts := []string{
		"--cap-add", "NET_ADMIN",
		"--device", "/dev/net/tun",
		"-v", configPath + ":/etc/t2s/config.yaml:ro",
		"-v", e2e.t2sBin + ":/usr/local/bin/t2s:ro",
	}
	opts = append(opts, extraOpts...)
	for _, mount := range extraMounts {
		opts = append(opts, "-v", mount)
	}
	startContainer(t, name, clientImage, network, opts,
		"t2s", "serve", "--config", "/etc/t2s/config.yaml", "--level", "debug")
	return name
}

func startTarget(t testing.TB, network string, certDirs ...string) (string, string) {
	t.Helper()
	name := newName("target", "http")
	opts := []string{"--cap-add", "NET_ADMIN", "-v", e2e.targetBin + ":/target:ro"}
	args := []string{"/target"}
	if len(certDirs) > 0 && certDirs[0] != "" {
		opts = append(opts, "-v", certDirs[0]+":/certs:ro")
		args = append(args, "-cert", "/certs/server.crt", "-key", "/certs/server.key")
	}
	startContainer(t, name, clientImage, network, opts, args...)
	ip := containerIP(t, name, network)
	waitTCP(t, ip, 8080, 15*time.Second, name)
	return name, ip
}

func baseConfig(proxyYAML, route, backendYAML string) string {
	return configWithDNS(proxyYAML, route, backendYAML, "dns:\n  enable: false\n")
}

func configWithDNS(proxyYAML, route, backendYAML, dnsYAML string) string {
	return fmt.Sprintf(`proxy:
%s
interface:
  device: tun0
  exclude: []
  custom_routes:
    - %s
  metric: 512
  sleep: 0
%s
%s`, proxyYAML, route, backendYAML, dnsYAML)
}

func waitProbe(t testing.TB, client, want string, timeout time.Duration, logs []string, args ...string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastOut string
	var lastErr error
	dockerArgs := append([]string{"exec", client, "dnsprobe"}, args...)
	for time.Now().Before(deadline) {
		out, err := dockerOutput(15*time.Second, dockerArgs...)
		lastOut, lastErr = out, err
		if err == nil && strings.TrimSpace(out) == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("DNS probe %v failed: want %q, got %q (err=%v)%s",
		args, want, lastOut, lastErr, formatLogs(logs))
}

func waitLookup(t testing.TB, client, name, server, want string, timeout time.Duration, logs ...string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastOut string
	var lastErr error
	for time.Now().Before(deadline) {
		out, err := dockerOutput(15*time.Second, "exec", client, "nslookup", "-type=A", name, server)
		lastOut, lastErr = out, err
		if err == nil && strings.Contains(out, want) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("DNS lookup %s via %s failed: want %q, got %q (err=%v)%s",
		name, server, want, lastOut, lastErr, formatLogs(logs))
}

func writeAuthorizedKeys(t testing.TB, publicKey string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "authorized_keys"), []byte(publicKey+"\n"), 0o600); err != nil {
		t.Fatalf("write authorized_keys: %v", err)
	}
	return dir
}

// sshdRunScript starts sshd in the foreground as root on port 2222 using the
// authorized_keys mounted at /keys.
const sshdRunScript = `mkdir -p /root/.ssh /run/sshd &&
cp /keys/authorized_keys /root/.ssh/authorized_keys &&
chmod 700 /root/.ssh && chmod 600 /root/.ssh/authorized_keys &&
sed -i 's/^root:[^:]*:/root::/' /etc/shadow &&
ssh-keygen -q -t ed25519 -N "" -f /tmp/hostkey &&
exec /usr/sbin/sshd -D -e -f /dev/null -p 2222 -h /tmp/hostkey \
  -o PermitRootLogin=yes -o PubkeyAuthentication=yes \
  -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no \
  -o UsePAM=no -o PermitTunnel=yes -o AllowTcpForwarding=yes -o PidFile=none`

func interfaceForIP(t testing.TB, container, ip string) string {
	t.Helper()
	out := mustDocker(t, "exec", container, "ip", "-o", "-4", "addr", "show")
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[2] == "inet" && strings.HasPrefix(fields[3], ip+"/") {
			return strings.TrimSuffix(fields[1], ":")
		}
	}
	t.Fatalf("container %s has no interface with IP %s:\n%s", container, ip, out)
	return ""
}

func makeSSHKey(t testing.TB) (keyPath, publicKey string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ssh key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal ssh private key: %v", err)
	}
	keyPath = filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write ssh private key: %v", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("create ssh public key: %v", err)
	}
	return keyPath, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

func makeTestCert(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "t2s e2e CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "dns.test"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"dns.test", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}

	writeFile := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeFile("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	writeFile("server.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))
	writeFile("server.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	return dir
}

func makeDNSTTKey(t testing.TB) (keyDir, pubkey string) {
	t.Helper()
	keyDir = t.TempDir()
	privPath := filepath.Join(keyDir, "server.key")
	pubPath := filepath.Join(keyDir, "server.pub")
	cmd := exec.Command(e2e.dnsttServer, "-gen-key", "-privkey-file", privPath, "-pubkey-file", pubPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate dnstt key: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatalf("read dnstt pubkey: %v", err)
	}
	return keyDir, strings.TrimSpace(string(pub))
}
