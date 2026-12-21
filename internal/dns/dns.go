// Package dns implements the local DNS proxy and resolver state management.
package dns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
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
	dnsShutdownTimeout = 3 * time.Second
	resolverTimeout    = 5 * time.Second
	defaultDNSPort     = "53"
)

// DNS serves local DNS queries using static records and rule-based upstream
// resolvers, and manages the system resolver configuration.
type DNS struct {
	listen    string
	resolvers []config.Resolver
	enable    bool
	servers   []*dns.Server
	mux       *dns.ServeMux
	records   map[string]string
	manager   *manager
	logger    *slog.Logger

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

func (d *DNS) resolveExchange(w dns.ResponseWriter, r *dns.Msg) error {
	client := &dns.Client{Timeout: resolverTimeout}
	for _, resolver := range d.resolvers {
		if err := matchRule(resolver.Re, r); err != nil {
			continue
		}

		client.Net = resolver.Proto
		addr := net.JoinHostPort(resolver.IP, strconv.Itoa(resolver.Port))
		resp, _, err := client.Exchange(r, addr)
		if err != nil {
			d.logger.Debug("resolver exchange failed", "resolver", addr, "error", err)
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

	records := cfg.Records
	if records == nil {
		records = map[string]string{}
	}
	resolvers := make([]config.Resolver, len(cfg.Resolvers))
	copy(resolvers, cfg.Resolvers)
	for i := range resolvers {
		if resolvers[i].Re != nil {
			continue
		}
		re, err := regexp.Compile(resolvers[i].Rule)
		if err != nil {
			return nil, fmt.Errorf("compile dns rule %q: %w", resolvers[i].Rule, err)
		}
		resolvers[i].Re = re
	}

	d := &DNS{
		listen:    cfg.Listen,
		resolvers: resolvers,
		enable:    cfg.Enable,
		records:   records,
		manager:   newManager(cfg.Listen, cfg.Search, cfg.Render, cfg.Resolvectl, logger),
		logger:    logger,
	}
	d.mux = dns.NewServeMux()
	d.mux.HandleFunc(".", d.resolve)
	return d, nil
}

// Run starts the configured DNS listeners and returns a channel that receives
// a single error when a listener fails. It returns immediately when DNS is
// disabled. Call Stop to shut the servers down and restore resolver state.
func (d *DNS) Run(ctx context.Context) <-chan error {
	errch := make(chan error, 2)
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

	d.servers = []*dns.Server{
		{PacketConn: packetConn, Net: "udp", Handler: d.mux},
		{Listener: listener, Net: "tcp", Handler: d.mux},
	}

	started := make(chan struct{}, len(d.servers))
	for _, server := range d.servers {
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
	for range d.servers {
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
