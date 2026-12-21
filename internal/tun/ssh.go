package tun

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"t2s/internal/config"
	"t2s/pkg/shell"
)

type sshBackend struct {
	username  string
	host      string
	ip        string
	args      []string
	port      int
	localPort int
	*tunnel
}

func newSSH(cfg *config.Config) Backend {
	return &sshBackend{
		username:  cfg.SSH.Username,
		host:      cfg.SSH.Host,
		ip:        cfg.SSH.IP,
		args:      cfg.SSH.Args,
		port:      cfg.SSH.Port,
		localPort: cfg.RelayPort,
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

func (s *sshBackend) Run(ctx context.Context) <-chan error {
	errch := s.tunnel.start(ctx)
	go func() {
		if _, err := shell.NewContext(ctx, "ssh", s.opts()...).Run(); err != nil {
			if ctx.Err() != nil {
				return
			}
			if isRetryableSSHError(err) {
				report(errch, fmt.Errorf("ssh network error: %w", err))
				return
			}
			report(errch, fmt.Errorf("ssh: %w", err))
			return
		}
		if ctx.Err() == nil {
			report(errch, errors.New("ssh exited unexpectedly"))
		}
	}()
	return errch
}

func isRetryableSSHError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "No route to host") ||
		strings.Contains(msg, "Network is unreachable") ||
		strings.Contains(msg, "Connection timed out") ||
		strings.Contains(msg, "Temporary failure in name resolution")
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
	opts = append(opts,
		"-N",
		"-D", strconv.Itoa(s.localPort),
		fmt.Sprintf("%s@%s", s.username, s.host),
	)
	return opts
}
