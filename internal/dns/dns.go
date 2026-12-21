// Package dns implements the local DNS proxy over UDP, TCP, DoT, and DoH,
// along with resolver state management.
package dns

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"

	"t2s/internal/config"
)

// ErrResolveFailed is returned when no custom record or upstream resolver
// produced a response.
var ErrResolveFailed = errors.New("failed to resolve")

const (
	dnsShutdownTimeout   = 3 * time.Second
	resolverTimeout      = 5 * time.Second
	defaultDNSPort       = "53"
	defaultDoTPort       = 853
	defaultDoHPort       = 443
	defaultDoHPath       = "/dns-query"
	maxDNSMessageSize    = 65535
	dohReadHeaderTimeout = 5 * time.Second
	dohIdleTimeout       = 60 * time.Second
	dohMediaType         = "application/dns-message"
)

// DNS serves local DNS queries using static records and rule-based upstream
// resolvers, and manages the system resolver configuration.
type DNS struct {
	listen    string
	resolvers []upstreamResolver
	enable    bool
	servers   []*dns.Server
	mux       *dns.ServeMux
	records   map[string]string
	manager   *manager
	logger    *slog.Logger

	dotAddr     string
	dohAddr     string
	dohPath     string
	tlsConfig   *tls.Config
	httpServer  *http.Server
	dohListener net.Listener

	stopOnce sync.Once
	stopErr  error
}

func withoutDot(s string) string {
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

func (d *DNS) resolveCustom(w dns.ResponseWriter, r *dns.Msg) error {
	message := new(dns.Msg)
	message.SetReply(r)
	message.Authoritative = true

	for _, q := range r.Question {
		if q.Qtype != dns.TypeA {
			continue
		}
		ip, found := d.records[withoutDot(q.Name)]
		if !found {
			continue
		}
		message.Answer = append(message.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP(ip),
		})
	}
	if len(message.Answer) == 0 {
		return ErrResolveFailed
	}
	return w.WriteMsg(message)
}

func matchRule(re *regexp.Regexp, r *dns.Msg) error {
	for _, q := range r.Question {
		if !re.MatchString(withoutDot(q.Name)) {
			return fmt.Errorf("question %q does not match rule", q.Name)
		}
	}
	return nil
}

type upstreamResolver struct {
	re         *regexp.Regexp
	proto      string
	addr       string
	tlsConfig  *tls.Config
	dohURL     string
	dohHost    string
	httpClient *http.Client
}

func newUpstreamResolver(r config.Resolver) (upstreamResolver, error) {
	re := r.Re
	if re == nil {
		var err error
		re, err = regexp.Compile(r.Rule)
		if err != nil {
			return upstreamResolver{}, fmt.Errorf("compile dns rule %q: %w", r.Rule, err)
		}
	}
	proto := r.Proto
	if proto == "" {
		proto = "udp"
	}
	port := r.Port
	if port == 0 {
		switch proto {
		case "dot", "tcp-tls":
			port = defaultDoTPort
		case "doh":
			port = defaultDoHPort
		default:
			port = 53
		}
	}
	resolver := upstreamResolver{re: re, proto: proto}
	switch proto {
	case "udp", "tcp":
		resolver.addr = net.JoinHostPort(r.IP, strconv.Itoa(port))
	case "dot", "tcp-tls":
		resolver.proto = "tcp-tls"
		resolver.addr = net.JoinHostPort(r.IP, strconv.Itoa(port))
		resolver.tlsConfig = upstreamTLSConfig(r)
	case "doh":
		path := r.Path
		if path == "" {
			path = defaultDoHPath
		}
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
			return upstreamResolver{}, fmt.Errorf("doh path %q must start with / and contain no query or fragment", path)
		}
		u := url.URL{
			Scheme: "https",
			Host:   net.JoinHostPort(r.IP, strconv.Itoa(port)),
			Path:   path,
		}
		resolver.dohURL = u.String()
		resolver.dohHost = r.SNI
		tlsConfig := upstreamTLSConfig(r)
		transport := &http.Transport{}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = base.Clone()
		}
		transport.Proxy = nil
		transport.TLSClientConfig = tlsConfig
		transport.ForceAttemptHTTP2 = true
		resolver.httpClient = &http.Client{
			Transport: transport,
			Timeout:   resolverTimeout,
		}
	default:
		return upstreamResolver{}, fmt.Errorf("unsupported resolver proto %q", proto)
	}
	return resolver, nil
}

func upstreamTLSConfig(r config.Resolver) *tls.Config {
	serverName := r.SNI
	if serverName == "" {
		serverName = r.IP
	}
	return &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}
}

func (u *upstreamResolver) exchange(req *dns.Msg) (*dns.Msg, error) {
	if u.httpClient != nil {
		return u.exchangeDoH(req)
	}
	ctx, cancel := context.WithTimeout(context.Background(), resolverTimeout)
	defer cancel()
	client := &dns.Client{
		Net:       u.proto,
		Timeout:   resolverTimeout,
		TLSConfig: u.tlsConfig,
	}
	resp, _, err := client.ExchangeContext(ctx, req, u.addr)
	return resp, err
}

func (u *upstreamResolver) exchangeDoH(req *dns.Msg) (*dns.Msg, error) {
	payload, err := req.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack doh query: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), resolverTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.dohURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create doh request: %w", err)
	}
	httpReq.Header.Set("Content-Type", dohMediaType)
	httpReq.Header.Set("Accept", dohMediaType)
	if u.dohHost != "" {
		httpReq.Host = u.dohHost
	}
	resp, err := u.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("doh request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("doh status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDNSMessageSize+1))
	if err != nil {
		return nil, fmt.Errorf("read doh response: %w", err)
	}
	if len(body) > maxDNSMessageSize {
		return nil, errors.New("doh response too large")
	}
	msg := new(dns.Msg)
	if err := msg.Unpack(body); err != nil {
		return nil, fmt.Errorf("unpack doh response: %w", err)
	}
	return msg, nil
}

func (d *DNS) resolveExchange(w dns.ResponseWriter, r *dns.Msg) error {
	for _, resolver := range d.resolvers {
		if err := matchRule(resolver.re, r); err != nil {
			continue
		}

		resp, err := resolver.exchange(r)
		if err != nil {
			d.logger.Debug("resolver exchange failed", "resolver", resolver.addr, "url", resolver.dohURL, "error", err)
			continue
		}
		if resp == nil {
			continue
		}
		return w.WriteMsg(resp)
	}
	return ErrResolveFailed
}

func (d *DNS) resolve(w dns.ResponseWriter, r *dns.Msg) {
	if err := d.resolveCustom(w, r); err == nil {
		return
	}
	if err := d.resolveExchange(w, r); err == nil {
		return
	}
	dns.HandleFailed(w, r)
}

// New creates a DNS server from cfg. When cfg.Enable is true, cfg.Resolvers
// must contain at least one resolver.
func New(cfg config.DNS, logger *slog.Logger) (*DNS, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Enable && len(cfg.Resolvers) == 0 {
		return nil, errors.New("dns enabled but no resolvers configured")
	}

	var dotAddr string
	if cfg.DoT.Enable {
		listen := cfg.DoT.Listen
		if listen == "" {
			listen = cfg.Listen
		}
		if listen == "" {
			return nil, errors.New("dns.dot.listen is empty")
		}
		port := cfg.DoT.Port
		if port == 0 {
			port = defaultDoTPort
		}
		dotAddr = net.JoinHostPort(listen, strconv.Itoa(port))
	}

	dohPath := cfg.DoH.Path
	if dohPath == "" {
		dohPath = defaultDoHPath
	}
	var dohAddr string
	if cfg.DoH.Enable {
		listen := cfg.DoH.Listen
		if listen == "" {
			listen = cfg.Listen
		}
		if listen == "" {
			return nil, errors.New("dns.doh.listen is empty")
		}
		if !strings.HasPrefix(dohPath, "/") || strings.ContainsAny(dohPath, "?#") {
			return nil, fmt.Errorf("dns.doh.path %q must start with / and contain no query or fragment", dohPath)
		}
		port := cfg.DoH.Port
		if port == 0 {
			port = defaultDoHPort
		}
		dohAddr = net.JoinHostPort(listen, strconv.Itoa(port))
	}

	var tlsConfig *tls.Config
	if cfg.DoT.Enable || cfg.DoH.Enable {
		if !cfg.Enable {
			return nil, errors.New("dns must be enabled for dot or doh")
		}
		if cfg.TLS.Cert == "" || cfg.TLS.Key == "" {
			return nil, errors.New("dns.tls.cert and dns.tls.key are required for dot or doh")
		}
		cert, err := tls.LoadX509KeyPair(cfg.TLS.Cert, cfg.TLS.Key)
		if err != nil {
			return nil, fmt.Errorf("load dns tls certificate: %w", err)
		}
		tlsConfig = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
	}

	records := cfg.Records
	if records == nil {
		records = map[string]string{}
	}
	resolvers := make([]upstreamResolver, 0, len(cfg.Resolvers))
	for _, r := range cfg.Resolvers {
		resolver, err := newUpstreamResolver(r)
		if err != nil {
			return nil, err
		}
		resolvers = append(resolvers, resolver)
	}

	d := &DNS{
		listen:    cfg.Listen,
		resolvers: resolvers,
		enable:    cfg.Enable,
		records:   records,
		manager:   newManager(cfg.Listen, cfg.Search, cfg.Render, cfg.Resolvectl, logger),
		logger:    logger,
		dotAddr:   dotAddr,
		dohAddr:   dohAddr,
		dohPath:   dohPath,
		tlsConfig: tlsConfig,
	}
	d.mux = dns.NewServeMux()
	d.mux.HandleFunc(".", d.resolve)
	return d, nil
}

// Run starts the configured DNS listeners and returns a channel that receives
// a single error when a listener fails. It returns immediately when DNS is
// disabled. Call Stop to shut the servers down and restore resolver state.
func (d *DNS) Run(ctx context.Context) <-chan error {
	errch := make(chan error, 4)
	if !d.enable {
		return errch
	}

	if err := d.manager.Set(); err != nil {
		d.logger.Warn("set dns error", "error", err)
	}

	addr := net.JoinHostPort(d.listen, defaultDNSPort)
	packetConn, err := net.ListenPacket("udp", addr)
	if err != nil {
		errch <- fmt.Errorf("listen dns udp %s: %w", addr, err)
		return errch
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		packetConn.Close()
		errch <- fmt.Errorf("listen dns tcp %s: %w", addr, err)
		return errch
	}

	servers := []*dns.Server{
		{PacketConn: packetConn, Net: "udp", Handler: d.mux},
		{Listener: listener, Net: "tcp", Handler: d.mux},
	}
	closeServers := func() {
		for _, server := range servers {
			if server.PacketConn != nil {
				_ = server.PacketConn.Close()
			}
			if server.Listener != nil {
				_ = server.Listener.Close()
			}
		}
	}

	if d.dotAddr != "" {
		dotListener, err := net.Listen("tcp", d.dotAddr)
		if err != nil {
			closeServers()
			errch <- fmt.Errorf("listen dns dot %s: %w", d.dotAddr, err)
			return errch
		}
		servers = append(servers, &dns.Server{
			Listener: tls.NewListener(dotListener, d.tlsConfig),
			Net:      "tcp-tls",
			Handler:  d.mux,
		})
	}

	var dohListener net.Listener
	if d.dohAddr != "" {
		dohListener, err = net.Listen("tcp", d.dohAddr)
		if err != nil {
			closeServers()
			errch <- fmt.Errorf("listen dns doh %s: %w", d.dohAddr, err)
			return errch
		}
		d.httpServer = &http.Server{
			Handler:           http.HandlerFunc(d.serveDoH),
			ReadHeaderTimeout: dohReadHeaderTimeout,
			IdleTimeout:       dohIdleTimeout,
			TLSConfig:         d.tlsConfig.Clone(),
		}
	}
	d.servers = servers

	started := make(chan struct{}, len(servers))
	for _, server := range servers {
		server.NotifyStartedFunc = func() { started <- struct{}{} }
		go func() {
			if err := server.ActivateAndServe(); err != nil {
				select {
				case errch <- fmt.Errorf("dns %s server: %w", server.Net, err):
				default:
				}
			}
		}()
	}
	if d.httpServer != nil {
		httpServer := d.httpServer
		go func() {
			if err := httpServer.ServeTLS(dohListener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				select {
				case errch <- fmt.Errorf("dns doh server: %w", err):
				default:
				}
			}
		}()
	}
	for range servers {
		select {
		case <-started:
		case <-ctx.Done():
			_ = d.Stop()
			return errch
		case err := <-errch:
			_ = d.Stop()
			errch <- err
			return errch
		}
	}

	go func() {
		<-ctx.Done()
		_ = d.Stop()
	}()
	return errch
}

func (d *DNS) serveDoH(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != d.dohPath {
		http.NotFound(w, r)
		return
	}

	var payload []byte
	switch r.Method {
	case http.MethodGet:
		raw := r.URL.Query().Get("dns")
		if raw == "" {
			http.Error(w, "missing dns query parameter", http.StatusBadRequest)
			return
		}
		var err error
		payload, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
		if err != nil {
			http.Error(w, "invalid dns query parameter", http.StatusBadRequest)
			return
		}
	case http.MethodPost:
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != dohMediaType {
			http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxDNSMessageSize+1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "dns message too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "read request body", http.StatusBadRequest)
			return
		}
		payload = body
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if len(payload) == 0 || len(payload) > maxDNSMessageSize {
		http.Error(w, "invalid dns message", http.StatusBadRequest)
		return
	}

	req := new(dns.Msg)
	if err := req.Unpack(payload); err != nil {
		http.Error(w, "invalid dns message", http.StatusBadRequest)
		return
	}

	capture := &captureWriter{}
	d.resolve(capture, req)
	if capture.msg == nil {
		http.Error(w, "dns resolution failed", http.StatusInternalServerError)
		return
	}
	response, err := capture.msg.Pack()
	if err != nil {
		http.Error(w, "pack dns response", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", dohMediaType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(response)
}

type captureWriter struct {
	msg *dns.Msg
}

func (w *captureWriter) LocalAddr() net.Addr {
	return &net.TCPAddr{}
}

func (w *captureWriter) RemoteAddr() net.Addr {
	return &net.TCPAddr{}
}

func (w *captureWriter) WriteMsg(m *dns.Msg) error {
	w.msg = m.Copy()
	return nil
}

func (w *captureWriter) Write(p []byte) (int, error) {
	m := new(dns.Msg)
	if err := m.Unpack(p); err != nil {
		return 0, err
	}
	if err := w.WriteMsg(m); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *captureWriter) Close() error        { return nil }
func (w *captureWriter) TsigStatus() error   { return nil }
func (w *captureWriter) TsigTimersOnly(bool) {}
func (w *captureWriter) Hijack()             {}

// Stop shuts down DNS listeners and restores the resolver state saved by Run.
// It is safe to call multiple times.
func (d *DNS) Stop() error {
	d.stopOnce.Do(func() {
		if !d.enable {
			return
		}
		var errs []error
		for _, server := range d.servers {
			ctx, cancel := context.WithTimeout(context.Background(), dnsShutdownTimeout)
			err := server.ShutdownContext(ctx)
			cancel()
			if err != nil && !isServerNotStarted(err) {
				errs = append(errs, fmt.Errorf("stop dns %s server: %w", server.Net, err))
			}
		}
		if d.httpServer != nil {
			ctx, cancel := context.WithTimeout(context.Background(), dnsShutdownTimeout)
			err := d.httpServer.Shutdown(ctx)
			cancel()
			if err != nil {
				_ = d.httpServer.Close()
				errs = append(errs, fmt.Errorf("stop dns doh server: %w", err))
			}
		}
		for i := range d.resolvers {
			if d.resolvers[i].httpClient != nil {
				d.resolvers[i].httpClient.CloseIdleConnections()
			}
		}
		if err := d.manager.Revert(); err != nil {
			d.logger.Warn("revert dns error", "error", err)
		}
		d.stopErr = errors.Join(errs...)
	})
	return d.stopErr
}

func isServerNotStarted(err error) bool {
	return strings.Contains(err.Error(), "server not started")
}

// Repair restores /etc/resolv.conf to the systemd-resolved stub and reverts
// per-interface DNS settings.
func (d *DNS) Repair() error {
	if err := d.manager.Repair(); err != nil {
		return fmt.Errorf("repair dns: %w", err)
	}
	return nil
}
