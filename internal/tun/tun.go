// Package tun implements pluggable tun2socks tunnel backends.
package tun

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "unsafe"

	"github.com/xjasonlyu/tun2socks/v2/dialer"
	"github.com/xjasonlyu/tun2socks/v2/engine"

	"t2s/internal/config"
)

// Route describes the local tun address and optional default route next hop.
type Route struct {
	// Address is the local address assigned to the tun device, with prefix.
	Address string
	// Peer is the optional point-to-point peer address, with prefix.
	Peer string
	// Gateway is the optional default route next hop. When empty, t2s installs
	// an on-link default route through the tun device.
	Gateway string
}

// Backend is a tunnel backend that provides a tun device for t2s routing.
type Backend interface {
	// Run starts the backend and returns a channel that may receive a runtime
	// error. The backend stops when ctx is canceled or Stop is called.
	Run(ctx context.Context) <-chan error
	// Stop releases backend resources.
	Stop() error
	// Device returns the tun device name.
	Device() string
	// Host returns a host or IP that must bypass the tunnel, or an empty string.
	Host() string
	// Route returns the local addressing and default route configuration.
	Route() Route
}

// New creates the backend configured by cfg.Proxy.Type.
func New(cfg *config.Config, logger *slog.Logger) (Backend, error) {
	switch cfg.Proxy.Type {
	case config.TypeSocks:
		return newSocks(cfg), nil
	case config.TypeSSH:
		return newSSH(cfg), nil
	case config.TypeChisel:
		return newChisel(cfg, logger), nil
	case config.TypeDNSTT:
		return newDNSTT(cfg, logger), nil
	default:
		return nil, fmt.Errorf("unsupported proxy type %q", cfg.Proxy.Type)
	}
}

func report(errch chan<- error, err error) {
	select {
	case errch <- err:
	default:
	}
}

// engineStart and engineStop call unexported tun2socks engine functions because
// the exported engine.Start/Stop wrappers terminate the process via log.Fatalf
// instead of returning errors.
//
//go:linkname engineStart github.com/xjasonlyu/tun2socks/v2/engine.start
func engineStart() error

//go:linkname engineStop github.com/xjasonlyu/tun2socks/v2/engine.stop
func engineStop() error

const (
	defaultTunAddress = "100.64.255.2/32"
	engineStopTimeout = 5 * time.Second
)

type tunnel struct {
	key    *engine.Key
	host   string
	device string

	stopOnce sync.Once
	stopErr  error
}

func newTunnel(device, proto, username, password, host, args string, port int) *tunnel {
	return &tunnel{
		key: &engine.Key{
			Device:   fmt.Sprintf("tun://%s", device),
			LogLevel: "silent",
			Proxy:    proxyURL(proto, username, password, host, args, port),
		},
		host:   host,
		device: device,
	}
}

func (t *tunnel) Device() string { return t.device }
func (t *tunnel) Host() string   { return t.host }

func (t *tunnel) Route() Route {
	return Route{Address: defaultTunAddress}
}

func (t *tunnel) start(ctx context.Context) chan error {
	errch := make(chan error, 1)
	net.DefaultResolver.PreferGo = true
	net.DefaultResolver.Dial = dialer.DialContext

	engine.Insert(t.key)
	if err := engineStart(); err != nil {
		errch <- fmt.Errorf("start tun engine: %w", err)
		return errch
	}
	go func() {
		<-ctx.Done()
		_ = t.Stop()
	}()
	return errch
}

func (t *tunnel) Run(ctx context.Context) <-chan error {
	return t.start(ctx)
}

func (t *tunnel) Stop() error {
	return t.stop(engineStop, engineStopTimeout)
}

func (t *tunnel) stop(stopEngine func() error, timeout time.Duration) error {
	t.stopOnce.Do(func() {
		// engineStop has no cancellation support and can block in the network
		// stack. If it times out, its goroutine remains until it returns or the
		// process exits; cleanup must continue rather than wait indefinitely.
		done := make(chan error, 1)
		go func() { done <- stopEngine() }()

		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case err := <-done:
			if err != nil {
				t.stopErr = fmt.Errorf("stop tun engine: %w", err)
			}
		case <-timer.C:
			t.stopErr = fmt.Errorf("stop tun engine after %s: %w", timeout, context.DeadlineExceeded)
		}
	})
	return t.stopErr
}

func bypassHost(host, ip string) string {
	if ip != "" {
		return ip
	}
	return host
}

func proxyURL(proto, username, password, host, args string, port int) string {
	u := url.URL{
		Scheme: proto,
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	if username != "" || password != "" {
		u.User = url.UserPassword(username, password)
	}
	if args = strings.TrimPrefix(args, "?"); args != "" {
		u.RawQuery = args
	}
	return u.String()
}
