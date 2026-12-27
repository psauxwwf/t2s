# AGENTS.md

## Project

`t2s` routes Linux host traffic through a tun device managed by tun2socks.
Backends: SOCKS/Shadowsocks/GOST relay/HTTP proxy, SSH (SOCKS and `ssh -w` tun
modes), chisel, and DNSTT. It also runs an
optional local DNS proxy with rule-based upstream resolvers, static records, and
systemd-resolved integration.

## Layout

- `cmd/t2s/` — Cobra + `charm.land/fang/v2` CLI entry point, systemd service
  install/uninstall wiring, logger setup, exit-code mapping.
- `internal/config/` — YAML configuration loading, defaults, validation, lookup.
- `internal/dns/` — DNS proxy server and `/etc/resolv.conf`/`resolvectl` manager.
- `internal/t2s/` — tunnel lifecycle, default gateway/metric handling, routing,
  route cleanup.
- `internal/tun/` — tun2socks backends (socks, ssh, chisel, dnstt) and DNSTT
  transports (UDP, DoT, DoH).
- `pkg/net/` — network helpers (`GetDomain`, `ResolveHost`, `ResolveIP`, `RandomPort`).
- `pkg/fs/` — file helpers (`CopyFile`).
- `pkg/shell/` — external command runner with combined output in errors.
- `e2e/` — Docker end-to-end tests for all backends/protocols (build tag `e2e`;
  client Dockerfile and helper servers/probes under `e2e/testdata/`).

Dependencies flow `cmd` → `internal` → `pkg`. `pkg/*` must stay independent of
`internal/*` and `cmd/*`.

## Tasks

`Taskfile.yml` is the single entry point:

- `task check` — `go vet`, `go fmt`, `go fix`.
- `task test` — depends on `check`, runs `go test ./...` and `go test -race ./...`.
- `task build` — static Linux amd64 build into `bin/t2s` with `VERSION_LDFLAGS`,
  stripped with `strip` and `objcopy --strip-unneeded`.
- `task e2e` — depends on `build`, runs Docker end-to-end tests (`go test -tags e2e ./e2e`)
  for `socks` (`socks5`, all `ss` ciphers, `relay`, `http`), `ssh` (`socks` and
  `ssh -w` tun modes), `chisel` (`http`/`ws`/`https`/`wss`, direct and via proxy,
  TCP and UDP), `dnstt` (`udp`/`dot`/`doh`),
  and the DNS proxy (UDP/TCP/DoT/DoH inbound; UDP/TCP/DoT/TCP-TLS/DoH upstreams).
- `task bench` — depends on `build`, runs Docker load benchmarks (`socks`, `ssh`).
- `task pgo` — depends on `build`, regenerates `cmd/t2s/default.pgo` from socks
  and ssh load profiles collected via `--cpuprofile`.
- `task release VERSION=v1.2.3` — build and publish a GitHub release.
- `task dnstt:build`, `task dnstt:up`, `task dnstt:push` — DNSTT server Docker
  image tasks (require Docker and the local `docker/dnstt/` compose files).

Always run `task check`, `task test`, and `task build` after behavior changes.

## Conventions

- Use Go 1.27, `gofmt`, `go vet`, `go fix`, and tests next to code.
- Every package starts with a package comment; exported symbols are documented.
- Inject `*slog.Logger`; do not use the global logger in library code.
- Wrap errors once with `fmt.Errorf("operation: %w", err)`; inspect with
  `errors.Is`/`errors.As`. Return or log, not both.
- Pass `context.Context` as the first argument of I/O functions; cancel and close
  all goroutines/resources on shutdown.
- tun2socks engine shutdown is bounded to 5 seconds; on timeout, continue route
  cleanup and let process exit terminate any stuck engine goroutine.
- CLI contract: `cmd/t2s/main.go` builds the Cobra tree in `rootCmd()`, handles
  signals once in `main` using `signal.NotifyContext`, and lets Fang print errors
  and handle `--version`/`--help`. Do not add custom `man`/`completion` commands.
- Exit codes: `1` config, `2` init, `3` install/uninstall, `4` fatal runtime
  (`RestartForceExitStatus=4` in the systemd unit).
- Config validation happens in `internal/config` before the tunnel starts.
- `task build` uses `-pgo=auto` with the committed `cmd/t2s/default.pgo`
  profile; do not disable inlining with `-gcflags=-l`. Regenerate the profile
  with `task pgo` after hot-path changes.
- Keep `README.md`, `--help`, `Taskfile.yml`, and this file in sync with behavior
  changes.
