package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestDefaultSavesValidTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	if err := Default(path); err != nil {
		t.Fatalf("Default() error = %v", err)
	}

	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New(default template) error = %v", err)
	}
	if cfg.Proxy.Type != TypeSocks {
		t.Errorf("proxy type = %q, want %q", cfg.Proxy.Type, TypeSocks)
	}
	if !cfg.DNS.Enable || !cfg.DNS.Render || !cfg.DNS.Resolvectl {
		t.Errorf("dns flags = %+v, want all true", cfg.DNS)
	}
	if cfg.RelayPort <= 0 || cfg.RelayPort > 65535 {
		t.Errorf("relay port = %d, want 1..65535", cfg.RelayPort)
	}
}

func TestDefaultUsesXDGConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	if err := Default(""); err != nil {
		t.Fatalf("Default(\"\") error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, configFileName)); err != nil {
		t.Fatalf("default config was not created: %v", err)
	}
}

func TestNewAppliesDefaultsWithoutDNSPointerPanic(t *testing.T) {
	path := writeConfig(t, "proxy:\n  type: socks\n")

	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if cfg.Proxy.Type != TypeSocks {
		t.Errorf("proxy type = %q, want %q", cfg.Proxy.Type, TypeSocks)
	}
	if cfg.Interface.Device != "tun0" {
		t.Errorf("device = %q, want tun0", cfg.Interface.Device)
	}
	if len(cfg.Interface.CustomRoutes) != 0 {
		t.Errorf("custom routes = %#v, want empty", cfg.Interface.CustomRoutes)
	}
	if cfg.Interface.Metric != 512 {
		t.Errorf("metric = %d, want 512", cfg.Interface.Metric)
	}
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		if !slices.Contains(cfg.Interface.ExcludeNets, cidr) {
			t.Errorf("exclude nets = %v, want %s", cfg.Interface.ExcludeNets, cidr)
		}
	}
	if cfg.Socks.Proto != ProtoSocks {
		t.Errorf("socks proto = %q, want %q", cfg.Socks.Proto, ProtoSocks)
	}
	if cfg.Socks.Port != 1080 {
		t.Errorf("socks port = %d, want 1080", cfg.Socks.Port)
	}
	if cfg.SSH.Port != 22 {
		t.Errorf("ssh port = %d, want 22", cfg.SSH.Port)
	}
	if cfg.SSH.Mode != SSHModeSocks {
		t.Errorf("ssh mode = %q, want %q", cfg.SSH.Mode, SSHModeSocks)
	}
	if cfg.DNS.Enable || cfg.DNS.Render || cfg.DNS.Resolvectl {
		t.Errorf("omitted dns bools must default to false: %+v", cfg.DNS)
	}
	if cfg.DNS.Records == nil {
		t.Error("dns.records must be initialized to a non-nil map")
	}
	if cfg.DNS.DoT.Port != 853 || cfg.DNS.DoH.Port != 443 || cfg.DNS.DoH.Path != "/dns-query" {
		t.Errorf("dot/doh defaults = %+v / %+v, want ports 853/443 and path /dns-query", cfg.DNS.DoT, cfg.DNS.DoH)
	}
	if cfg.DNS.DoT.Listen != cfg.DNS.Listen || cfg.DNS.DoH.Listen != cfg.DNS.Listen {
		t.Errorf("dot/doh listen defaults = %q/%q, want %q", cfg.DNS.DoT.Listen, cfg.DNS.DoH.Listen, cfg.DNS.Listen)
	}
}

func TestNewAcceptsSupportedSocksProtos(t *testing.T) {
	for _, proto := range []string{ProtoSocks, ProtoSS, ProtoRelay, ProtoHTTP} {
		t.Run(proto, func(t *testing.T) {
			path := writeConfig(t, "proxy:\n  type: socks\nsocks:\n  proto: "+proto+"\n")
			if _, err := New(path); err != nil {
				t.Fatalf("New() error = %v for proto %q", err, proto)
			}
		})
	}
}

func TestNewValidatesSocksProtoOnlyForSocksProxy(t *testing.T) {
	sshPath := writeConfig(t, `proxy:
  type: ssh
socks:
  proto: invalid
`)
	if _, err := New(sshPath); err != nil {
		t.Fatalf("ssh config with unused invalid socks.proto error = %v", err)
	}

	socksPath := writeConfig(t, `proxy:
  type: socks
socks:
  proto: invalid
`)
	_, err := New(socksPath)
	if !errors.Is(err, ErrUnsupportedProto) {
		t.Fatalf("New() error = %v, want ErrUnsupportedProto", err)
	}
}

func TestNewValidatesProxyAndDNS(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "unsupported proxy",
			content: "proxy:\n  type: unknown\n",
			want:    "unsupported proxy type",
		},
		{
			name:    "negative interface metric",
			content: "proxy:\n  type: socks\ninterface:\n  metric: -1\n",
			want:    "interface.metric",
		},
		{
			name:    "negative interface sleep",
			content: "proxy:\n  type: socks\ninterface:\n  sleep: -1\n",
			want:    "interface.sleep",
		},
		{
			name:    "invalid socks port",
			content: "proxy:\n  type: socks\nsocks:\n  port: 70000\n",
			want:    "socks.port",
		},
		{
			name:    "invalid ssh port",
			content: "proxy:\n  type: ssh\nssh:\n  port: 70000\n",
			want:    "ssh.port",
		},
		{
			name:    "dns without listen",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  resolvers:\n    - ip: 1.1.1.1\n",
			want:    "dns.listen",
		},
		{
			name:    "dns without resolvers",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  listen: 127.0.0.1\n",
			want:    "dns.resolvers",
		},
		{
			name:    "invalid resolver proto",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n      proto: bad\n      port: 53\n",
			want:    "unsupported",
		},
		{
			name:    "invalid resolver port",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n      proto: udp\n      port: 70000\n",
			want:    "port",
		},
		{
			name:    "invalid static record",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  records:\n    test.lan: not-an-ip\n",
			want:    "IPv4",
		},
		{
			name:    "invalid resolver rule",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n      proto: udp\n      port: 53\n      rule: \"[\"\n",
			want:    "compile dns rule",
		},
		{
			name:    "tls cert without key",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  tls:\n    cert: /tmp/dns.crt\n",
			want:    "must be set together",
		},
		{
			name:    "dot without dns enabled",
			content: "proxy:\n  type: socks\ndns:\n  listen: 127.0.0.1\n  tls:\n    cert: /tmp/dns.crt\n    key: /tmp/dns.key\n  dot:\n    enable: true\n",
			want:    "dns.enable is required",
		},
		{
			name:    "doh without tls",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n  doh:\n    enable: true\n",
			want:    "dns.tls.cert and dns.tls.key are required",
		},
		{
			name:    "invalid dot port",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n  tls:\n    cert: /tmp/dns.crt\n    key: /tmp/dns.key\n  dot:\n    enable: true\n    port: 70000\n",
			want:    "dns.dot.port",
		},
		{
			name:    "invalid doh path",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n  tls:\n    cert: /tmp/dns.crt\n    key: /tmp/dns.key\n  doh:\n    enable: true\n    path: dns-query\n",
			want:    "dns.doh.path",
		},
		{
			name:    "invalid upstream doh path",
			content: "proxy:\n  type: socks\ndns:\n  enable: true\n  listen: 127.0.0.1\n  resolvers:\n    - ip: 1.1.1.1\n      proto: doh\n      path: dns-query\n      rule: \".*\"\n",
			want:    "dns.resolvers[0].path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(writeConfig(t, tt.content))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNewSSHTunModeDefaults(t *testing.T) {
	path := writeConfig(t, `proxy:
  type: ssh
interface:
  device: tun3
ssh:
  mode: tun
  host: 1.3.3.8
  remote_interface: eth0
`)
	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if cfg.SSH.LocalIP != "100.64.255.1" || cfg.SSH.RemoteIP != "100.64.255.2" {
		t.Errorf("ssh IPs = %q / %q, want defaults", cfg.SSH.LocalIP, cfg.SSH.RemoteIP)
	}
	if cfg.SSH.LocalTun != 3 {
		t.Errorf("ssh local tun = %d, want 3", cfg.SSH.LocalTun)
	}
	if cfg.SSH.RemoteInterface != "eth0" {
		t.Errorf("ssh remote interface = %q, want eth0", cfg.SSH.RemoteInterface)
	}
	if cfg.SSH.RemoteCommand != "" {
		t.Errorf("ssh remote command = %q, want empty for generated setup", cfg.SSH.RemoteCommand)
	}
}

func TestNewValidatesSSHTunMode(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name: "invalid mode",
			content: `proxy:
  type: ssh
ssh:
  mode: ppp
`,
			want: "ssh.mode",
		},
		{
			name: "invalid local ip",
			content: `proxy:
  type: ssh
ssh:
  mode: tun
  local_ip: not-an-ip
`,
			want: "ssh.local_ip",
		},
		{
			name: "invalid remote ip",
			content: `proxy:
  type: ssh
ssh:
  mode: tun
  remote_ip: 2001:db8::2
`,
			want: "ssh.remote_ip",
		},
		{
			name: "same ips",
			content: `proxy:
  type: ssh
ssh:
  mode: tun
  local_ip: 100.64.255.1
  remote_ip: 100.64.255.1
`,
			want: "must differ",
		},
		{
			name: "invalid device",
			content: `proxy:
  type: ssh
interface:
  device: utun0
ssh:
  mode: tun
`,
			want: "interface.device",
		},
		{
			name: "non-canonical device",
			content: `proxy:
  type: ssh
interface:
  device: tun01
ssh:
  mode: tun
`,
			want: "interface.device",
		},
		{
			name: "negative remote tun",
			content: `proxy:
  type: ssh
ssh:
  mode: tun
  remote_tun: -1
`,
			want: "ssh.remote_tun",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(writeConfig(t, tt.content))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNewAppliesDoTAndDoHDefaults(t *testing.T) {
	path := writeConfig(t, `proxy:
  type: socks
dns:
  enable: true
  listen: 127.0.0.1
  resolvers:
    - ip: 1.1.1.1
      rule: ".*"
  tls:
    cert: /tmp/dns.crt
    key: /tmp/dns.key
  dot:
    enable: true
  doh:
    enable: true
`)
	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if cfg.DNS.DoT.Listen != "127.0.0.1" || cfg.DNS.DoT.Port != 853 {
		t.Errorf("dot defaults = %+v, want 127.0.0.1:853", cfg.DNS.DoT)
	}
	if cfg.DNS.DoH.Listen != "127.0.0.1" || cfg.DNS.DoH.Port != 443 || cfg.DNS.DoH.Path != "/dns-query" {
		t.Errorf("doh defaults = %+v, want 127.0.0.1:443 /dns-query", cfg.DNS.DoH)
	}
}

func TestNewAppliesResolverDefaults(t *testing.T) {
	path := writeConfig(t, `proxy:
  type: socks
dns:
  listen: 127.0.0.1
  resolvers:
    - ip: 1.1.1.1
      rule: ".*"
`)
	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if len(cfg.DNS.Resolvers) != 1 {
		t.Fatalf("resolvers = %d, want 1", len(cfg.DNS.Resolvers))
	}
	resolver := cfg.DNS.Resolvers[0]
	if resolver.Proto != "udp" || resolver.Port != 53 || resolver.Re == nil {
		t.Errorf("resolver defaults = %+v, want udp/53 and compiled rule", resolver)
	}
}

func TestNewAppliesUpstreamDoTDoHDefaults(t *testing.T) {
	path := writeConfig(t, `proxy:
  type: socks
dns:
  listen: 127.0.0.1
  resolvers:
    - ip: 1.1.1.1
      proto: dot
      rule: ".*"
    - ip: 1.1.1.1
      proto: doh
      rule: ".*"
`)
	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if len(cfg.DNS.Resolvers) != 2 {
		t.Fatalf("resolvers = %d, want 2", len(cfg.DNS.Resolvers))
	}
	dot := cfg.DNS.Resolvers[0]
	if dot.Port != 853 {
		t.Errorf("dot resolver port = %d, want 853", dot.Port)
	}
	doh := cfg.DNS.Resolvers[1]
	if doh.Port != 443 || doh.Path != "/dns-query" {
		t.Errorf("doh resolver defaults = %+v, want port 443 and path /dns-query", doh)
	}
}

func TestNewMissingConfig(t *testing.T) {
	_, err := New(filepath.Join(t.TempDir(), "missing.yaml"))
	if !errors.Is(err, ErrNotExists) {
		t.Fatalf("New() error = %v, want ErrNotExists", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New() error = %v, want os.ErrNotExist", err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := defaultConfig()
	cfg.Proxy.Type = TypeChisel
	cfg.Chisel.Server = "https://1.1.1.1"
	cfg.DNS.Enable = false

	if err := cfg.Save(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	loaded, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if loaded.Proxy.Type != TypeChisel {
		t.Errorf("proxy type = %q, want %q", loaded.Proxy.Type, TypeChisel)
	}
	if loaded.Chisel.Server != "https://1.1.1.1" {
		t.Errorf("chisel server = %q", loaded.Chisel.Server)
	}
	if loaded.Chisel.IP != "1.1.1.1" {
		t.Errorf("chisel IP = %q, want 1.1.1.1", loaded.Chisel.IP)
	}
	if loaded.DNS.Enable {
		t.Error("dns.enable should stay false after round trip")
	}
}

func TestNewResolvesSocksAndSSHLiteralHosts(t *testing.T) {
	socksPath := writeConfig(t, "proxy:\n  type: socks\nsocks:\n  host: 1.3.3.7\n")
	socksCfg, err := New(socksPath)
	if err != nil {
		t.Fatalf("socks New() error = %v", err)
	}
	if socksCfg.Socks.IP != "1.3.3.7" {
		t.Fatalf("socks IP = %q, want 1.3.3.7", socksCfg.Socks.IP)
	}

	sshPath := writeConfig(t, "proxy:\n  type: ssh\nssh:\n  host: 1.3.3.8\n")
	sshCfg, err := New(sshPath)
	if err != nil {
		t.Fatalf("ssh New() error = %v", err)
	}
	if sshCfg.SSH.IP != "1.3.3.8" {
		t.Fatalf("ssh IP = %q, want 1.3.3.8", sshCfg.SSH.IP)
	}
}

func TestNewResolvesChiselLiteralHost(t *testing.T) {
	path := writeConfig(t, `proxy:
  type: chisel
chisel:
  server: https://1.1.1.1
`)
	cfg, err := New(path)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if cfg.Chisel.IP != "1.1.1.1" {
		t.Fatalf("chisel IP = %q, want 1.1.1.1", cfg.Chisel.IP)
	}
	if got := cfg.DNS.Records["1.1.1.1"]; got != "" {
		t.Fatalf("IP literal must not be added as a DNS record, got %q", got)
	}
}

func TestResolverIPLiteralHosts(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "udp://1.1.1.1:53", want: "1.1.1.1"},
		{input: "udp://1.1.1.1", want: "1.1.1.1"},
		{input: "dot://8.8.8.8", want: "8.8.8.8"},
		{input: "https://1.1.1.1/dns-query", want: "1.1.1.1"},
		{input: "8.8.8.8:53", want: "8.8.8.8"},
		{input: "8.8.8.8", want: "8.8.8.8"},
		{input: "tcp://1.1.1.1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := resolverIP(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolverIP(%q) error = nil, want error", tt.input)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolverIP(%q) error = %v", tt.input, err)
			}
			if got != tt.want {
				t.Fatalf("resolverIP(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
