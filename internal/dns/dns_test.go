package dns

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"t2s/internal/config"
)

func testTLSFiles(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "t2s test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

func testCertPool(t *testing.T, certFile string) *x509.CertPool {
	t.Helper()
	data, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatal("append certificate to pool")
	}
	return pool
}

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

func TestStopBeforeRunDoesNotRevertResolver(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	for _, name := range []string{"resolvectl", "systemctl"} {
		script := "#!/bin/sh\necho " + name + " \"$*\" >> \"$CALL_LOG\"\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("CALL_LOG", logPath)

	svc, err := New(config.DNS{
		Enable:     true,
		Listen:     "127.0.0.1",
		Resolvectl: true,
		Resolvers:  []config.Resolver{{IP: "1.1.1.1", Proto: "udp", Port: 53, Rule: ".*"}},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := svc.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if data, err := os.ReadFile(logPath); err == nil && len(data) > 0 {
		t.Fatalf("Stop() before Run invoked resolver commands: %s", data)
	}
}

func TestParseInterfaces(t *testing.T) {
	out := "Link 2 (eth0): 1.1.1.1\nLink 3 (br-123.4): 1.1.1.1\nLink 4 (wlan0):\n"
	got := parseInterfaces(out)
	want := []string{"eth0", "br-123.4", "wlan0"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("parseInterfaces() = %q, want %q", got, want)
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

func TestResolveUpstreamDoT(t *testing.T) {
	certFile, keyFile := testTLSFiles(t)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("load key pair: %v", err)
	}
	rawListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream dot: %v", err)
	}
	upstream := &dns.Server{
		Listener: tls.NewListener(rawListener, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}),
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			resp := new(dns.Msg)
			resp.SetReply(r)
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, 1),
			})
			_ = w.WriteMsg(resp)
		}),
	}
	started := make(chan struct{})
	upstream.NotifyStartedFunc = func() { close(started) }
	go func() { _ = upstream.ActivateAndServe() }()
	t.Cleanup(func() { _ = upstream.Shutdown() })
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream DoT server did not start")
	}

	port := rawListener.Addr().(*net.TCPAddr).Port
	svc, err := New(config.DNS{
		Listen: "127.0.0.1",
		Resolvers: []config.Resolver{
			{IP: "127.0.0.1", Proto: "dot", Port: port, Rule: `example\.com$`},
		},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	svc.resolvers[0].tlsConfig.RootCAs = testCertPool(t, certFile)

	req := new(dns.Msg)
	req.SetQuestion("dot.example.com.", dns.TypeA)
	w := &testResponseWriter{}
	svc.resolve(w, req)
	resp := w.message()
	if resp == nil || resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("DoT upstream response = %+v, want one successful answer", resp)
	}
	a, ok := resp.Answer[0].(*dns.A)
	if !ok || a.A.String() != "192.0.2.1" {
		t.Fatalf("DoT upstream answer = %+v, want 192.0.2.1", resp.Answer[0])
	}
}

func TestResolveUpstreamDoH(t *testing.T) {
	certFile, keyFile := testTLSFiles(t)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("load key pair: %v", err)
	}
	hostErr := make(chan string, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostErr <- r.Host
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != dohMediaType {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		req := new(dns.Msg)
		if err := req.Unpack(body); err != nil {
			http.Error(w, "unpack query", http.StatusBadRequest)
			return
		}
		resp := new(dns.Msg)
		resp.SetReply(req)
		resp.Answer = append(resp.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.IPv4(192, 0, 2, 2),
		})
		payload, err := resp.Pack()
		if err != nil {
			http.Error(w, "pack response", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", dohMediaType)
		_, _ = w.Write(payload)
	}))
	upstream.TLS = &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)

	port := upstream.Listener.Addr().(*net.TCPAddr).Port
	svc, err := New(config.DNS{
		Listen: "127.0.0.1",
		Resolvers: []config.Resolver{
			{IP: "127.0.0.1", Proto: "doh", Port: port, Path: "/dns-query", SNI: "localhost", Rule: ".*"},
		},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	transport, ok := svc.resolvers[0].httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", svc.resolvers[0].httpClient.Transport)
	}
	transport.TLSClientConfig.RootCAs = testCertPool(t, certFile)

	req := new(dns.Msg)
	req.SetQuestion("doh.example.com.", dns.TypeA)
	w := &testResponseWriter{}
	svc.resolve(w, req)
	resp := w.message()
	if resp == nil || resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("DoH upstream response = %+v, want one successful answer", resp)
	}
	a, ok := resp.Answer[0].(*dns.A)
	if !ok || a.A.String() != "192.0.2.2" {
		t.Fatalf("DoH upstream answer = %+v, want 192.0.2.2", resp.Answer[0])
	}
	if host := <-hostErr; host != "localhost" {
		t.Fatalf("DoH request Host = %q, want localhost", host)
	}
}

func TestNewValidatesDoTAndDoHConfig(t *testing.T) {
	certFile, keyFile := testTLSFiles(t)
	tests := []struct {
		name    string
		cfg     config.DNS
		wantErr string
	}{
		{
			name:    "dot without dns enabled",
			cfg:     config.DNS{DoT: config.DNSDoT{Enable: true, Listen: "127.0.0.1", Port: 853}, TLS: config.DNSTLS{Cert: certFile, Key: keyFile}},
			wantErr: "dns must be enabled",
		},
		{
			name:    "doh without tls",
			cfg:     config.DNS{Enable: true, Resolvers: []config.Resolver{{IP: "1.1.1.1", Proto: "udp", Port: 53, Rule: ".*"}}, DoH: config.DNSDoH{Enable: true, Listen: "127.0.0.1", Port: 443}},
			wantErr: "dns.tls.cert",
		},
		{
			name:    "doh invalid path",
			cfg:     config.DNS{Enable: true, Resolvers: []config.Resolver{{IP: "1.1.1.1", Proto: "udp", Port: 53, Rule: ".*"}}, DoH: config.DNSDoH{Enable: true, Listen: "127.0.0.1", Port: 443, Path: "dns-query"}, TLS: config.DNSTLS{Cert: certFile, Key: keyFile}},
			wantErr: "dns.doh.path",
		},
		{
			name:    "missing certificate file",
			cfg:     config.DNS{Enable: true, Resolvers: []config.Resolver{{IP: "1.1.1.1", Proto: "udp", Port: 53, Rule: ".*"}}, DoT: config.DNSDoT{Enable: true, Listen: "127.0.0.1", Port: 853}, TLS: config.DNSTLS{Cert: filepath.Join(t.TempDir(), "missing.pem"), Key: keyFile}},
			wantErr: "load dns tls certificate",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.cfg, testLogger())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("New() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestDoTServesQueries(t *testing.T) {
	certFile, keyFile := testTLSFiles(t)
	port := freePort(t)
	svc, err := New(config.DNS{
		Enable:    true,
		Listen:    "127.0.0.1",
		Resolvers: []config.Resolver{{IP: "127.0.0.1", Proto: "udp", Port: 53, Rule: ".*"}},
		Records:   map[string]string{"test.lan": "10.10.10.10"},
		TLS:       config.DNSTLS{Cert: certFile, Key: keyFile},
		DoT:       config.DNSDoT{Enable: true, Listen: "127.0.0.1", Port: port},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	rawListener, err := net.Listen("tcp", svc.dotAddr)
	if err != nil {
		t.Fatalf("listen dot: %v", err)
	}
	server := &dns.Server{
		Listener: tls.NewListener(rawListener, svc.tlsConfig),
		Handler:  svc.mux,
	}
	started := make(chan struct{})
	server.NotifyStartedFunc = func() { close(started) }
	go func() { _ = server.ActivateAndServe() }()
	t.Cleanup(func() { _ = server.Shutdown() })
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("DoT server did not start")
	}

	client := &dns.Client{
		Net:       "tcp-tls",
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
		Timeout:   2 * time.Second,
	}
	req := new(dns.Msg)
	req.SetQuestion("test.lan.", dns.TypeA)
	resp, _, err := client.Exchange(req, svc.dotAddr)
	if err != nil {
		t.Fatalf("exchange over DoT: %v", err)
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("DoT response = %+v, want one successful answer", resp)
	}
}

func TestDoHHandler(t *testing.T) {
	svc, err := New(config.DNS{
		Records: map[string]string{"test.lan": "10.10.10.10"},
		DoH:     config.DNSDoH{Path: "/custom-query"},
	}, testLogger())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	req := new(dns.Msg)
	req.SetQuestion("test.lan.", dns.TypeA)
	wire, err := req.Pack()
	if err != nil {
		t.Fatalf("pack query: %v", err)
	}

	checkResponse := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != dohMediaType {
			t.Fatalf("content type = %q, want %q", got, dohMediaType)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(rec.Body.Bytes()); err != nil {
			t.Fatalf("unpack response: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
			t.Fatalf("response = %+v, want one successful answer", resp)
		}
	}

	t.Run("GET", func(t *testing.T) {
		target := svc.dohPath + "?dns=" + base64.RawURLEncoding.EncodeToString(wire)
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httptest.NewRequest(http.MethodGet, target, nil))
		checkResponse(t, rec)
	})

	t.Run("POST", func(t *testing.T) {
		httpReq := httptest.NewRequest(http.MethodPost, svc.dohPath, bytes.NewReader(wire))
		httpReq.Header.Set("Content-Type", dohMediaType)
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httpReq)
		checkResponse(t, rec)
	})

	t.Run("not found", func(t *testing.T) {
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httptest.NewRequest(http.MethodGet, "/other", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("method not allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httptest.NewRequest(http.MethodDelete, svc.dohPath, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
	})

	t.Run("unsupported content type", func(t *testing.T) {
		httpReq := httptest.NewRequest(http.MethodPost, svc.dohPath, bytes.NewReader(wire))
		httpReq.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httpReq)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415", rec.Code)
		}
	})

	t.Run("invalid message", func(t *testing.T) {
		target := svc.dohPath + "?dns=" + base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})
		rec := httptest.NewRecorder()
		svc.serveDoH(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return port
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
