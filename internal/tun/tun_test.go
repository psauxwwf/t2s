package tun

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"www.bamsoftware.com/git/dnstt.git/dns"
	"www.bamsoftware.com/git/dnstt.git/turbotunnel"

	"t2s/internal/config"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestTunnelStop(t *testing.T) {
	stopErr := errors.New("engine error")
	for _, tt := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "engine error", err: stopErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tun := &tunnel{}
			calls := 0
			stop := func() error {
				calls++
				return tt.err
			}
			for range 2 {
				if err := tun.stop(stop, time.Second); !errors.Is(err, tt.err) {
					t.Fatalf("stop() = %v, want %v", err, tt.err)
				}
			}
			if calls != 1 {
				t.Fatalf("engine stop calls = %d, want 1", calls)
			}
		})
	}
}

func TestTunnelStopTimeoutConcurrent(t *testing.T) {
	tun := &tunnel{}
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	stop := func() error {
		close(started)
		<-release
		close(finished)
		return nil
	}
	defer func() {
		close(release)
		<-finished
	}()

	const callers = 8
	results := make(chan error, callers)
	for range callers {
		go func() { results <- tun.stop(stop, 30*time.Millisecond) }()
	}
	<-started
	for range callers {
		select {
		case err := <-results:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stop() = %v, want deadline exceeded", err)
			}
		case <-time.After(time.Second):
			t.Fatal("concurrent stop did not return")
		}
	}
	if err := tun.stop(stop, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("repeated stop() = %v, want deadline exceeded", err)
	}
}

func TestProxyURL(t *testing.T) {
	tests := []struct {
		name                    string
		proto, user, pass, host string
		args                    string
		port                    int
		want                    string
	}{
		{"socks", "socks5", "", "", "127.0.0.1", "", 1080, "socks5://127.0.0.1:1080"},
		{"http", "http", "u", "p", "127.0.0.1", "", 8080, "http://u:p@127.0.0.1:8080"},
		{"with auth and args", "socks5", "u", "p", "1.3.3.7", "nodelay=true", 1080, "socks5://u:p@1.3.3.7:1080?nodelay=true"},
		{"args leading question mark", "relay", "u", "p", "1.3.3.7", "?nodelay=true", 1080, "relay://u:p@1.3.3.7:1080?nodelay=true"},
		{"encodes credentials", "socks5", "u@ser", "p:a/ss", "127.0.0.1", "", 1080, "socks5://u%40ser:p%3Aa%2Fss@127.0.0.1:1080"},
		{"ipv6 host", "socks5", "", "", "2001:db8::1", "", 1080, "socks5://[2001:db8::1]:1080"},
		{"username only", "ss", "DUMMY", "", "1.3.3.7", "", 1080, "ss://DUMMY:@1.3.3.7:1080"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := proxyURL(tt.proto, tt.user, tt.pass, tt.host, tt.args, tt.port); got != tt.want {
				t.Fatalf("proxyURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewValidatesProxyType(t *testing.T) {
	if _, err := New(&config.Config{Proxy: config.Proxy{Type: "unknown"}}, testLogger()); err == nil {
		t.Fatal("New() error = nil, want unsupported proxy error")
	}
}

func TestBackendsUseResolvedBypassHost(t *testing.T) {
	socks := newSocks(&config.Config{
		Interface: config.Interface{Device: "tun0"},
		Socks: config.Socks{
			Proto: "socks5",
			Host:  "proxy.example",
			IP:    "203.0.113.5",
			Port:  1080,
		},
	})
	if got := socks.Host(); got != "203.0.113.5" {
		t.Errorf("socks Host() = %q, want 203.0.113.5", got)
	}

	ssh := newSSH(&config.Config{
		Interface: config.Interface{Device: "tun0"},
		SSH: config.SSH{
			Host: "ssh.example",
			IP:   "203.0.113.6",
			Port: 2222,
		},
		RelayPort: 12345,
	})
	if got := ssh.Host(); got != "203.0.113.6" {
		t.Errorf("ssh Host() = %q, want 203.0.113.6", got)
	}
}

func TestNormalizeChiselServer(t *testing.T) {
	tests := map[string]string{
		"http://1.2.3.4:8080": "http://1.2.3.4:8080",
		"https://h:8080":      "https://h:8080",
		"ws://1.2.3.4:8080":   "http://1.2.3.4:8080",
		"wss://h:8080":        "https://h:8080",
		"WSS://h:8080/path":   "https://h:8080/path",
		"1.2.3.4:8080":        "1.2.3.4:8080",
	}
	for input, want := range tests {
		if got := normalizeChiselServer(input); got != want {
			t.Errorf("normalizeChiselServer(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestChiselClientConfigUsesUDPSocks(t *testing.T) {
	cfg := newChiselClientConfig("ws://1.2.3.4:8080", "user", "pass", "", 12345)
	if cfg.Server != "http://1.2.3.4:8080" {
		t.Errorf("Server = %q, want normalized ws URL", cfg.Server)
	}
	if cfg.Auth != "user:pass" {
		t.Errorf("Auth = %q, want user:pass", cfg.Auth)
	}
	if len(cfg.Remotes) != 1 || cfg.Remotes[0] != "127.0.0.1:12345:udpsocks" {
		t.Errorf("Remotes = %v, want [127.0.0.1:12345:udpsocks]", cfg.Remotes)
	}
}

func TestSSHBackendTunOptsAndRoute(t *testing.T) {
	cfg := &config.Config{
		Interface: config.Interface{Device: "tun2"},
		SSH: config.SSH{
			Username:  "user",
			Host:      "ssh.example.com",
			Port:      2222,
			Mode:      config.SSHModeTun,
			LocalIP:   "100.64.255.1",
			RemoteIP:  "100.64.255.2",
			LocalTun:  2,
			RemoteTun: 3,
		},
		RelayPort: 12345,
	}
	backend := newSSH(cfg).(*sshBackend)
	opts := backend.opts()
	joined := strings.Join(opts, " ")
	for _, want := range []string{"-p 2222", "-w 2:3"} {
		if !strings.Contains(joined, want) {
			t.Errorf("opts = %q, want substring %q", joined, want)
		}
	}
	if strings.Contains(joined, " -D ") {
		t.Errorf("tun mode opts must not use -D: %q", joined)
	}
	if strings.Contains(joined, " -N ") {
		t.Errorf("tun mode opts must not use -N: %q", joined)
	}
	if got, want := opts[len(opts)-2], "user@ssh.example.com"; got != want {
		t.Errorf("destination = %q, want %q", got, want)
	}
	script := opts[len(opts)-1]
	for _, want := range []string{
		`tun=tun3`,
		`ip addr replace 100.64.255.2/32 peer 100.64.255.1/32 dev "$tun"`,
		`ip link set "$tun" up`,
		`sysctl -w net.ipv4.ip_forward=1`,
		`as_root ip -4 route show default`,
		`iptables -t nat -A POSTROUTING -s 100.64.255.1/32 -o "$iface" -j MASQUERADE`,
		`sleep 2147483647`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("generated remote command = %q, want substring %q", script, want)
		}
	}
	route := backend.Route()
	if route.Address != "100.64.255.1/32" || route.Peer != "100.64.255.2/32" || route.Gateway != "100.64.255.2" {
		t.Errorf("Route() = %+v, want point-to-point local/remote route", route)
	}

	cfg.SSH.RemoteInterface = "ens3"
	opts = newSSH(cfg).(*sshBackend).opts()
	if got := opts[len(opts)-1]; !strings.Contains(got, "iface='ens3'") || strings.Contains(got, "route show default") {
		t.Errorf("remote interface command = %q, want explicit iface=ens3 without autodetection", got)
	}

	cfg.SSH.RemoteCommand = "ip link set tun3 up && sleep 2147483647"
	opts = newSSH(cfg).(*sshBackend).opts()
	joined = strings.Join(opts, " ")
	if strings.Contains(joined, " -N ") {
		t.Errorf("remote command opts must not use -N: %q", joined)
	}
	if got, want := opts[len(opts)-2], "user@ssh.example.com"; got != want {
		t.Errorf("destination = %q, want %q", got, want)
	}
	if got := opts[len(opts)-1]; got != cfg.SSH.RemoteCommand {
		t.Errorf("remote command = %q, want %q", got, cfg.SSH.RemoteCommand)
	}
}

func TestSSHBackendOpts(t *testing.T) {
	cfg := &config.Config{
		Interface: config.Interface{Device: "tun0"},
		SSH: config.SSH{
			Username: "user",
			Host:     "ssh.example.com",
			Port:     2222,
			Args:     []string{"-o", "ProxyCommand=cloudflared access ssh --hostname %h"},
		},
		RelayPort: 12345,
	}
	backend := newSSH(cfg).(*sshBackend)
	opts := backend.opts()
	joined := strings.Join(opts, " ")
	for _, want := range []string{
		"-p 2222",
		"-o ProxyCommand=cloudflared access ssh --hostname %h",
		"-N -D 12345 user@ssh.example.com",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("opts = %q, want substring %q", joined, want)
		}
	}
	if joined[len(joined)-len("user@ssh.example.com"):] != "user@ssh.example.com" {
		t.Errorf("destination must be the last argument: %q", joined)
	}

	cfg.SSH.Port = 22
	if got := strings.Join(newSSH(cfg).(*sshBackend).opts(), " "); strings.Contains(got, " -p 22 ") {
		t.Errorf("opts = %q, default port 22 should be omitted", got)
	}
}

func TestIsRetryableSSHError(t *testing.T) {
	if !isRetryableSSHError(errors.New("ssh: No route to host")) {
		t.Error("No route to host must be retryable")
	}
	if isRetryableSSHError(errors.New("ssh: permission denied")) {
		t.Error("permission denied must not be retryable")
	}
}

func TestNextPacket(t *testing.T) {
	var buf []byte
	buf = binary.BigEndian.AppendUint16(buf, 3)
	buf = append(buf, 1, 2, 3)
	buf = binary.BigEndian.AppendUint16(buf, 0)
	buf = binary.BigEndian.AppendUint16(buf, 2)
	buf = append(buf, 4, 5)

	r := bytes.NewReader(buf)
	p, err := nextPacket(r)
	if err != nil || string(p) != string([]byte{1, 2, 3}) {
		t.Fatalf("first nextPacket() = (%v, %v), want [1 2 3]", p, err)
	}
	p, err = nextPacket(r)
	if err != nil || len(p) != 0 {
		t.Fatalf("second nextPacket() = (%v, %v), want empty packet", p, err)
	}
	p, err = nextPacket(r)
	if err != nil || string(p) != string([]byte{4, 5}) {
		t.Fatalf("third nextPacket() = (%v, %v), want [4 5]", p, err)
	}
	if _, err := nextPacket(r); !errors.Is(err, io.EOF) {
		t.Fatalf("EOF nextPacket() error = %v, want io.EOF", err)
	}

	truncated := []byte{0x00, 0x05, 0x01, 0x02}
	if _, err := nextPacket(bytes.NewReader(truncated)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated nextPacket() error = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	got, err := parseRetryAfter("10", now)
	if err != nil {
		t.Fatalf("parseRetryAfter seconds error = %v", err)
	}
	if want := now.Add(10 * time.Second); !got.Equal(want) {
		t.Fatalf("parseRetryAfter seconds = %s, want %s", got, want)
	}

	date := now.Add(15 * time.Second).Format(http.TimeFormat)
	got, err = parseRetryAfter(date, now)
	if err != nil {
		t.Fatalf("parseRetryAfter date error = %v", err)
	}
	if want := now.Add(15 * time.Second); !got.Equal(want) {
		t.Fatalf("parseRetryAfter date = %s, want %s", got, want)
	}

	if _, err := parseRetryAfter("invalid", now); err == nil {
		t.Fatal("parseRetryAfter(invalid) error = nil, want error")
	}
}

func TestDNSNameCapacity(t *testing.T) {
	name, err := dns.ParseName("t.example.com")
	if err != nil {
		t.Fatalf("ParseName() error = %v", err)
	}
	if got := dnsNameCapacity(name); got <= 80 {
		t.Fatalf("dnsNameCapacity() = %d, want > 80", got)
	}
}

func TestChunks(t *testing.T) {
	got := chunks([]byte("abcdefg"), 3)
	want := []string{"abc", "def", "g"}
	if len(got) != len(want) {
		t.Fatalf("chunks() len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if string(got[i]) != want[i] {
			t.Errorf("chunks()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

type blockingPacketConn struct {
	closed chan struct{}
	once   sync.Once
}

func newBlockingPacketConn() *blockingPacketConn {
	return &blockingPacketConn{closed: make(chan struct{})}
}

func (c *blockingPacketConn) ReadFrom([]byte) (int, net.Addr, error) {
	<-c.closed
	return 0, nil, net.ErrClosed
}

func (c *blockingPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) { return len(p), nil }

func (c *blockingPacketConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *blockingPacketConn) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (c *blockingPacketConn) SetDeadline(time.Time) error      { return nil }
func (c *blockingPacketConn) SetReadDeadline(time.Time) error  { return nil }
func (c *blockingPacketConn) SetWriteDeadline(time.Time) error { return nil }

func TestDNSPacketConnClose(t *testing.T) {
	transport := newBlockingPacketConn()
	conn := newDNSPacketConn(
		transport,
		&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53},
		dns.Name{},
		testLogger(),
	)

	done := make(chan error, 1)
	go func() { done <- conn.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dnsPacketConn.Close() deadlocked")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestHTTPPacketConnCloseUnblocksSenders(t *testing.T) {
	started := make(chan struct{}, 4)
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	conn := newHTTPPacketConn(
		context.Background(),
		transport,
		"https://dns.example/dns-query",
		2,
		testLogger(),
	)
	if _, err := conn.WriteTo([]byte{1, 2, 3}, turbotunnel.DummyAddr{}); err != nil {
		t.Fatalf("WriteTo() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP sender did not start request")
	}

	done := make(chan error, 1)
	go func() { done <- conn.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("httpPacketConn.Close() deadlocked")
	}
}

func TestTLSPacketConnClose(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = serverConn.Close() })

	conn, err := newTLSPacketConn(
		context.Background(),
		"127.0.0.1:853",
		func(context.Context, string, string) (net.Conn, error) { return clientConn, nil },
		testLogger(),
	)
	if err != nil {
		t.Fatalf("newTLSPacketConn() error = %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- conn.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tlsPacketConn.Close() deadlocked")
	}
}
