// Command t2s routes system traffic through a proxy tunnel.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/pprof"
	"strings"
	"syscall"
	"time"

	"charm.land/fang/v2"
	"github.com/spf13/cobra"

	"t2s/internal/config"
	"t2s/internal/dns"
	"t2s/internal/t2s"
	"t2s/pkg/fs"
	"t2s/pkg/shell"
)

var (
	version = "dev"
	commit  = "none"
)

const (
	dst         = "/usr/local/bin/t2s"
	unitPath    = "/etc/systemd/system/t2s.service"
	serviceName = "t2s"
	unit        = `[Unit]
Description=t2s tunnel service
Wants=network-online.target systemd-resolved.service
After=systemd-resolved.service network-online.target

[Service]
Type=simple
ExecStartPre=/usr/local/bin/t2s fix
ExecStart=/usr/local/bin/t2s serve
Restart=no
RestartForceExitStatus=4
RestartSec=3

[Install]
WantedBy=multi-user.target
`
)

// Exit codes. fatalCode is referenced by systemd RestartForceExitStatus.
const (
	_ int = iota
	configCode
	initCode
	installCode
	fatalCode
)

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func newExitError(code int, err error) error {
	if err == nil {
		return nil
	}
	return &exitError{code: code, err: err}
}

func withExitCode(code int, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*exitError](err); ok {
		return err
	}
	return newExitError(code, err)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	v := strings.TrimSpace(version)
	if v == "" {
		v = "dev"
	}
	c := strings.TrimSpace(commit)
	if c == "" {
		c = "none"
	}

	if err := fang.Execute(ctx, rootCmd(),
		fang.WithVersion(v),
		fang.WithCommit(c),
	); err != nil {
		if exitErr, ok := errors.AsType[*exitError](err); ok {
			os.Exit(exitErr.code)
		}
		os.Exit(1)
	}
}

type options struct {
	configPath  string
	logFile     string
	level       string
	cpuProfile  string
	parsedLevel slog.Level
}

func startCPUProfile(path string) (func() error, error) {
	if path == "" {
		return func() error { return nil }, nil
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("create cpu profile %q: %w", path, err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("start cpu profile: %w", err)
	}
	return func() error {
		pprof.StopCPUProfile()
		if err := file.Close(); err != nil {
			return fmt.Errorf("close cpu profile: %w", err)
		}
		return nil
	}, nil
}

func (o *options) newLogger(stderr io.Writer) (*slog.Logger, func() error, error) {
	text := slog.NewTextHandler(stderr, &slog.HandlerOptions{
		AddSource: true,
		Level:     o.parsedLevel,
	})
	logger := slog.New(text)
	if o.logFile == "" {
		return logger, func() error { return nil }, nil
	}

	file, err := os.OpenFile(o.logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("open log file %q: %w", o.logFile, err)
	}
	logger = slog.New(slog.NewMultiHandler(
		text,
		slog.NewJSONHandler(file, &slog.HandlerOptions{
			AddSource: true,
			Level:     o.parsedLevel,
		}),
	))
	return logger, file.Close, nil
}

func rootCmd() *cobra.Command {
	opts := &options{}

	runE := func(cmd *cobra.Command, _ []string) error {
		return withExitCode(fatalCode, serveTunnel(cmd.Context(), opts, 0, false, cmd.ErrOrStderr()))
	}

	root := &cobra.Command{
		Use:   "t2s",
		Short: "Route system traffic through proxy tunnel",
		Long: `t2s creates a local tun interface, starts a tun2socks relay, and routes
default traffic through a selected proxy backend.

Supported backends:
  - socks (socks5 / shadowsocks / gost relay / http)
  - ssh
  - chisel
  - dnstt
  - tor (via local socks endpoint)

DNS features:
  - local DNS listener
  - resolver rules (domain-based routing)
  - custom static records
  - systemd-resolved integration / recovery

Command model:
  - serve  start tunnel and routing (default when no subcommand)
  - save   write default config file and exit
  - service system integration (install/uninstall systemd unit)
  - fix    restore resolver state (/etc/resolv.conf + resolvectl)

Privileges:
  - serve/fix/service require root (superuser)

Global flags:
  --config <path>   path to config yaml
  --log-file <path> write JSON logs to file (optional)
  --level <level>   log level (debug, info, warn, error)

Serve flags:
  --timeout <sec>   stop after timeout seconds (0 = no timeout)

Default config path:
  ~/.config/t2s/config.yaml

Modes and specifics:
  - socks (socks5): routes traffic through a standard socks5 endpoint.
  - socks (ss): shadowsocks mode (set socks.proto=ss).
  - socks (relay): gost relay mode (set socks.proto=relay).
  - ssh: creates local socks tunnel over SSH and routes via tun interface.
  - ssh + cloudflared: use ssh args + custom_routes + startup sleep.
  - chisel: uses chisel socks backend (TLS/web-friendly transport).
  - chisel via proxy: set chisel.proxy and exclude proxy host from tun route.
  - dnstt: DNS-tunnel backend, requires resolver/pubkey/domain.
  - tor: use local tor socks port; exclude tor bridge/public IPs to avoid loops.

Operational notes:
  - serve/fix/service require superuser privileges.
  - when running over SSH, add current SSH peer IP to interface.exclude.
  - use resolver rules + custom records for DNS leak control.
  - shutdown waits up to 5 seconds for tun2socks before continuing cleanup.
`,
		Example: `  # Generate default config
  t2s save --config /etc/t2s/config.yaml

  # Start tunnel (same as: t2s serve)
  t2s --config /etc/t2s/config.yaml

  # Start and auto-exit after 10 minutes
  t2s serve --config /etc/t2s/config.yaml --timeout 600

  # Install systemd unit + binary copy
  t2s service install

  # Uninstall systemd unit
  t2s service uninstall

  # Fix DNS/resolver state
  t2s fix --config /etc/t2s/config.yaml

  # See detailed config variants in README.md`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runE,
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			if err := opts.parsedLevel.UnmarshalText([]byte(opts.level)); err != nil {
				return newExitError(initCode, fmt.Errorf("invalid log level %q: %w", opts.level, err))
			}
			return nil
		},
	}

	root.PersistentFlags().StringVar(&opts.configPath, "config", "", "path to config")
	root.PersistentFlags().StringVar(&opts.logFile, "log-file", "", "path to JSON log file (optional)")
	root.PersistentFlags().StringVar(&opts.level, "level", "info", "log level (debug, info, warn, error)")
	root.PersistentFlags().StringVar(&opts.cpuProfile, "cpuprofile", "", "write CPU profile to file (for PGO generation)")

	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Start tunnel routing",
		Long: `Serve initializes DNS manager, starts the selected proxy backend,
configures routes, then switches default route to the tun device.

Shutdown waits up to 5 seconds for tun2socks before continuing cleanup.

This is the default action when t2s is called without a subcommand.`,
		Example: `  t2s serve --config /etc/t2s/config.yaml
  t2s --config /etc/t2s/config.yaml
  t2s serve --config /etc/t2s/config.yaml --timeout 300`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			timeoutSec, err := cmd.Flags().GetInt("timeout")
			if err != nil {
				return newExitError(initCode, err)
			}
			return withExitCode(fatalCode, serveTunnel(cmd.Context(), opts, time.Duration(timeoutSec)*time.Second, false, cmd.ErrOrStderr()))
		},
	}
	var serveTimeout int
	serveCmd.Flags().IntVar(&serveTimeout, "timeout", 0, "timeout before exit")
	root.AddCommand(serveCmd)

	root.AddCommand(&cobra.Command{
		Use:   "fix",
		Short: "Fix DNS resolver state",
		Long: `Fix restores resolver state used by systemd-resolved and is helpful
when /etc/resolv.conf symlink or interface DNS state is broken.`,
		Example: `  t2s fix
  t2s fix --config /etc/t2s/config.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withExitCode(fatalCode, serveTunnel(cmd.Context(), opts, 0, true, cmd.ErrOrStderr()))
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "save",
		Short: "Write default config and exit",
		Long: `Save writes a full default config template.
If --config is omitted, default path is ~/.config/t2s/config.yaml.`,
		Example: `  t2s save
  t2s save --config /etc/t2s/config.yaml`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := config.Default(opts.configPath); err != nil {
				return newExitError(configCode, err)
			}
			return nil
		},
	})

	service := &cobra.Command{
		Use:   "service",
		Short: "Install or uninstall system integration",
		Long: `Service manages local installation artifacts for t2s.

Subcommands:
  - install   copy running binary to /usr/local/bin and create systemd unit
  - uninstall stop/disable service and remove systemd unit file

Requires superuser privileges.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	service.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Install binary and create systemd unit",
		Example: `  t2s service install
  sudo t2s service install`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runService(opts, cmd.ErrOrStderr(), true); err != nil {
				return newExitError(installCode, err)
			}
			return nil
		},
	})

	service.AddCommand(&cobra.Command{
		Use:   "uninstall",
		Short: "Disable service and remove systemd unit",
		Example: `  t2s service uninstall
  sudo t2s service uninstall`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runService(opts, cmd.ErrOrStderr(), false); err != nil {
				return newExitError(installCode, err)
			}
			return nil
		},
	})

	root.AddCommand(service)
	return root
}

func serveTunnel(ctx context.Context, opts *options, timeout time.Duration, fix bool, stderr io.Writer) (err error) {
	if err := ctx.Err(); err != nil {
		return newExitError(fatalCode, err)
	}
	action := "serve"
	if fix {
		action = "fix"
	}

	stopProfile, err := startCPUProfile(opts.cpuProfile)
	if err != nil {
		return newExitError(initCode, err)
	}
	defer func() {
		if profileErr := stopProfile(); profileErr != nil {
			err = errors.Join(err, profileErr)
		}
	}()

	logger, closeLog, err := opts.newLogger(stderr)
	if err != nil {
		return newExitError(initCode, err)
	}
	defer func() {
		if closeErr := closeLog(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close log file: %w", closeErr))
		}
	}()

	cfg, err := config.New(opts.configPath)
	if err != nil {
		return newExitError(configCode, fmt.Errorf("load config: %w", err))
	}

	if os.Geteuid() != 0 {
		return newExitError(initCode, fmt.Errorf("%s requires superuser privileges", action))
	}

	dnsSvc, err := dns.New(cfg.DNS, logger)
	if err != nil {
		return newExitError(initCode, fmt.Errorf("create dns: %w", err))
	}

	if fix {
		if err := dnsSvc.Fix(); err != nil {
			return newExitError(fatalCode, fmt.Errorf("fix dns: %w", err))
		}
		logger.Info("dns fix complete")
		return nil
	}

	logger.Info("local relay port", "port", cfg.RelayPort)

	tunnel, err := t2s.New(cfg, dnsSvc, logger)
	if err != nil {
		return newExitError(initCode, fmt.Errorf("init tunnel: %w", err))
	}
	if err := tunnel.Run(ctx, timeout); err != nil {
		return newExitError(fatalCode, fmt.Errorf("serve tunnel: %w", err))
	}
	return nil
}

func runService(opts *options, stderr io.Writer, installMode bool) (err error) {
	logger, closeLog, err := opts.newLogger(stderr)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := closeLog(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close log file: %w", closeErr))
		}
	}()

	if installMode {
		return install(logger)
	}
	return uninstall(logger)
}

func install(logger *slog.Logger) error {
	if os.Geteuid() != 0 {
		return errors.New("install must be run as superuser")
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	if err := fs.CopyFile(exe, dst); err != nil {
		return fmt.Errorf("copy binary to %q: %w", dst, err)
	}
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("write systemd unit %q: %w", unitPath, err)
	}
	if _, err := shell.New("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("reload systemd units: %w", err)
	}

	logger.Info("complete", "binary", dst, "unit", unitPath)
	logger.Info("run", "cmd", "systemctl enable --now "+serviceName)
	return nil
}

func uninstall(logger *slog.Logger) error {
	if os.Geteuid() != 0 {
		return errors.New("uninstall must be run as superuser")
	}

	if _, _, err := shell.New("systemctl", "disable", "--now", serviceName).RunCode(); err != nil {
		logger.Warn("failed to disable/stop service", "service", serviceName, "error", err)
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove systemd unit %q: %w", unitPath, err)
	}
	if _, err := shell.New("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("reload systemd units: %w", err)
	}

	logger.Info("complete", "unit", unitPath)
	return nil
}
