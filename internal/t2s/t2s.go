// Package t2s coordinates DNS, the tun backend, and system routing.
package t2s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"t2s/internal/config"
	"t2s/internal/dns"
	"t2s/internal/tun"
	"t2s/pkg/shell"
)

// Tunnel owns the lifecycle of the DNS server, tun backend, and routes.
type Tunnel struct {
	ipro    *ipro
	tun     tun.Backend
	dns     *dns.DNS
	exclude []string
	routes  []string
	sleep   int
	logger  *slog.Logger
}

// New creates a Tunnel from cfg. It inspects the current default route and
// constructs the configured backend.
func New(cfg *config.Config, dnsSvc *dns.DNS, logger *slog.Logger) (*Tunnel, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	ipro, err := getIpro(cfg.Interface.Metric, logger)
	if err != nil {
		return nil, err
	}
	backend, err := tun.New(cfg, logger)
	if err != nil {
		return nil, err
	}

	return &Tunnel{
		ipro:    ipro,
		tun:     backend,
		dns:     dnsSvc,
		exclude: cfg.Interface.ExcludeNets,
		routes:  cfg.Interface.CustomRoutes,
		sleep:   cfg.Interface.Sleep,
		logger:  logger,
	}, nil
}

// Run prepares routes, starts DNS and the backend, waits interface.sleep, then
// switches the default route to the tunnel. It blocks until ctx is canceled,
// timeout expires, or a component reports an error. A zero timeout disables
// the timeout.
func (t *Tunnel) Run(ctx context.Context, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		if err := t.shutdown(); err != nil {
			t.logger.Warn("shutdown error", "error", err)
		}
	}()

	if err := t.prepare(); err != nil {
		return fmt.Errorf("prepare: %w", err)
	}

	dnsErr := t.dns.Run(runCtx)
	tunErr := t.tun.Run(runCtx)

	select {
	case err := <-dnsErr:
		if err != nil {
			return fmt.Errorf("dns: %w", err)
		}
	case err := <-tunErr:
		if err != nil {
			return fmt.Errorf("tun: %w", err)
		}
	default:
	}

	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	if t.sleep > 0 {
		timer := time.NewTimer(time.Duration(t.sleep) * time.Second)
		select {
		case err := <-tunErr:
			if err != nil {
				timer.Stop()
				return fmt.Errorf("tun: %w", err)
			}
			timer.Stop()
			return nil
		case err := <-dnsErr:
			if err != nil {
				timer.Stop()
				return fmt.Errorf("dns: %w", err)
			}
			timer.Stop()
			return nil
		case <-timer.C:
		case <-timeoutCh:
			timer.Stop()
			return fmt.Errorf("timeout after %s", timeout)
		case <-runCtx.Done():
			timer.Stop()
			t.logger.Info("shutting down", "reason", runCtx.Err())
			return nil
		}
	}

	if err := t.setDefaultRoute(); err != nil {
		return fmt.Errorf("default route: %w", err)
	}

	select {
	case err := <-tunErr:
		if err != nil {
			return fmt.Errorf("tun: %w", err)
		}
		return nil
	case err := <-dnsErr:
		if err != nil {
			return fmt.Errorf("dns: %w", err)
		}
		return nil
	case <-timeoutCh:
		return fmt.Errorf("timeout after %s", timeout)
	case <-runCtx.Done():
		t.logger.Info("shutting down", "reason", runCtx.Err())
		return nil
	}
}

func (t *Tunnel) prepare() error {
	if err := t.disableReversePathFilter(); err != nil {
		t.logger.Warn("rp filter", "error", err)
	}
	if err := t.addRoutes(); err != nil {
		return fmt.Errorf("add routes: %w", err)
	}
	return nil
}

func (t *Tunnel) shutdown() error {
	var errs []error
	if err := t.dns.Stop(); err != nil {
		errs = append(errs, fmt.Errorf("stop dns: %w", err))
	}
	if err := t.tun.Stop(); err != nil {
		errs = append(errs, fmt.Errorf("stop tun: %w", err))
	}
	if err := t.deleteRoutes(); err != nil {
		errs = append(errs, fmt.Errorf("delete routes: %w", err))
	}
	if err := t.restoreDefaultRoute(); err != nil {
		errs = append(errs, fmt.Errorf("restore default route: %w", err))
	}
	return errors.Join(errs...)
}

func (t *Tunnel) setDefaultRoute() error {
	device := t.tun.Device()
	route := t.tun.Route()
	if _, err := shell.New("ip", "link", "set", device, "up").Run(); err != nil {
		return fmt.Errorf("bring up %s: %w", device, err)
	}
	addrArgs := []string{"addr", "add", route.Address}
	if route.Peer != "" {
		addrArgs = append(addrArgs, "peer", route.Peer)
	}
	addrArgs = append(addrArgs, "dev", device)
	if _, err := shell.New("ip", addrArgs...).Run(); err != nil {
		return fmt.Errorf("set %s on %s: %w", route.Address, device, err)
	}

	if !t.ipro.metricExists {
		args := append([]string{"route", "replace"}, t.ipro.route...)
		args = append(args, "metric", strconv.Itoa(t.ipro.metric*2))
		if _, err := shell.New("ip", args...).Run(); err != nil {
			return fmt.Errorf("add metric to default route: %w", err)
		}
		t.ipro.raised = true
		if _, err := shell.New("ip", append([]string{"ro", "del"}, t.ipro.route...)...).Run(); err != nil {
			return fmt.Errorf("delete default route without metric: %w", err)
		}
	}

	routeArgs := []string{"route", "add", "default"}
	if route.Gateway != "" {
		routeArgs = append(routeArgs, "via", route.Gateway)
	}
	routeArgs = append(routeArgs,
		"dev", device,
		"proto", "static",
		"metric", strconv.Itoa(t.ipro.metric),
	)
	if _, err := shell.New("ip", routeArgs...).Run(); err != nil {
		return fmt.Errorf("set default route via %s: %w", device, err)
	}
	return nil
}

func (t *Tunnel) restoreDefaultRoute() error {
	var errs []error
	device := t.tun.Device()
	if _, err := shell.New(
		"ip", "ro", "del", "default", "dev", device,
		"proto", "static", "metric", strconv.Itoa(t.ipro.metric),
	).Run(); err != nil && !isRouteMissing(err) {
		errs = append(errs, fmt.Errorf("delete tunnel default route: %w", err))
	}
	if t.ipro.raised {
		deleteArgs := append([]string{"ro", "del"}, t.ipro.route...)
		deleteArgs = append(deleteArgs, "metric", strconv.Itoa(t.ipro.metric*2))
		if _, err := shell.New("ip", deleteArgs...).Run(); err != nil && !isRouteMissing(err) {
			errs = append(errs, fmt.Errorf("delete adjusted default route: %w", err))
		}
		restoreArgs := append([]string{"ro", "replace"}, t.ipro.route...)
		if _, err := shell.New("ip", restoreArgs...).Run(); err != nil {
			errs = append(errs, fmt.Errorf("restore default route: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (t *Tunnel) customRoutesDel() error { return t.customRouteFunc("del") }
func (t *Tunnel) customRoutesAdd() error { return t.customRouteFunc("add") }

func (t *Tunnel) customRouteFunc(action string) error {
	for _, route := range t.routes {
		args := append([]string{"ro", action}, strings.Fields(strings.TrimSpace(route))...)
		if _, err := shell.New("ip", args...).Run(); err != nil {
			if action == "del" && isRouteMissing(err) {
				continue
			}
			return fmt.Errorf("failed to %s custom route %q: %w", action, route, err)
		}
	}
	return nil
}

func (t *Tunnel) addRoutes() error {
	var errs []error
	for _, cidr := range t.exclude {
		args := append([]string{"ro", "add", cidr}, t.ipro.defgate.endpointArgs()...)
		if _, err := shell.New("ip", args...).Run(); err != nil {
			errs = append(errs, fmt.Errorf("add route %s via %s: %w", cidr, t.ipro.defgate.device, err))
		}
	}
	if len(errs) != 0 {
		return errors.Join(errs...)
	}
	if len(t.routes) != 0 {
		if err := t.customRoutesAdd(); err != nil {
			return fmt.Errorf("add custom routes: %w", err)
		}
		return nil
	}
	if t.tun.Host() == "" {
		return nil
	}
	args := append([]string{"ro", "add", t.tun.Host()}, t.ipro.defgate.endpointArgs()...)
	if _, err := shell.New("ip", args...).Run(); err != nil {
		return fmt.Errorf("add route %s via %s: %w", t.tun.Host(), t.ipro.defgate.device, err)
	}
	return nil
}

func (t *Tunnel) deleteRoutes() error {
	var errs []error
	for _, cidr := range t.exclude {
		if _, err := shell.New("ip", "ro", "del", cidr).Run(); err != nil {
			if isRouteMissing(err) {
				continue
			}
			errs = append(errs, fmt.Errorf("delete route %s: %w", cidr, err))
		}
	}
	if len(t.routes) != 0 {
		if err := t.customRoutesDel(); err != nil {
			errs = append(errs, fmt.Errorf("delete custom routes: %w", err))
		}
		return errors.Join(errs...)
	}
	if t.tun.Host() != "" {
		if _, err := shell.New("ip", "ro", "del", t.tun.Host()).Run(); err != nil && !isRouteMissing(err) {
			errs = append(errs, fmt.Errorf("delete route %s: %w", t.tun.Host(), err))
		}
	}
	return errors.Join(errs...)
}

func isRouteMissing(err error) bool {
	return strings.Contains(err.Error(), "No such process")
}

func (t *Tunnel) disableReversePathFilter() error {
	if _, err := shell.New("sysctl", "net.ipv4.conf.all.rp_filter=0").Run(); err != nil {
		return fmt.Errorf("disable rp_filter for all: %w", err)
	}
	device := t.ipro.defgate.device
	if _, err := shell.New("sysctl", fmt.Sprintf("net.ipv4.conf.%s.rp_filter=0", device)).Run(); err != nil {
		return fmt.Errorf("disable rp_filter for %s: %w", device, err)
	}
	return nil
}
