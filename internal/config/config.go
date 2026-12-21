// Package config loads, validates, and saves t2s configuration files.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	netutil "t2s/pkg/net"
)

const configFileName = "config.yaml"

// Supported proxy backend types.
const (
	TypeSocks  = "socks"
	TypeSSH    = "ssh"
	TypeChisel = "chisel"
	TypeDNSTT  = "dnstt"
)

// Supported SOCKS backend protocols.
const (
	ProtoSocks = "socks5"
	ProtoSS    = "ss"
	ProtoRelay = "relay"
)

var (
	// ErrProtoContains is returned when socks.proto is not a supported protocol.
	ErrProtoContains = errors.New("socks proto must be one of socks5/ss/relay")
	// ErrNotExists is returned when the config file does not exist.
	ErrNotExists = fmt.Errorf("config not found: %w", os.ErrNotExist)
)

func protoContains(proto string) bool {
	return slices.Contains([]string{ProtoSocks, ProtoSS, ProtoRelay}, proto)
}

// Proxy selects the tunnel backend.
type Proxy struct {
	Type string `yaml:"type"`
}

// Interface configures the tun device and routing behavior.
type Interface struct {
	Device       string   `yaml:"device"`
	ExcludeNets  []string `yaml:"exclude"`
	CustomRoutes []string `yaml:"custom_routes"`
	Metric       int      `yaml:"metric"`
	Sleep        int      `yaml:"sleep"`
}

// Socks configures the SOCKS, Shadowsocks, or relay backend.
type Socks struct {
	Proto    string `yaml:"proto"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Args     string `yaml:"args"`
}

// SSH configures the SSH SOCKS tunnel backend.
type SSH struct {
	Username string   `yaml:"username"`
	Host     string   `yaml:"host"`
	Port     int      `yaml:"port"`
	Args     []string `yaml:"args"`
}

// Chisel configures the chisel client backend.
type Chisel struct {
	Server   string `yaml:"server"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Proxy    string `yaml:"proxy"`
	IP       string `yaml:"-"`
}

// DNSTT configures the DNS tunnel backend.
type DNSTT struct {
	Resolver string `yaml:"resolver"`
	Pubkey   string `yaml:"pubkey"`
	Domain   string `yaml:"domain"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	IP       string `yaml:"-"`
}

// DNS configures the local DNS listener and resolver rules.
type DNS struct {
	Enable     bool              `yaml:"enable"`
	Listen     string            `yaml:"listen"`
	Search     []string          `yaml:"search"`
	Render     bool              `yaml:"render"`
	Resolvectl bool              `yaml:"resolvectl"`
	Resolvers  []Resolver        `yaml:"resolvers"`
	Records    map[string]string `yaml:"records"`
}

// Resolver is a single upstream DNS resolver with an optional domain rule.
type Resolver struct {
	IP    string         `yaml:"ip"`
	Proto string         `yaml:"proto"`
	Port  int            `yaml:"port"`
	Rule  string         `yaml:"rule"`
	Re    *regexp.Regexp `yaml:"-"`
}

// Config is the complete t2s configuration.
type Config struct {
	Proxy     Proxy     `yaml:"proxy"`
	Interface Interface `yaml:"interface"`
	Socks     Socks     `yaml:"socks"`
	SSH       SSH       `yaml:"ssh"`
	Chisel    Chisel    `yaml:"chisel"`
	DNSTT     DNSTT     `yaml:"dnstt"`
	DNS       DNS       `yaml:"dns"`

	RelayPort int `yaml:"-"`
}

func defaultConfig() Config {
	return Config{
		Interface: Interface{
			Device: "tun0",
			ExcludeNets: []string{
				"10.0.0.0/8",
				"172.16.0.0/12",
				"192.168.0.0/16",
			},
			CustomRoutes: []string{
				"1.3.3.10/32 via 192.168.0.1 dev wlp3s0",
				"1.3.3.11/32 via 192.168.0.1 dev wlp3s0",
			},
			Metric: 512,
			Sleep:  0,
		},
		Proxy: Proxy{Type: TypeSocks},
		Socks: Socks{
			Proto:    ProtoSocks,
			Username: "username",
			Password: "password",
			Host:     "1.3.3.7",
			Port:     1080,
			Args:     "nodelay=true",
		},
		SSH: SSH{
			Username: "user",
			Host:     "ssh.host.com",
			Port:     22,
			Args: []string{
				"-o",
				"ProxyCommand=cloudflared access ssh --hostname %h",
			},
		},
		Chisel: Chisel{
			Server:   "https://chisel.domain.xyz",
			Username: "username",
			Password: "password",
			Proxy:    "socks5h://proxy_username:proxy_password@1.3.3.7:1080",
		},
		DNSTT: DNSTT{
			Resolver: "udp://1.1.1.1:53",
			Pubkey:   "key",
			Domain:   "t.domain.xyz",
			Username: "username",
			Password: "password",
		},
		DNS: DNS{
			Enable:     true,
			Listen:     "127.1.1.53",
			Search:     []string{"domain.com", "example.com"},
			Render:     true,
			Resolvectl: true,
			Resolvers: []Resolver{
				{IP: "1.1.1.1", Proto: "tcp", Port: 53, Rule: ".*"},
				{IP: "10.10.10.10", Proto: "udp", Port: 53, Rule: `.*github\.com`},
			},
			Records: map[string]string{
				"test.lan": "10.10.10.10",
			},
		},
	}
}

func defaultPath() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, configFileName), nil
	}
	current, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("detect config path: %w", err)
	}
	return filepath.Join(current.HomeDir, ".config", "t2s", configFileName), nil
}

// Default writes the full example configuration to path, or to the default
// config path when path is empty.
func Default(path string) error {
	cfg := defaultConfig()
	return cfg.Save(path)
}

// New loads and validates the configuration from filename, or from the default
// config path when filename is empty. It also allocates a free local relay port
// and resolves backend hostnames.
func New(filename string) (*Config, error) {
	if filename == "" {
		path, err := defaultPath()
		if err != nil {
			return nil, err
		}
		filename = path
	}

	data, err := os.ReadFile(filename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotExists
		}
		return nil, fmt.Errorf("read config %s: %w", filename, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", filename, err)
	}
	applyDefaults(&cfg)

	port, err := netutil.RandomPort()
	if err != nil {
		return nil, fmt.Errorf("allocate relay port: %w", err)
	}
	cfg.RelayPort = port

	for _, validate := range []func() error{
		cfg.check,
		cfg.prepareResolvers,
		cfg.lookup,
	} {
		if err := validate(); err != nil {
			return nil, err
		}
	}
	return &cfg, nil
}

func applyDefaults(cfg *Config) {
	if cfg.Interface.Device == "" {
		cfg.Interface.Device = "tun0"
	}
	if cfg.Interface.Metric == 0 {
		cfg.Interface.Metric = 512
	}
	if cfg.Interface.ExcludeNets == nil {
		cfg.Interface.ExcludeNets = []string{
			"10.0.0.0/8",
			"172.16.0.0/12",
			"192.168.0.0/16",
		}
	}
	if cfg.Socks.Proto == "" {
		cfg.Socks.Proto = ProtoSocks
	}
	if cfg.SSH.Port == 0 {
		cfg.SSH.Port = 22
	}
	if cfg.DNS.Records == nil {
		cfg.DNS.Records = map[string]string{}
	}
	for i := range cfg.DNS.Resolvers {
		if cfg.DNS.Resolvers[i].Proto == "" {
			cfg.DNS.Resolvers[i].Proto = "udp"
		}
		if cfg.DNS.Resolvers[i].Port == 0 {
			cfg.DNS.Resolvers[i].Port = 53
		}
	}
}

func (cfg *Config) check() error {
	switch cfg.Proxy.Type {
	case TypeSocks:
		if !protoContains(cfg.Socks.Proto) {
			return fmt.Errorf("%w: got %q", ErrProtoContains, cfg.Socks.Proto)
		}
	case TypeSSH, TypeChisel, TypeDNSTT:
	default:
		return fmt.Errorf("unsupported proxy type %q", cfg.Proxy.Type)
	}

	if cfg.DNS.Enable {
		if cfg.DNS.Listen == "" {
			return errors.New("dns.listen is required when dns.enable is true")
		}
		if len(cfg.DNS.Resolvers) == 0 {
			return errors.New("dns.resolvers is required when dns.enable is true")
		}
	}

	for i, resolver := range cfg.DNS.Resolvers {
		if resolver.IP == "" {
			return fmt.Errorf("dns.resolvers[%d].ip is required", i)
		}
		switch resolver.Proto {
		case "udp", "tcp", "tcp-tls":
		default:
			return fmt.Errorf("dns.resolvers[%d].proto: unsupported %q", i, resolver.Proto)
		}
		if resolver.Port <= 0 || resolver.Port > 65535 {
			return fmt.Errorf("dns.resolvers[%d].port: invalid %d", i, resolver.Port)
		}
	}

	for domain, ip := range cfg.DNS.Records {
		if net.ParseIP(ip) == nil || net.ParseIP(ip).To4() == nil {
			return fmt.Errorf("dns.records[%q]: %q is not a valid IPv4 address", domain, ip)
		}
	}
	return nil
}

func (cfg *Config) prepareResolvers() error {
	for i := range cfg.DNS.Resolvers {
		re, err := regexp.Compile(cfg.DNS.Resolvers[i].Rule)
		if err != nil {
			return fmt.Errorf("compile dns rule %q: %w", cfg.DNS.Resolvers[i].Rule, err)
		}
		cfg.DNS.Resolvers[i].Re = re
	}
	return nil
}

func (cfg *Config) lookup() error {
	switch cfg.Proxy.Type {
	case TypeChisel:
		ip, err := netutil.ResolveHost(cfg.Chisel.Server)
		if err != nil {
			return fmt.Errorf("resolve chisel server %q: %w", cfg.Chisel.Server, err)
		}
		cfg.Chisel.IP = ip
		if domain := netutil.GetDomain(cfg.Chisel.Server); domain != "" {
			cfg.DNS.Records[domain] = ip
		}
	case TypeDNSTT:
		ip, err := resolverIP(cfg.DNSTT.Resolver)
		if err != nil {
			return fmt.Errorf("resolve dnstt resolver %q: %w", cfg.DNSTT.Resolver, err)
		}
		cfg.DNSTT.IP = ip
	}
	return nil
}

func resolverIP(resolver string) (string, error) {
	if !strings.Contains(resolver, "://") {
		return netutil.ResolveIP(netutil.ToIP(resolver))
	}

	u, err := url.Parse(resolver)
	if err != nil {
		return "", fmt.Errorf("parse resolver URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		return netutil.ResolveHost(resolver)
	case "udp", "dot":
		host := u.Hostname()
		if host == "" {
			return "", errors.New("resolver host is empty")
		}
		return netutil.ResolveIP(host)
	default:
		return "", fmt.Errorf("unsupported resolver scheme %q", u.Scheme)
	}
}

// Save writes the configuration to path, or to the default config path when
// path is empty. Parent directories are created as needed.
func (cfg *Config) Save(path string) error {
	if path == "" {
		path, err := defaultPath()
		if err != nil {
			return err
		}
		return cfg.Save(path)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}
