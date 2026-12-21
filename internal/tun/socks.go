package tun

import "t2s/internal/config"

func newSocks(cfg *config.Config) Backend {
	return newTunnel(
		cfg.Interface.Device,
		cfg.Socks.Proto,
		cfg.Socks.Username,
		cfg.Socks.Password,
		bypassHost(cfg.Socks.Host, cfg.Socks.IP),
		cfg.Socks.Args,
		cfg.Socks.Port,
	)
}
