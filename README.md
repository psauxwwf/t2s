# t2s

Route host traffic through tun2socks with pluggable backends.

Supported backends:

- `socks` (`socks5`, `ss`, `relay`)
- `ssh`
- `chisel`
- `dnstt`

Also supports Tor via local SOCKS endpoint (`proxy.type: socks`).

## Build and check

Requires Go 1.27 or newer.

```bash
task build                  # static Linux amd64 binary in bin/t2s
task check                  # go vet, go fmt, go fix
task test                   # check + go test ./... + go test -race ./...
task release VERSION=v1.2.3 # build and publish a GitHub release
```

`bin/t2s --version` reports the version and commit injected by `task build`.
DNSTT server image tasks are also available: `task dnstt:build`, `task dnstt:up`,
and `task dnstt:push` (require Docker and the local `docker/dnstt/` compose files).

## Commands

Run app (default action):

```bash
sudo t2s run
# same as
sudo t2s
```

Generate default config:

```bash
t2s save
```

Repair resolver state:

```bash
sudo t2s repair
```

Default config path: `~/.config/t2s/config.yaml`.

You can override config path with `--config <path>` for any command.

Install/uninstall systemd integration:

```bash
sudo t2s service install
sudo t2s service uninstall
```

`service uninstall` stops/disables service and removes unit file. Binary `/usr/local/bin/t2s` is kept.

## Flags

Global flags:

- `--config <path>` path to config yaml
- `--level <debug|info|warn|error>` log level
- `--log-file <path>` if set, JSON logs go to this file; otherwise logs are text to stderr only
- `--version` print version and commit
- `--help` show command help

Run-only flag:

- `t2s run --timeout <sec>` stop after timeout (`0` means no timeout)

`t2s run` and `t2s repair` require root privileges. The default action with no
subcommand is `run`.

## Config examples

### SOCKS5

```yaml
proxy:
  type: socks

interface:
  device: tun0
  exclude:
    - 10.0.0.0/8
    - 172.16.0.0/12
    - 192.168.0.0/16
  custom_routes: []
  metric: 512
  sleep: 0

socks:
  proto: socks5
  username: username
  password: password
  host: 1.3.3.7
  port: 1080
  args: ""

dns:
  enable: true
  listen: 127.1.1.53
  search:
    - domain.com
    - example.com
  render: true
  resolvectl: true
  resolvers:
    - ip: 1.1.1.1
      proto: tcp
      port: 53
      rule: ".*"
  records: {}
```

### Shadowsocks (`proto: ss`)

```yaml
proxy:
  type: socks
socks:
  proto: ss
  username: AEAD_CHACHA20_POLY1305
  password: password
  host: 1.3.3.7
  port: 1080
  args: ""
```

### GOST relay (`proto: relay`)

```yaml
proxy:
  type: socks
socks:
  proto: relay
  username: username
  password: password
  host: 1.3.3.7
  port: 1080
  args: "nodelay=true"
```

### SSH

```yaml
proxy:
  type: ssh
ssh:
  username: user
  host: ssh.host.com
  port: 22
  args:
    - -o
    - ProxyCommand=cloudflared access ssh --hostname %h
```

### Chisel

```yaml
proxy:
  type: chisel
chisel:
  server: https://chisel.domain.xyz
  username: username
  password: password
  proxy: ""
```

Chisel via proxy:

```yaml
proxy:
  type: chisel
interface:
  device: tun0
  exclude:
    - 1.3.3.7
chisel:
  server: https://chisel.domain.xyz
  username: username
  password: password
  proxy: socks5h://proxy_username:proxy_password@1.3.3.7:1080
```

### DNSTT

```yaml
proxy:
  type: dnstt
dnstt:
  resolver: udp://8.8.8.8:53
  # resolver: dot://8.8.8.8:853
  # resolver: https://dns.google/dns-query
  # resolver: udp://77.88.8.8:53
  # resolver: dot://77.88.8.8:853
  # resolver: https://common.dot.dns.yandex.net/dns-query
  pubkey: "7c25844f2536a3d82b9a7a4c052f119f34ec97919bf9574679897d08f241ca48"
  domain: t.domain.xyz
  username: username
  password: password
```

### Tor (via local SOCKS)

```yaml
proxy:
  type: socks
socks:
  proto: socks5
  host: 127.0.0.1
  port: 9050
  username: ""
  password: ""
  args: ""
```

## DNS snippets

Custom records:

```yaml
dns:
  listen: 127.1.1.53
  search:
    - domain.com
    - example.com
  render: true
  resolvectl: true
  resolvers:
    - ip: 1.1.1.1
      port: 53
      proto: tcp
      rule: ".*"
  records:
    test01.lan: 10.10.10.1
    test02.lan: 10.10.10.2
```

Rule-based resolver (leak control):

```yaml
dns:
  resolvers:
    - ip: 1.1.1.1
      port: 53
      proto: tcp
      rule: ".*"
    - ip: 10.10.10.10
      port: 53
      proto: udp
      rule: ".*github\\.com"
```

### Upstream DoT and DoH resolvers

Each `dns.resolvers` entry can query an upstream resolver over DoT or DoH:
`proto: dot` (alias `tcp-tls`) and `proto: doh`. The built-in DNS server still
serves local UDP/TCP (and optionally DoT/DoH, see below) and forwards matching
queries to these upstreams.

- `proto: udp|tcp` — plain DNS, default port `53`
- `proto: dot` (or `tcp-tls`) — DNS over TLS, default port `853`
- `proto: doh` — DNS over HTTPS (RFC 8484 `POST`), default port `443`, default
  `path: /dns-query`
- `sni` — optional TLS server name (also used as HTTP `Host` for DoH); useful
  with an IP `ip` when the certificate/hostname differs from the IP

```yaml
dns:
  enable: true
  listen: 127.1.1.53
  resolvers:
    - ip: 1.1.1.1
      proto: dot
      port: 853
      sni: cloudflare-dns.com
      rule: ".*"
    - ip: 8.8.8.8
      proto: doh
      port: 443
      path: /dns-query
      sni: dns.google
      rule: ".*"
    - ip: 10.10.10.10
      proto: udp
      port: 53
      rule: ".*\\.lan$"
```

The first matching rule is used; if an upstream request fails, the next
matching resolver is tried.

### Local DoT and DoH listeners

The built-in DNS server can additionally listen on DoT and DoH using the same
static records and upstream resolver rules. Both protocols share `dns.tls.cert`
and `dns.tls.key`; they require `dns.enable: true`.

Defaults when enabled: `listen` inherits `dns.listen`, DoT port is `853`, DoH
port is `443`, and DoH path is `/dns-query`. DoH accepts both RFC 8484 `GET`
(`?dns=<base64url>`) and `POST` (`Content-Type: application/dns-message`).

Generate a self-signed certificate with an IP SAN for local clients:

```bash
sudo mkdir -p /etc/t2s/tls
sudo openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
  -keyout /etc/t2s/tls/dns.key -out /etc/t2s/tls/dns.crt \
  -subj "/CN=t2s dns" -addext "subjectAltName=IP:127.1.1.53"
```

Enable DoT and DoH in `config.yaml`:

```yaml
dns:
  enable: true
  listen: 127.1.1.53
  resolvers:
    - ip: 1.1.1.1
      port: 53
      proto: tcp
      rule: ".*"
  records:
    test.lan: 10.10.10.10
  tls:
    cert: /etc/t2s/tls/dns.crt
    key: /etc/t2s/tls/dns.key
  dot:
    enable: true
    listen: 127.1.1.53 # optional, defaults to dns.listen
    port: 853          # optional, default 853
  doh:
    enable: true
    listen: 127.1.1.53 # optional, defaults to dns.listen
    port: 443          # optional, default 443
    path: /dns-query   # optional, default /dns-query
```

Query over DoT (`kdig` from Knot DNS, or `dig +tls`):

```bash
kdig @127.1.1.53 +tls +tls-ca=/etc/t2s/tls/dns.crt test.lan A
```

Query over DoH:

```bash
# GET: base64url-encoded DNS query for test.lan A
curl --cacert /etc/t2s/tls/dns.crt \
  'https://127.1.1.53/dns-query?dns=AAABAAABAAAAAAAABHRlc3QDbGFuAAABAAE' \
  -H 'Accept: application/dns-message' | xxd

# POST: raw DNS wire-format query
python3 -c 'import base64; print(base64.urlsafe_b64decode("AAABAAABAAAAAAAABHRlc3QDbGFuAAABAAE"), end="")' > /tmp/query.bin
curl --cacert /etc/t2s/tls/dns.crt \
  -H 'Content-Type: application/dns-message' \
  --data-binary @/tmp/query.bin \
  https://127.1.1.53/dns-query | xxd
```

### If you run via ssh - must add exclude to your ssh connect address

```bash
ss -tunp | grep ssh
tcp    ESTAB   0        36         1.3.3.9:56777     1.3.3.8:47284   users:(("sshd",pid=1627,fd=4))
tcp    ESTAB   0        0          1.3.3.9:56777     1.3.3.8:47152   users:(("sshd",pid=1278,fd=4))
```

```yaml
interface:
  device: "tun0"
  exclude:
    - "1.3.3.8"
    - "10.0.0.0/8"
    - "172.16.0.0/12"
    - "192.168.0.0/16"
```

## References

- [proxy models for tun2socks](https://github.com/xjasonlyu/tun2socks/wiki/Proxy-Models)
- [dnstt](https://dnstt.network/)
- [gost](https://github.com/go-gost/gost)
- [chisel](https://github.com/jpillora/chisel)
