//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type loadResult struct {
	ReadBytes  uint64  `json:"read_bytes"`
	WriteBytes uint64  `json:"write_bytes"`
	Seconds    float64 `json:"seconds"`
	MiBPerSec  float64 `json:"mib_per_sec"`
}

func startLoadClient(t testing.TB, network, configPath, profileName string, extraMounts ...string) string {
	t.Helper()
	name := newName("bench-client", "t2s")
	opts := []string{
		"--cap-add", "NET_ADMIN",
		"--device", "/dev/net/tun",
		"-v", configPath + ":/etc/t2s/config.yaml:ro",
		"-v", e2e.t2sBin + ":/usr/local/bin/t2s:ro",
		"-v", e2e.loadGen + ":/loadgen:ro",
	}
	args := []string{"t2s", "serve", "--config", "/etc/t2s/config.yaml", "--level", "error"}
	if dir := os.Getenv("T2S_LOAD_PROFILE_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create profile dir: %v", err)
		}
		opts = append(opts, "-v", dir+":/profile")
		args = append(args, "--cpuprofile", filepath.Join("/profile", profileName+".pb.gz"))
	}
	for _, mount := range extraMounts {
		opts = append(opts, "-v", mount)
	}
	startContainer(t, name, clientImage, network, opts, args...)
	return name
}

func readT2sCPUSeconds(t testing.TB, client string) float64 {
	t.Helper()
	out := mustDocker(t, "exec", client, "cat", "/proc/1/stat")
	idx := strings.LastIndexByte(out, ')')
	if idx < 0 || idx+1 >= len(out) {
		t.Fatalf("parse /proc/1/stat: %q", out)
	}
	fields := strings.Fields(out[idx+1:])
	if len(fields) < 13 {
		t.Fatalf("parse /proc/1/stat fields: %q", out)
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		t.Fatalf("parse utime: %v", err)
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		t.Fatalf("parse stime: %v", err)
	}
	return float64(utime+stime) / 100
}

func runLoadBenchmark(b *testing.B, client, targetIP, profileName string, logs []string) {
	b.Helper()
	cpuBefore := readT2sCPUSeconds(b, client)
	out := mustDocker(b, "exec", client, "/loadgen",
		"-addr", targetIP+":9090",
		"-conns", "32",
		"-duration", "8s",
	)
	cpuAfter := readT2sCPUSeconds(b, client)

	var res loadResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		b.Fatalf("parse loadgen output %q: %v%s", out, err, formatLogs(logs))
	}
	if res.ReadBytes == 0 || res.Seconds <= 0 {
		b.Fatalf("loadgen returned no traffic: %+v%s", res, formatLogs(logs))
	}
	if os.Getenv("T2S_LOAD_PROFILE_DIR") != "" {
		if stopOut, err := dockerOutput(30*time.Second, "stop", "-t", "15", client); err != nil {
			b.Fatalf("stop profiled client: %v\n%s", err, stopOut)
		}
	}

	cpuSeconds := cpuAfter - cpuBefore
	cpuPercent := cpuSeconds / res.Seconds * 100
	cpuEfficiency := res.MiBPerSec / cpuSeconds
	b.ReportMetric(res.MiBPerSec, "MiB/s")
	b.ReportMetric(cpuPercent, "t2s-cpu%")
	b.ReportMetric(cpuEfficiency, "MiB/cpu-s")
	b.Logf("%s: %.1f MiB/s, sent=%.1f MiB, t2s cpu=%.3fs (%.0f%%), %.1f MiB/cpu-s",
		profileName, res.MiBPerSec, float64(res.WriteBytes)/(1024*1024), cpuSeconds, cpuPercent, cpuEfficiency)
}

func BenchmarkSocksLoad(b *testing.B) {
	clientNet := newNetwork(b, "bench-socks-client")
	targetNet := newNetwork(b, "bench-socks-target")
	targetName, targetIP := startTarget(b, targetNet)

	proxyName := newName("bench-socks", "proxy")
	startContainer(b, proxyName, gostImage, clientNet, nil, "-L", "socks5://user:pass@:1080")
	connectNetwork(b, proxyName, targetNet)
	proxyClientIP := containerIP(b, proxyName, clientNet)
	proxyTargetIP := containerIP(b, proxyName, targetNet)
	waitTCP(b, proxyClientIP, 1080, 20*time.Second, proxyName)

	backend := fmt.Sprintf(`socks:
  proto: socks5
  username: user
  password: pass
  host: %s
  port: 1080
  args: ""`, proxyClientIP)
	cfg := writeConfig(b, baseConfig("  type: socks", proxyClientIP+"/32 dev eth0", backend))
	clientName := startLoadClient(b, clientNet, cfg, "socks")

	logs := []string{clientName, proxyName, targetName}
	waitTunnel(b, clientName,
		fmt.Sprintf("http://%s:8080/", targetIP),
		proxyTargetIP, e2e.containerWait, logs...)

	b.ResetTimer()
	runLoadBenchmark(b, clientName, targetIP, "socks", logs)
	b.StopTimer()
}

func BenchmarkSSHLoad(b *testing.B) {
	clientNet := newNetwork(b, "bench-ssh-client")
	targetNet := newNetwork(b, "bench-ssh-target")
	targetName, targetIP := startTarget(b, targetNet)

	keyPath, publicKey := makeSSHKey(b)
	keyDir := writeAuthorizedKeys(b, publicKey)

	sshName := newName("bench-ssh", "server")
	opts := []string{
		"--entrypoint", "sh",
		"-v", keyDir + ":/keys:ro",
	}
	startContainer(b, sshName, sshdImage, clientNet, opts, "-c", sshdRunScript)
	connectNetwork(b, sshName, targetNet)
	sshClientIP := containerIP(b, sshName, clientNet)
	sshTargetIP := containerIP(b, sshName, targetNet)
	waitTCP(b, sshClientIP, 2222, 30*time.Second, sshName)

	backend := fmt.Sprintf(`ssh:
  username: root
  host: %s
  port: 2222
  args:
    - -i
    - /keys/id_ed25519
    - -o
    - StrictHostKeyChecking=no
    - -o
    - UserKnownHostsFile=/dev/null
    - -o
    - IdentitiesOnly=yes
    - -o
    - BatchMode=yes
    - -o
    - LogLevel=ERROR`, sshClientIP)
	cfg := writeConfig(b, baseConfig("  type: ssh", sshClientIP+"/32 dev eth0", backend))
	clientName := startLoadClient(b, clientNet, cfg, "ssh", keyPath+":/keys/id_ed25519:ro")

	logs := []string{clientName, sshName, targetName}
	waitTunnel(b, clientName,
		fmt.Sprintf("http://%s:8080/", targetIP),
		sshTargetIP, e2e.containerWait, logs...)

	b.ResetTimer()
	runLoadBenchmark(b, clientName, targetIP, "ssh", logs)
	b.StopTimer()
}
