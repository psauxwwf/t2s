package tun

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"t2s/internal/config"
	"t2s/pkg/shell"
)

const sshTunReadyTimeout = 15 * time.Second

type sshBackend struct {
	username        string
	host            string
	ip              string
	args            []string
	port            int
	localPort       int
	mode            string
	localIP         string
	remoteIP        string
	localTun        int
	remoteTun       int
	remoteInterface string
	remoteCommand   string
	cancel          context.CancelFunc
	done            chan struct{}
	*tunnel
}

func newSSH(cfg *config.Config) Backend {
	mode := cfg.SSH.Mode
	if mode == "" {
		mode = config.SSHModeSocks
	}
	return &sshBackend{
		username:        cfg.SSH.Username,
		host:            cfg.SSH.Host,
		ip:              cfg.SSH.IP,
		args:            cfg.SSH.Args,
		port:            cfg.SSH.Port,
		localPort:       cfg.RelayPort,
		mode:            mode,
		localIP:         cfg.SSH.LocalIP,
		remoteIP:        cfg.SSH.RemoteIP,
		localTun:        cfg.SSH.LocalTun,
		remoteTun:       cfg.SSH.RemoteTun,
		remoteInterface: cfg.SSH.RemoteInterface,
		remoteCommand:   cfg.SSH.RemoteCommand,
		tunnel: newTunnel(
			cfg.Interface.Device,
			config.ProtoSocks,
			"",
			"",
			"127.0.0.1",
			"",
			cfg.RelayPort,
		),
	}
}

func (s *sshBackend) Host() string { return bypassHost(s.host, s.ip) }

func (s *sshBackend) Route() Route {
	if s.mode == config.SSHModeTun {
		return Route{
			Address: s.localIP + "/32",
			Peer:    s.remoteIP + "/32",
			Gateway: s.remoteIP,
		}
	}
	return s.tunnel.Route()
}

func (s *sshBackend) Run(ctx context.Context) <-chan error {
	if s.mode == config.SSHModeTun {
		return s.runTun(ctx)
	}
	errch := s.tunnel.start(ctx)
	go func() {
		if _, err := shell.NewContext(ctx, "ssh", s.opts()...).Run(); err != nil {
			if ctx.Err() != nil {
				return
			}
			report(errch, wrapSSHError(err, "ssh exited unexpectedly"))
			return
		}
		if ctx.Err() == nil {
			report(errch, errors.New("ssh exited unexpectedly"))
		}
	}()
	return errch
}

func (s *sshBackend) runTun(ctx context.Context) <-chan error {
	errch := make(chan error, 1)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done

	result := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := shell.NewContext(runCtx, "ssh", s.opts()...).Run()
		result <- err
	}()

	if err := s.waitTunDevice(runCtx, result); err != nil {
		cancel()
		if ctx.Err() == nil {
			report(errch, err)
		}
		return errch
	}
	go func() {
		err := <-result
		if runCtx.Err() != nil {
			return
		}
		report(errch, wrapSSHError(err, "ssh exited unexpectedly"))
	}()
	return errch
}

func (s *sshBackend) waitTunDevice(ctx context.Context, result <-chan error) error {
	timer := time.NewTimer(sshTunReadyTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := net.InterfaceByName(s.device); err == nil {
			return nil
		}
		select {
		case err := <-result:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return wrapSSHError(err, "ssh exited before tun device appeared")
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("ssh: tun device %s did not appear within %s", s.device, sshTunReadyTimeout)
		case <-ticker.C:
		}
	}
}

func (s *sshBackend) Stop() error {
	if s.mode == config.SSHModeTun {
		if s.cancel != nil {
			s.cancel()
		}
		if s.done != nil {
			<-s.done
		}
		return nil
	}
	return s.tunnel.Stop()
}

func isRetryableSSHError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "No route to host") ||
		strings.Contains(msg, "Network is unreachable") ||
		strings.Contains(msg, "Connection timed out") ||
		strings.Contains(msg, "Temporary failure in name resolution")
}

func wrapSSHError(err error, fallback string) error {
	if err == nil {
		return errors.New(fallback)
	}
	if isRetryableSSHError(err) {
		return fmt.Errorf("ssh network error: %w", err)
	}
	return fmt.Errorf("ssh: %w", err)
}

func (s *sshBackend) tunRemoteCommand() string {
	iface := `iface=$(as_root ip -4 route show default | awk '{for (i=1; i<=NF; i++) if ($i=="dev") {print $(i+1); exit}}')`
	if s.remoteInterface != "" {
		iface = "iface=" + shellQuote(s.remoteInterface)
	}
	return fmt.Sprintf(`set -e
as_root() {
  if [ "$(id -u)" -eq 0 ]; then "$@"; else sudo "$@"; fi
}
tun=tun%[3]d
as_root ip addr replace %[1]s/32 peer %[2]s/32 dev "$tun"
as_root ip link set "$tun" up
as_root sysctl -w net.ipv4.ip_forward=1 >/dev/null || [ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ]
%[4]s
if [ -n "$iface" ] && as_root iptables --version >/dev/null 2>&1; then
  if ! as_root iptables -t nat -C POSTROUTING -s %[2]s/32 -o "$iface" -j MASQUERADE 2>/dev/null; then
    as_root iptables -t nat -A POSTROUTING -s %[2]s/32 -o "$iface" -j MASQUERADE
  fi
fi
sleep 2147483647`, s.remoteIP, s.localIP, s.remoteTun, iface)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func (s *sshBackend) opts() []string {
	opts := []string{
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ConnectTimeout=10",
	}
	if s.port != 22 {
		opts = append(opts, "-p", strconv.Itoa(s.port))
	}
	opts = append(opts, s.args...)
	destination := fmt.Sprintf("%s@%s", s.username, s.host)
	if s.mode == config.SSHModeTun {
		opts = append(opts, "-w", fmt.Sprintf("%d:%d", s.localTun, s.remoteTun))
		command := s.remoteCommand
		if command == "" {
			command = s.tunRemoteCommand()
		}
		return append(opts, destination, command)
	}
	opts = append(opts,
		"-N",
		"-D", strconv.Itoa(s.localPort),
		destination,
	)
	return opts
}
