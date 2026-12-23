//go:build e2e

// Package e2e contains Docker end-to-end tests for t2s tunnel backends.
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeSingBoxConfig(t *testing.T, port int, method, password string) string {
	t.Helper()
	content := fmt.Sprintf(`{
  "log": {"level": "error"},
  "inbounds": [{
    "type": "shadowsocks",
    "listen": "0.0.0.0",
    "listen_port": %d,
    "method": %q,
    "password": %q
  }],
  "outbounds": [{"type": "direct"}]
}`, port, method, password)
	path := filepath.Join(t.TempDir(), "sing-box.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write sing-box config: %v", err)
	}
	return path
}

func TestSocksBackends(t *testing.T) {
	tests := []struct {
		name     string
		listener string
		ssMethod string
		ssServer string
		proto    string
		username string
		password string
		port     int
	}{
		{
			name:     "socks5",
			listener: "socks5://user:pass@:1080",
			proto:    "socks5",
			username: "user",
			password: "pass",
			port:     1080,
		},
		{
			name:     "relay",
			listener: "relay://user:pass@:8421",
			proto:    "relay",
			username: "user",
			password: "pass",
			port:     8421,
		},
		{
			name:     "http",
			listener: "http://user:pass@:8080",
			proto:    "http",
			username: "user",
			password: "pass",
			port:     8080,
		},
		{
			name:     "ss-chacha20-ietf-poly1305",
			ssMethod: "chacha20-ietf-poly1305",
			proto:    "ss",
			username: "chacha20-ietf-poly1305",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aead-alias",
			ssMethod: "chacha20-ietf-poly1305",
			proto:    "ss",
			username: "AEAD_CHACHA20_POLY1305",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-128-gcm",
			ssMethod: "aes-128-gcm",
			proto:    "ss",
			username: "aes-128-gcm",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-192-gcm",
			ssMethod: "aes-192-gcm",
			ssServer: "singbox",
			proto:    "ss",
			username: "aes-192-gcm",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-256-gcm",
			ssMethod: "aes-256-gcm",
			proto:    "ss",
			username: "aes-256-gcm",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-xchacha20-ietf-poly1305",
			ssMethod: "xchacha20-ietf-poly1305",
			ssServer: "singbox",
			proto:    "ss",
			username: "xchacha20-ietf-poly1305",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-rc4-md5",
			ssMethod: "rc4-md5",
			proto:    "ss",
			username: "rc4-md5",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-128-ctr",
			ssMethod: "aes-128-ctr",
			proto:    "ss",
			username: "aes-128-ctr",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-192-ctr",
			ssMethod: "aes-192-ctr",
			proto:    "ss",
			username: "aes-192-ctr",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-256-ctr",
			ssMethod: "aes-256-ctr",
			proto:    "ss",
			username: "aes-256-ctr",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-128-cfb",
			ssMethod: "aes-128-cfb",
			proto:    "ss",
			username: "aes-128-cfb",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-192-cfb",
			ssMethod: "aes-192-cfb",
			proto:    "ss",
			username: "aes-192-cfb",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-aes-256-cfb",
			ssMethod: "aes-256-cfb",
			proto:    "ss",
			username: "aes-256-cfb",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-chacha20-ietf",
			ssMethod: "chacha20-ietf",
			proto:    "ss",
			username: "chacha20-ietf",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-xchacha20",
			ssMethod: "xchacha20",
			ssServer: "helper",
			proto:    "ss",
			username: "xchacha20",
			password: "password",
			port:     8388,
		},
		{
			name:     "ss-dummy",
			ssMethod: "none",
			proto:    "ss",
			username: "DUMMY",
			password: "",
			port:     8388,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clientNet := newNetwork(t, tc.name+"-client")
			targetNet := newNetwork(t, tc.name+"-target")
			targetName, targetIP := startTarget(t, targetNet)

			proxyName := newName(tc.name, "proxy")
			listen := fmt.Sprintf("0.0.0.0:%d", tc.port)
			if tc.ssMethod == "" {
				startContainer(t, proxyName, gostImage, clientNet, nil, "-L", tc.listener)
			} else {
				switch tc.ssServer {
				case "singbox":
					ssConfig := writeSingBoxConfig(t, tc.port, tc.ssMethod, tc.password)
					startContainer(t, proxyName, singBoxImage, clientNet,
						[]string{"-v", ssConfig + ":/etc/sing-box.json:ro"},
						"run", "-c", "/etc/sing-box.json")
				case "helper":
					startContainer(t, proxyName, debianImage, clientNet,
						[]string{"-v", e2e.ssServer + ":/ssserver:ro"},
						"/ssserver", "-listen", listen, "-method", tc.ssMethod, "-password", tc.password)
				default:
					args := []string{"-s", listen, "-m", tc.ssMethod, "--log-without-time"}
					if tc.password != "" {
						args = append(args, "-k", tc.password)
					}
					startContainer(t, proxyName, ssserverImage, clientNet,
						[]string{"--entrypoint", "ssserver"}, args...)
				}
			}
			connectNetwork(t, proxyName, targetNet)
			proxyClientIP := containerIP(t, proxyName, clientNet)
			proxyTargetIP := containerIP(t, proxyName, targetNet)
			waitTCP(t, proxyClientIP, tc.port, 20*time.Second, proxyName)

			backend := fmt.Sprintf(`socks:
  proto: %s
  username: %s
  password: %s
  host: %s
  port: %d
  args: ""`, tc.proto, tc.username, tc.password, proxyClientIP, tc.port)
			cfg := writeConfig(t, baseConfig("  type: socks", proxyClientIP+"/32 dev eth0", backend))
			clientName := startClient(t, clientNet, cfg)

			waitTunnel(t, clientName,
				fmt.Sprintf("http://%s:8080/", targetIP),
				proxyTargetIP, e2e.containerWait,
				clientName, proxyName, targetName)
		})
	}
}

func TestSSHBackend(t *testing.T) {
	clientNet := newNetwork(t, "ssh-client")
	targetNet := newNetwork(t, "ssh-target")
	targetName, targetIP := startTarget(t, targetNet)

	keyPath, publicKey := makeSSHKey(t)
	keyDir := writeAuthorizedKeys(t, publicKey)

	sshName := newName("ssh", "server")
	opts := []string{
		"--entrypoint", "sh",
		"-v", keyDir + ":/keys:ro",
	}
	startContainer(t, sshName, sshdImage, clientNet, opts, "-c", sshdRunScript)
	connectNetwork(t, sshName, targetNet)
	sshClientIP := containerIP(t, sshName, clientNet)
	sshTargetIP := containerIP(t, sshName, targetNet)
	waitTCP(t, sshClientIP, 2222, 30*time.Second, sshName)

	backend := fmt.Sprintf(`ssh:
  username: root
  host: %s
  port: 2222
  args:
    - -i
    - /keys/id_ed25519
    - -o
    - StrictHostKeyChecking=no
    - -o
    - UserKnownHostsFile=/dev/null
    - -o
    - IdentitiesOnly=yes
    - -o
    - BatchMode=yes
    - -o
    - LogLevel=ERROR`, sshClientIP)
	cfg := writeConfig(t, baseConfig("  type: ssh", sshClientIP+"/32 dev eth0", backend))
	clientName := startClient(t, clientNet, cfg, keyPath+":/keys/id_ed25519:ro")

	waitTunnel(t, clientName,
		fmt.Sprintf("http://%s:8080/", targetIP),
		sshTargetIP, e2e.containerWait,
		clientName, sshName, targetName)
}

func TestSSHBackendTun(t *testing.T) {
	clientNet := newNetwork(t, "ssh-tun-client")
	targetNet := newNetwork(t, "ssh-tun-target")
	targetName, targetIP := startTarget(t, targetNet)

	keyPath, publicKey := makeSSHKey(t)
	keyDir := writeAuthorizedKeys(t, publicKey)

	sshName := newName("ssh", "tun-server")
	opts := []string{
		"--entrypoint", "sh",
		"--cap-add", "NET_ADMIN",
		"--device", "/dev/net/tun",
		"--sysctl", "net.ipv4.ip_forward=1",
		"-v", keyDir + ":/keys:ro",
	}
	startContainer(t, sshName, sshdImage, clientNet, opts, "-c", sshdRunScript)
	connectNetwork(t, sshName, targetNet)
	sshClientIP := containerIP(t, sshName, clientNet)
	sshTargetIP := containerIP(t, sshName, targetNet)
	waitTCP(t, sshClientIP, 2222, 30*time.Second, sshName)

	mustDocker(t, "exec", targetName, "ip", "route", "add", "100.64.255.0/30", "via", sshTargetIP)

	backend := fmt.Sprintf(`ssh:
  username: root
  host: %s
  port: 2222
  mode: tun
  local_ip: 100.64.255.1
  remote_ip: 100.64.255.2
  remote_tun: 0
  args:
    - -i
    - /keys/id_ed25519
    - -o
    - StrictHostKeyChecking=no
    - -o
    - UserKnownHostsFile=/dev/null
    - -o
    - IdentitiesOnly=yes
    - -o
    - BatchMode=yes
    - -o
    - LogLevel=ERROR`, sshClientIP)
	cfg := writeConfig(t, baseConfig("  type: ssh", sshClientIP+"/32 dev eth0", backend))
	clientName := startClientWith(t, clientNet, cfg, nil,
		keyPath+":/keys/id_ed25519:ro", e2e.dnsProbe+":/usr/local/bin/dnsprobe:ro")

	logs := []string{clientName, sshName, targetName}
	waitTunnel(t, clientName,
		fmt.Sprintf("http://%s:8080/", targetIP),
		"100.64.255.1", e2e.containerWait, logs...)
	waitProbe(t, clientName, "203.0.113.55", 10*time.Second, logs,
		"-proto", "udp", "-addr", targetIP+":5355", "-name", "udp.example")
}

func TestChiselBackend(t *testing.T) {
	transports := []struct {
		name   string
		scheme string
		tls    bool
	}{
		{name: "http", scheme: "http"},
		{name: "ws", scheme: "ws"},
		{name: "https", scheme: "https", tls: true},
		{name: "wss", scheme: "wss", tls: true},
	}
	for _, tc := range transports {
		t.Run("transport-"+tc.name, func(t *testing.T) {
			clientNet := newNetwork(t, "chisel-"+tc.name+"-client")
			targetNet := newNetwork(t, "chisel-"+tc.name+"-target")
			targetName, targetIP := startTarget(t, targetNet)

			chiselName := newName("chisel", "server")
			opts := []string{}
			args := []string{"server", "--port", "8080", "--socks5", "--auth", "user:pass"}
			if tc.tls {
				certDir := makeTestCert(t)
				opts = append(opts, "-v", certDir+":/certs:ro")
				args = append(args, "--tls-cert", "/certs/server.crt", "--tls-key", "/certs/server.key")
			}
			startContainer(t, chiselName, chiselImage, clientNet, opts, args...)
			connectNetwork(t, chiselName, targetNet)
			chiselClientIP := containerIP(t, chiselName, clientNet)
			chiselTargetIP := containerIP(t, chiselName, targetNet)
			waitTCP(t, chiselClientIP, 8080, 20*time.Second, chiselName)

			backend := fmt.Sprintf(`chisel:
  server: %s://%s:8080
  username: user
  password: pass
  proxy: ""`, tc.scheme, chiselClientIP)
			cfg := writeConfig(t, baseConfig("  type: chisel", chiselClientIP+"/32 dev eth0", backend))
			clientName := startClientWith(t, clientNet, cfg, nil,
				e2e.dnsProbe+":/usr/local/bin/dnsprobe:ro")

			logs := []string{clientName, chiselName, targetName}
			waitTunnel(t, clientName,
				fmt.Sprintf("http://%s:8080/", targetIP),
				chiselTargetIP, e2e.containerWait, logs...)
			waitProbe(t, clientName, "203.0.113.55", 10*time.Second, logs,
				"-proto", "udp", "-addr", targetIP+":5355", "-name", "udp.example")
		})
	}

	proxies := []struct {
		name     string
		listener string
		scheme   string
		port     int
	}{
		{name: "http", listener: "http://user:pass@:3128", scheme: "http", port: 3128},
		{name: "socks5", listener: "socks5://user:pass@:1080", scheme: "socks5", port: 1080},
		{name: "socks5h", listener: "socks5://user:pass@:1080", scheme: "socks5h", port: 1080},
	}
	for _, tc := range proxies {
		t.Run("proxy-"+tc.name, func(t *testing.T) {
			clientNet := newNetwork(t, "chisel-px-"+tc.name+"-client")
			serverNet := newNetwork(t, "chisel-px-"+tc.name+"-server")
			targetNet := newNetwork(t, "chisel-px-"+tc.name+"-target")
			targetName, targetIP := startTarget(t, targetNet)

			proxyName := newName("chisel", "proxy")
			startContainer(t, proxyName, gostImage, clientNet, nil, "-L", tc.listener)
			connectNetwork(t, proxyName, serverNet)
			proxyClientIP := containerIP(t, proxyName, clientNet)
			waitTCP(t, proxyClientIP, tc.port, 20*time.Second, proxyName)

			chiselName := newName("chisel", "server")
			startContainer(t, chiselName, chiselImage, serverNet, nil,
				"server", "--port", "8080", "--socks5", "--auth", "user:pass")
			connectNetwork(t, chiselName, targetNet)
			chiselServerIP := containerIP(t, chiselName, serverNet)
			chiselTargetIP := containerIP(t, chiselName, targetNet)
			waitTCP(t, chiselServerIP, 8080, 20*time.Second, chiselName)

			backend := fmt.Sprintf(`chisel:
  server: http://%s:8080
  username: user
  password: pass
  proxy: %s://user:pass@%s:%d`,
				chiselServerIP, tc.scheme, proxyClientIP, tc.port)
			cfg := writeConfig(t, baseConfig("  type: chisel", proxyClientIP+"/32 dev eth0", backend))
			clientName := startClientWith(t, clientNet, cfg, nil,
				e2e.dnsProbe+":/usr/local/bin/dnsprobe:ro")

			logs := []string{clientName, proxyName, chiselName, targetName}
			waitTunnel(t, clientName,
				fmt.Sprintf("http://%s:8080/", targetIP),
				chiselTargetIP, e2e.containerWait, logs...)
			waitProbe(t, clientName, "203.0.113.55", 10*time.Second, logs,
				"-proto", "udp", "-addr", targetIP+":5355", "-name", "udp.example")
		})
	}
}

func TestDNSProxy(t *testing.T) {
	clientNet := newNetwork(t, "dns-client")
	targetNet := newNetwork(t, "dns-target")
	certDir := makeTestCert(t)
	targetName, targetIP := startTarget(t, targetNet, certDir)
	waitTCP(t, targetIP, 5353, 15*time.Second, targetName)
	waitTCP(t, targetIP, 5354, 15*time.Second, targetName)
	waitTCP(t, targetIP, 8853, 15*time.Second, targetName)
	waitTCP(t, targetIP, 8443, 15*time.Second, targetName)

	proxyName := newName("dns", "proxy")
	startContainer(t, proxyName, gostImage, clientNet, nil, "-L", "socks5://user:pass@:1080?udp=true")
	connectNetwork(t, proxyName, targetNet)
	proxyClientIP := containerIP(t, proxyName, clientNet)
	proxyTargetIP := containerIP(t, proxyName, targetNet)
	waitTCP(t, proxyClientIP, 1080, 20*time.Second, proxyName)

	backend := fmt.Sprintf(`socks:
  proto: socks5
  username: user
  password: pass
  host: %s
  port: 1080
  args: ""`, proxyClientIP)
	dnsYAML := fmt.Sprintf(`dns:
  enable: true
  listen: 127.0.0.1
  render: true
  resolvectl: false
  records:
    test.lan: 10.10.10.10
    target.test: %s
  resolvers:
    - ip: %s
      proto: udp
      port: 5355
      rule: ^udp\.example$
    - ip: %s
      proto: tcp
      port: 5353
      rule: ^one\.example$
    - ip: %s
      proto: tcp
      port: 5354
      rule: ^two\.example$
    - ip: %s
      proto: dot
      port: 8853
      sni: dns.test
      rule: ^dot\.example$
    - ip: %s
      proto: tcp-tls
      port: 8853
      sni: dns.test
      rule: ^tcp-tls\.example$
    - ip: %s
      proto: doh
      port: 8443
      path: /dns-query
      sni: dns.test
      rule: ^doh\.example$
  tls:
    cert: /certs/server.crt
    key: /certs/server.key
  dot:
    enable: true
    listen: 127.0.0.1
    port: 8853
  doh:
    enable: true
    listen: 127.0.0.1
    port: 8443
    path: /dns-query
`, targetIP, targetIP, targetIP, targetIP, targetIP, targetIP, targetIP)
	cfg := writeConfig(t, configWithDNS("  type: socks", proxyClientIP+"/32 dev eth0", backend, dnsYAML))
	clientName := startClientWith(t, clientNet, cfg,
		[]string{"-e", "SSL_CERT_FILE=/certs/ca.pem"},
		e2e.dnsProbe+":/usr/local/bin/dnsprobe:ro", certDir+":/certs:ro")

	logs := []string{clientName, proxyName, targetName}
	waitTunnel(t, clientName,
		"http://target.test:8080/",
		proxyTargetIP, e2e.containerWait, logs...)
	waitLookup(t, clientName, "test.lan", "127.0.0.1", "10.10.10.10", 10*time.Second, logs...)

	probeArgs := func(args ...string) []string { return append(args, "-ca", "/certs/ca.pem", "-sni", "dns.test") }
	waitProbe(t, clientName, "203.0.113.55", 10*time.Second, logs,
		"-proto", "udp", "-addr", "127.0.0.1:53", "-name", "udp.example")
	waitProbe(t, clientName, "203.0.113.53", 10*time.Second, logs,
		"-proto", "tcp", "-addr", "127.0.0.1:53", "-name", "one.example")
	waitProbe(t, clientName, "10.10.10.10", 10*time.Second, logs,
		"-proto", "tcp", "-addr", "127.0.0.1:53", "-name", "test.lan")
	waitProbe(t, clientName, "198.51.100.54", 10*time.Second, logs,
		probeArgs("-proto", "dot", "-addr", "127.0.0.1:8853", "-name", "two.example")...)
	waitProbe(t, clientName, "203.0.113.44", 10*time.Second, logs,
		probeArgs("-proto", "doh", "-addr", "127.0.0.1:8443", "-path", "/dns-query", "-name", "doh.example")...)
	waitProbe(t, clientName, "10.10.10.10", 10*time.Second, logs,
		probeArgs("-proto", "doh", "-method", "GET", "-addr", "127.0.0.1:8443", "-path", "/dns-query", "-name", "test.lan")...)
	waitProbe(t, clientName, "203.0.113.85", 10*time.Second, logs,
		"-proto", "udp", "-addr", "127.0.0.1:53", "-name", "dot.example")
	waitProbe(t, clientName, "203.0.113.85", 10*time.Second, logs,
		"-proto", "udp", "-addr", "127.0.0.1:53", "-name", "tcp-tls.example")
	waitProbe(t, clientName, "203.0.113.44", 10*time.Second, logs,
		"-proto", "udp", "-addr", "127.0.0.1:53", "-name", "doh.example")
}

func TestDNSTTBackend(t *testing.T) {
	transports := []struct {
		name   string
		tls    bool
		scheme string
	}{
		{name: "udp"},
		{name: "udp-bare"},
		{name: "dot", tls: true, scheme: "dot"},
		{name: "doh", tls: true, scheme: "doh"},
	}
	for _, tc := range transports {
		t.Run(tc.name, func(t *testing.T) {
			clientNet := newNetwork(t, "dnstt-"+tc.name+"-client")
			targetNet := newNetwork(t, "dnstt-"+tc.name+"-target")
			targetName, targetIP := startTarget(t, targetNet)

			upstreamName := newName("dnstt", "upstream")
			startContainer(t, upstreamName, gostImage, targetNet, nil, "-L", "socks5://user:pass@:1080")
			upstreamIP := containerIP(t, upstreamName, targetNet)
			waitTCP(t, upstreamIP, 1080, 20*time.Second, upstreamName)

			keyDir, pubkey := makeDNSTTKey(t)
			dnsttName := newName("dnstt", "server")
			opts := []string{
				"-v", e2e.dnsttServer + ":/dnstt-server:ro",
				"-v", keyDir + ":/keys:ro",
			}
			startContainer(t, dnsttName, debianImage, clientNet, opts,
				"/dnstt-server", "-udp", ":53",
				"-privkey-file", "/keys/server.key",
				"t.example.com", upstreamIP+":1080")
			connectNetwork(t, dnsttName, targetNet)
			dnsttClientIP := containerIP(t, dnsttName, clientNet)
			waitLog(t, dnsttName, "effective MTU", 15*time.Second)

			resolverURL := fmt.Sprintf("udp://%s:53", dnsttClientIP)
			routeIP := dnsttClientIP
			clientOpts := []string{}
			clientMounts := []string{}
			logs := []string{}
			if tc.tls {
				certDir := makeTestCert(t)
				fwdName := newName("dnstt", "resolver")
				fwdOpts := []string{
					"-v", e2e.dnsForward + ":/dnsforward:ro",
					"-v", certDir + ":/certs:ro",
				}
				startContainer(t, fwdName, debianImage, clientNet, fwdOpts,
					"/dnsforward",
					"-upstream", dnsttClientIP+":53",
					"-cert", "/certs/server.crt",
					"-key", "/certs/server.key")
				fwdIP := containerIP(t, fwdName, clientNet)
				waitTCP(t, fwdIP, 8853, 15*time.Second, fwdName)
				waitTCP(t, fwdIP, 8443, 15*time.Second, fwdName)
				if tc.scheme == "dot" {
					resolverURL = "dot://dns.test:8853"
				} else {
					resolverURL = "https://dns.test:8443/dns-query"
				}
				routeIP = fwdIP
				clientOpts = []string{
					"-e", "SSL_CERT_FILE=/certs/ca.pem",
					"--add-host", "dns.test:" + fwdIP,
				}
				clientMounts = append(clientMounts, certDir+":/certs:ro")
				logs = append(logs, fwdName)
			} else if tc.name == "udp-bare" {
				resolverURL = dnsttClientIP
			}

			backend := fmt.Sprintf(`dnstt:
  resolver: %s
  pubkey: "%s"
  domain: t.example.com
  username: user
  password: pass`, resolverURL, pubkey)
			cfg := writeConfig(t, baseConfig("  type: dnstt", routeIP+"/32 dev eth0", backend))
			clientName := startClientWith(t, clientNet, cfg, clientOpts, clientMounts...)

			allLogs := []string{clientName, dnsttName, upstreamName, targetName}
			allLogs = append(allLogs, logs...)
			waitTunnel(t, clientName,
				fmt.Sprintf("http://%s:8080/", targetIP),
				upstreamIP, e2e.containerWait,
				allLogs...)
		})
	}
}
