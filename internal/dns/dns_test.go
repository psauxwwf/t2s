package dns

import (
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"t2s/internal/config"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type testResponseWriter struct {
	mu  sync.Mutex
	msg *dns.Msg
}

func (w *testResponseWriter) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}
}

func (w *testResponseWriter) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53000}
}

func (w *testResponseWriter) WriteMsg(m *dns.Msg) error {
	w.mu.Lock()
	w.msg = m.Copy()
	w.mu.Unlock()
	return nil
}

func (w *testResponseWriter) Write(p []byte) (int, error) {
	m := new(dns.Msg)
	if err := m.Unpack(p); err != nil {
		return 0, err
	}
	return len(p), w.WriteMsg(m)
}

func (w *testResponseWriter) Close() error        { return nil }
func (w *testResponseWriter) TsigStatus() error   { return nil }
func (w *testResponseWriter) TsigTimersOnly(bool) {}
func (w *testResponseWriter) Hijack()             {}

func (w *testResponseWriter) message() *dns.Msg {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.msg
}

func TestNewRequiresResolversWhenEnabled(t *testing.T) {
	if _, err := New(config.DNS{Listen: "127.0.0.1", Enable: true}, testLogger()); err == nil {
		t.Fatal("New() error = nil, want error when dns is enabled without resolvers")
	}
	svc, err := New(config.DNS{Listen: "127.0.0.1"}, testLogger())
	if err != nil {
		t.Fatalf("New() disabled error = %v", err)
	}
	if err := svc.Stop(); err != nil {
		t.Fatalf("Stop() disabled error = %v", err)
	}
	if err := svc.Stop(); err != nil {
		t.Fatalf("second Stop() disabled error = %v", err)
	}
}

func TestResolveCustomRecord(t *testing.T) {
	svc, err := New(config.DNS{
		Listen:  "127.0.0.1",
		Records: map[string]string{"test.lan": "10.10.10.10"},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	req := new(dns.Msg)
	req.SetQuestion("TEST.LAN.", dns.TypeA)
	w := &testResponseWriter{}
	svc.resolve(w, req)

	resp := w.message()
	if resp == nil {
		t.Fatal("no response written")
	}
	if resp.Rcode != dns.RcodeSuccess {
		t.Fatalf("rcode = %s, want NOERROR", dns.RcodeToString[resp.Rcode])
	}
	if len(resp.Answer) != 1 {
		t.Fatalf("answers = %d, want 1", len(resp.Answer))
	}
	a, ok := resp.Answer[0].(*dns.A)
	if !ok {
		t.Fatalf("answer type = %T, want *dns.A", resp.Answer[0])
	}
	if a.A.String() != "10.10.10.10" {
		t.Fatalf("answer IP = %s, want 10.10.10.10", a.A)
	}
}

func TestResolveWithoutMatchReturnsServFail(t *testing.T) {
	svc, err := New(config.DNS{Listen: "127.0.0.1"}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	req := new(dns.Msg)
	req.SetQuestion("unknown.example.", dns.TypeA)
	w := &testResponseWriter{}
	svc.resolve(w, req)

	resp := w.message()
	if resp == nil {
		t.Fatal("no response written")
	}
	if resp.Rcode != dns.RcodeServerFailure {
		t.Fatalf("rcode = %s, want SERVFAIL", dns.RcodeToString[resp.Rcode])
	}
}

func TestResolveExchangeByRule(t *testing.T) {
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	started := make(chan struct{})
	upstream := &dns.Server{
		PacketConn: packetConn,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			resp := new(dns.Msg)
			resp.SetReply(r)
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, 1),
			})
			_ = w.WriteMsg(resp)
		}),
		NotifyStartedFunc: func() { close(started) },
	}
	go func() { _ = upstream.ActivateAndServe() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream DNS server did not start")
	}
	t.Cleanup(func() { _ = upstream.Shutdown() })

	port := packetConn.LocalAddr().(*net.UDPAddr).Port
	svc, err := New(config.DNS{
		Listen: "127.0.0.1",
		Resolvers: []config.Resolver{
			{IP: "127.0.0.1", Proto: "udp", Port: port, Rule: `example\.com$`},
		},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	req := new(dns.Msg)
	req.SetQuestion("sub.example.com.", dns.TypeA)
	w := &testResponseWriter{}
	svc.resolve(w, req)
	resp := w.message()
	if resp == nil || resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("matched response = %+v, want one successful answer", resp)
	}

	unmatched := new(dns.Msg)
	unmatched.SetQuestion("other.org.", dns.TypeA)
	w2 := &testResponseWriter{}
	svc.resolve(w2, unmatched)
	resp2 := w2.message()
	if resp2 == nil || resp2.Rcode != dns.RcodeServerFailure {
		t.Fatalf("unmatched response = %+v, want SERVFAIL", resp2)
	}
}

func TestManagerSetAndRevertRegularFile(t *testing.T) {
	dir := t.TempDir()
	resolvPath := filepath.Join(dir, "resolv.conf")
	original := []byte("nameserver 9.9.9.9\n")
	if err := os.WriteFile(resolvPath, original, 0o644); err != nil {
		t.Fatalf("write original resolv.conf: %v", err)
	}

	m := newManager("127.1.1.53", []string{"example.com", " ", "domain.com"}, true, false, testLogger())
	m.resolvPath = resolvPath

	if err := m.Set(); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	rendered, err := os.ReadFile(resolvPath)
	if err != nil {
		t.Fatalf("read rendered resolv.conf: %v", err)
	}
	if !strings.Contains(string(rendered), "nameserver 127.1.1.53") {
		t.Fatalf("rendered resolv.conf = %q, want nameserver 127.1.1.53", rendered)
	}
	if !strings.Contains(string(rendered), "search example.com domain.com") {
		t.Fatalf("rendered resolv.conf = %q, want normalized search domains", rendered)
	}

	if err := m.Revert(); err != nil {
		t.Fatalf("Revert() error = %v", err)
	}
	restored, err := os.ReadFile(resolvPath)
	if err != nil {
		t.Fatalf("read restored resolv.conf: %v", err)
	}
	if string(restored) != string(original) {
		t.Fatalf("restored resolv.conf = %q, want %q", restored, original)
	}
}

func TestManagerRevertSymlinkWithoutWritingThrough(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "stub-resolv.conf")
	resolvPath := filepath.Join(dir, "resolv.conf")
	original := []byte("nameserver 127.0.0.53\n")
	if err := os.WriteFile(target, original, 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, resolvPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	m := newManager("127.1.1.53", nil, true, false, testLogger())
	m.resolvPath = resolvPath

	if err := m.Set(); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	info, err := os.Lstat(resolvPath)
	if err != nil {
		t.Fatalf("lstat rendered resolv.conf: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("Set() must replace the symlink with a regular rendered file")
	}

	if err := m.Revert(); err != nil {
		t.Fatalf("Revert() error = %v", err)
	}
	info, err = os.Lstat(resolvPath)
	if err != nil {
		t.Fatalf("lstat restored resolv.conf: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("Revert() must restore the symlink")
	}
	link, err := os.Readlink(resolvPath)
	if err != nil {
		t.Fatalf("readlink restored resolv.conf: %v", err)
	}
	if link != target {
		t.Fatalf("restored link = %q, want %q", link, target)
	}
	targetData, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(targetData) != string(original) {
		t.Fatalf("target content changed to %q, want %q", targetData, original)
	}
}
