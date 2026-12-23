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
	"strconv"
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
	ProtoHTTP  = "http"
)

// Supported SSH backend modes.
const (
	SSHModeSocks = "socks"
	SSHModeTun   = "tun"
)

var (
	// ErrUnsupportedProto is returned when socks.proto is not a supported protocol.
	ErrUnsupportedProto = errors.New("socks proto must be one of socks5/ss/relay/http")
	// ErrNotExists is returned when the config file does not exist.
	ErrNotExists = fmt.Errorf("config not found: %w", os.ErrNotExist)
)

func supportedProto(proto string) bool {
	return slices.Contains([]string{ProtoSocks, ProtoSS, ProtoRelay, ProtoHTTP}, proto)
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

// Socks configures the SOCKS, Shadowsocks, relay, or HTTP proxy backend.
type Socks struct {
	Proto    string `yaml:"proto"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Host     string `yaml:"host"`
	IP       string `yaml:"-"`
	Port     int    `yaml:"port"`
	Args     string `yaml:"args"`
}

// SSH configures the SSH tunnel backend. Mode "socks" uses ssh -D with
// tun2socks; mode "tun" uses ssh -w with point-to-point tun addressing.
type SSH struct {
	Username  string `yaml:"username"`
	Host      string `yaml:"host"`
	IP        string `yaml:"-"`
	Port      int    `yaml:"port"`
	Mode      string `yaml:"mode"`
	LocalIP   string `yaml:"local_ip"`
	RemoteIP  string `yaml:"remote_ip"`
	RemoteTun int    `yaml:"remote_tun"`
	// RemoteInterface is the outbound interface used for NAT on the SSH server.
	// When empty, t2s detects the interface of the remote default route.
	RemoteInterface string `yaml:"remote_interface"`
	// RemoteCommand overrides the generated remote tun setup command. It must
	// stay running for the lifetime of the tunnel.
	RemoteCommand string   `yaml:"remote_command"`
	Args          []string `yaml:"args"`

	LocalTun int `yaml:"-"`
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
	TLS        DNSTLS            `yaml:"tls"`
	DoT        DNSDoT            `yaml:"dot"`
	DoH        DNSDoH            `yaml:"doh"`
}

// DNSTLS configures the certificate shared by the DoT and DoH listeners.
type DNSTLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// DNSDoT configures the local DNS-over-TLS listener.
type DNSDoT struct {
	Enable bool   `yaml:"enable"`
	Listen string `yaml:"listen"`
	Port   int    `yaml:"port"`
}

// DNSDoH configures the local DNS-over-HTTPS listener.
type DNSDoH struct {
	Enable bool   `yaml:"enable"`
	Listen string `yaml:"listen"`
	Port   int    `yaml:"port"`
	Path   string `yaml:"path"`
}

// Resolver is a single upstream DNS resolver with an optional domain rule.
// Proto is one of udp, tcp, tcp-tls (alias for dot), dot, or doh. Path is the
// DoH endpoint path and SNI optionally overrides the TLS server name.
type Resolver struct {
	IP    string         `yaml:"ip"`
	Proto string         `yaml:"proto"`
	Port  int            `yaml:"port"`
	Path  string         `yaml:"path"`
	SNI   string         `yaml:"sni"`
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
			CustomRoutes: []string{},
			Metric:       512,
			Sleep:        0,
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
			Mode:     SSHModeSocks,
			LocalIP:  "100.64.255.1",
			RemoteIP: "100.64.255.2",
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
			TLS: DNSTLS{
				Cert: "/etc/t2s/tls/dns.crt",
				Key:  "/etc/t2s/tls/dns.key",
			},
			DoT: DNSDoT{
				Enable: false,
				Listen: "127.1.1.53",
				Port:   853,
			},
			DoH: DNSDoH{
				Enable: false,
				Listen: "127.1.1.53",
				Port:   443,
				Path:   "/dns-query",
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
	if cfg.Proxy.Type == "" {
		cfg.Proxy.Type = TypeSocks
	}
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
	if cfg.Socks.Port == 0 {
		cfg.Socks.Port = 1080
	}
	if cfg.SSH.Port == 0 {
		cfg.SSH.Port = 22
	}
	if cfg.SSH.Mode == "" {
		cfg.SSH.Mode = SSHModeSocks
	}
	if cfg.SSH.Mode == SSHModeTun {
		if cfg.SSH.LocalIP == "" {
			cfg.SSH.LocalIP = "100.64.255.1"
		}
		if cfg.SSH.RemoteIP == "" {
			cfg.SSH.RemoteIP = "100.64.255.2"
		}
	}
	if cfg.DNS.Records == nil {
		cfg.DNS.Records = map[string]string{}
	}
	if cfg.DNS.DoT.Listen == "" {
		cfg.DNS.DoT.Listen = cfg.DNS.Listen
	}
	if cfg.DNS.DoT.Port == 0 {
		cfg.DNS.DoT.Port = 853
	}
	if cfg.DNS.DoH.Listen == "" {
		cfg.DNS.DoH.Listen = cfg.DNS.Listen
	}
	if cfg.DNS.DoH.Port == 0 {
		cfg.DNS.DoH.Port = 443
	}
	if cfg.DNS.DoH.Path == "" {
		cfg.DNS.DoH.Path = "/dns-query"
	}
	for i := range cfg.DNS.Resolvers {
		r := &cfg.DNS.Resolvers[i]
		if r.Proto == "" {
			r.Proto = "udp"
		}
		if r.Port == 0 {
			switch r.Proto {
			case "dot", "tcp-tls":
				r.Port = 853
			case "doh":
				r.Port = 443
			default:
				r.Port = 53
			}
		}
		if r.Proto == "doh" && r.Path == "" {
			r.Path = "/dns-query"
		}
	}
}

func (cfg *Config) check() error {
	if cfg.Interface.Metric < 0 {
		return fmt.Errorf("interface.metric: invalid %d", cfg.Interface.Metric)
	}
	if cfg.Interface.Sleep < 0 {
		return fmt.Errorf("interface.sleep: invalid %d", cfg.Interface.Sleep)
	}

	switch cfg.Proxy.Type {
	case TypeSocks:
		if !supportedProto(cfg.Socks.Proto) {
			return fmt.Errorf("%w: got %q", ErrUnsupportedProto, cfg.Socks.Proto)
		}
		if cfg.Socks.Port <= 0 || cfg.Socks.Port > 65535 {
			return fmt.Errorf("socks.port: invalid %d", cfg.Socks.Port)
		}
	case TypeSSH:
		if cfg.SSH.Port <= 0 || cfg.SSH.Port > 65535 {
			return fmt.Errorf("ssh.port: invalid %d", cfg.SSH.Port)
		}
		switch cfg.SSH.Mode {
		case SSHModeSocks:
		case SSHModeTun:
			if err := validateIPv4("ssh.local_ip", cfg.SSH.LocalIP); err != nil {
				return err
			}
			if err := validateIPv4("ssh.remote_ip", cfg.SSH.RemoteIP); err != nil {
				return err
			}
			if cfg.SSH.LocalIP == cfg.SSH.RemoteIP {
				return errors.New("ssh.local_ip and ssh.remote_ip must differ")
			}
			unit, err := sshTunUnit(cfg.Interface.Device)
			if err != nil {
				return err
			}
			if cfg.SSH.RemoteTun < 0 || cfg.SSH.RemoteTun > 65535 {
				return fmt.Errorf("ssh.remote_tun: invalid %d", cfg.SSH.RemoteTun)
			}
			cfg.SSH.LocalTun = unit
		default:
			return fmt.Errorf("ssh.mode: unsupported %q", cfg.SSH.Mode)
		}
	case TypeChisel, TypeDNSTT:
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
		case "udp", "tcp", "tcp-tls", "dot", "doh":
		default:
			return fmt.Errorf("dns.resolvers[%d].proto: unsupported %q", i, resolver.Proto)
		}
		if resolver.Port <= 0 || resolver.Port > 65535 {
			return fmt.Errorf("dns.resolvers[%d].port: invalid %d", i, resolver.Port)
		}
		if resolver.Proto == "doh" && (!strings.HasPrefix(resolver.Path, "/") || strings.ContainsAny(resolver.Path, "?#")) {
			return fmt.Errorf("dns.resolvers[%d].path %q must start with / and contain no query or fragment", i, resolver.Path)
		}
	}

	for domain, ip := range cfg.DNS.Records {
		if net.ParseIP(ip) == nil || net.ParseIP(ip).To4() == nil {
			return fmt.Errorf("dns.records[%q]: %q is not a valid IPv4 address", domain, ip)
		}
	}

	if (cfg.DNS.TLS.Cert == "") != (cfg.DNS.TLS.Key == "") {
		return errors.New("dns.tls.cert and dns.tls.key must be set together")
	}
	if cfg.DNS.DoT.Enable || cfg.DNS.DoH.Enable {
		if !cfg.DNS.Enable {
			return errors.New("dns.enable is required when dns.dot or dns.doh is enabled")
		}
		if cfg.DNS.TLS.Cert == "" || cfg.DNS.TLS.Key == "" {
			return errors.New("dns.tls.cert and dns.tls.key are required when dns.dot or dns.doh is enabled")
		}
	}
	if cfg.DNS.DoT.Enable {
		if cfg.DNS.DoT.Listen == "" {
			return errors.New("dns.dot.listen is required when dns.dot.enable is true")
		}
		if cfg.DNS.DoT.Port <= 0 || cfg.DNS.DoT.Port > 65535 {
			return fmt.Errorf("dns.dot.port: invalid %d", cfg.DNS.DoT.Port)
		}
	}
	if cfg.DNS.DoH.Enable {
		if cfg.DNS.DoH.Listen == "" {
			return errors.New("dns.doh.listen is required when dns.doh.enable is true")
		}
		if cfg.DNS.DoH.Port <= 0 || cfg.DNS.DoH.Port > 65535 {
			return fmt.Errorf("dns.doh.port: invalid %d", cfg.DNS.DoH.Port)
		}
		if !strings.HasPrefix(cfg.DNS.DoH.Path, "/") || strings.ContainsAny(cfg.DNS.DoH.Path, "?#") {
			return fmt.Errorf("dns.doh.path %q must start with / and contain no query or fragment", cfg.DNS.DoH.Path)
		}
	}
	return nil
}

func validateIPv4(label, value string) error {
	ip := net.ParseIP(value)
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("%s: %q is not a valid IPv4 address", label, value)
	}
	return nil
}

func sshTunUnit(device string) (int, error) {
	suffix, ok := strings.CutPrefix(device, "tun")
	if !ok || suffix == "" {
		return 0, fmt.Errorf("interface.device %q must be tun<N> when ssh.mode is %q", device, SSHModeTun)
	}
	unit, err := strconv.Atoi(suffix)
	if err != nil || unit < 0 || unit > 65535 || suffix != strconv.Itoa(unit) {
		return 0, fmt.Errorf("interface.device %q must be tun<N> with N in 0..65535 when ssh.mode is %q", device, SSHModeTun)
	}
	return unit, nil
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
	case TypeSocks:
		if err := cfg.resolveBypassHost(cfg.Socks.Host, &cfg.Socks.IP, "socks host"); err != nil {
			return err
		}
	case TypeSSH:
		if err := cfg.resolveBypassHost(cfg.SSH.Host, &cfg.SSH.IP, "ssh host"); err != nil {
			return err
		}
	case TypeChisel:
		if err := cfg.resolveBypassHost(cfg.Chisel.Server, &cfg.Chisel.IP, "chisel server"); err != nil {
			return err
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

func (cfg *Config) resolveBypassHost(host string, dst *string, label string) error {
	if host == "" {
		return nil
	}
	ip, err := netutil.ResolveHost(host)
	if err != nil {
		return fmt.Errorf("resolve %s %q: %w", label, host, err)
	}
	*dst = ip
	if domain := netutil.GetDomain(host); domain != "" && net.ParseIP(domain) == nil {
		if _, exists := cfg.DNS.Records[domain]; !exists {
			cfg.DNS.Records[domain] = ip
		}
	}
	return nil
}

func resolverIP(resolver string) (string, error) {
	if !strings.Contains(resolver, "://") {
		host := netutil.GetDomain(resolver)
		if host == "" {
			return "", errors.New("resolver host is empty")
		}
		return netutil.ResolveIP(host)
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
