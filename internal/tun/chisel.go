package tun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	chclient "github.com/jpillora/chisel/client"

	"t2s/internal/config"
)

const (
	chiselKeepAlive    = 25 * time.Second
	chiselReadyTimeout = 10 * time.Second
)

type chiselBackend struct {
	server    string
	username  string
	password  string
	proxy     string
	ip        string
	relayPort int
	logger    *slog.Logger
	client    *chclient.Client
	*tunnel
}

func newChisel(cfg *config.Config, logger *slog.Logger) *chiselBackend {
	return &chiselBackend{
		server:    cfg.Chisel.Server,
		username:  cfg.Chisel.Username,
		password:  cfg.Chisel.Password,
		proxy:     cfg.Chisel.Proxy,
		ip:        cfg.Chisel.IP,
		relayPort: cfg.RelayPort,
		logger:    logger,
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

func (c *chiselBackend) Host() string { return c.ip }

func (c *chiselBackend) Run(ctx context.Context) <-chan error {
	errch := c.tunnel.start(ctx)

	client, err := newChiselClient(c.server, c.username, c.password, c.proxy, c.relayPort)
	if err != nil {
		report(errch, fmt.Errorf("chisel: %w", err))
		return errch
	}
	if err := client.Start(ctx); err != nil {
		_ = client.Close()
		report(errch, fmt.Errorf("start chisel: %w", err))
		return errch
	}
	c.client = client

	go func() {
		if err := client.Wait(); err != nil && ctx.Err() == nil {
			report(errch, fmt.Errorf("chisel: %w", err))
		}
	}()

	readyCtx, cancel := context.WithTimeout(ctx, chiselReadyTimeout)
	defer cancel()
	if !client.Ready(readyCtx) && ctx.Err() == nil {
		c.logger.Warn("chisel not ready", "timeout", chiselReadyTimeout)
	}
	return errch
}

func (c *chiselBackend) Stop() error {
	var errs []error
	if c.client != nil {
		if err := c.client.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close chisel: %w", err))
		}
	}
	if err := c.tunnel.Stop(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func normalizeChiselServer(server string) string {
	lower := strings.ToLower(server)
	switch {
	case strings.HasPrefix(lower, "ws://"):
		return "http://" + server[len("ws://"):]
	case strings.HasPrefix(lower, "wss://"):
		return "https://" + server[len("wss://"):]
	default:
		return server
	}
}

func newChiselClientConfig(server, username, password, proxy string, relayPort int) chclient.Config {
	return chclient.Config{
		Server:        normalizeChiselServer(server),
		Auth:          fmt.Sprintf("%s:%s", username, password),
		KeepAlive:     chiselKeepAlive,
		MaxRetryCount: -1,
		Headers:       http.Header{},
		Proxy:         proxy,
		TLS: chclient.TLSConfig{
			// Chisel servers are commonly deployed with self-signed certificates.
			SkipVerify: true,
		},
		// udpsocks exposes both TCP CONNECT and UDP ASSOCIATE on the same
		// local port; older Chisel servers keep serving TCP and reject UDP.
		Remotes: []string{fmt.Sprintf("127.0.0.1:%d:udpsocks", relayPort)},
	}
}

func newChiselClient(server, username, password, proxy string, relayPort int) (*chclient.Client, error) {
	cfg := newChiselClientConfig(server, username, password, proxy, relayPort)
	client, err := chclient.NewClient(&cfg)
	if err != nil {
		return nil, fmt.Errorf("create chisel client: %w", err)
	}
	return client, nil
}
