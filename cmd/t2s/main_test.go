package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fang/v2"
)

func executeCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := rootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := fang.Execute(
		context.Background(),
		cmd,
		fang.WithVersion("v1.2.3"),
		fang.WithCommit("abc1234"),
		fang.WithoutManpage(),
		fang.WithoutCompletions(),
	)
	return stdout.String(), stderr.String(), err
}

func TestHelpListsCommandsAndFlags(t *testing.T) {
	stdout, _, err := executeCLI(t, "--help")
	if err != nil {
		t.Fatalf("Execute(--help) error = %v", err)
	}
	for _, want := range []string{
		"serve", "save", "service", "fix",
		"--config", "--level", "--log-file", "--cpuprofile", "--version",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("help output is missing %q:\n%s", want, stdout)
		}
	}
}

func TestServeHelpListsTimeout(t *testing.T) {
	stdout, _, err := executeCLI(t, "serve", "--help")
	if err != nil {
		t.Fatalf("Execute(serve --help) error = %v", err)
	}
	if !strings.Contains(stdout, "--timeout") {
		t.Fatalf("serve help is missing --timeout:\n%s", stdout)
	}
}

func TestVersionFlag(t *testing.T) {
	stdout, _, err := executeCLI(t, "--version")
	if err != nil {
		t.Fatalf("Execute(--version) error = %v", err)
	}
	if !strings.Contains(stdout, "v1.2.3") {
		t.Fatalf("version output = %q, want v1.2.3", stdout)
	}
}

func TestUnknownFlagAndExtraArgs(t *testing.T) {
	if _, _, err := executeCLI(t, "--unknown"); err == nil {
		t.Fatal("unknown global flag: error = nil, want error")
	}
	if _, _, err := executeCLI(t, "serve", "extra"); err == nil {
		t.Fatal("extra argument: error = nil, want error")
	}
	if _, _, err := executeCLI(t, "save", "extra"); err == nil {
		t.Fatal("save extra argument: error = nil, want error")
	}
}

func TestInvalidLogLevelExitCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	_, stderr, err := executeCLI(t, "--level", "bogus", "save", "--config", path)
	if err == nil {
		t.Fatal("invalid log level error = nil, want error")
	}
	var exitErr *exitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %T %v, want *exitError", err, err)
	}
	if exitErr.code != initCode {
		t.Fatalf("exit code = %d, want %d", exitErr.code, initCode)
	}
	if !strings.Contains(strings.ToLower(stderr), "invalid log level") {
		t.Fatalf("stderr = %q, want invalid log level message", stderr)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("config file must not be created on pre-run error, stat err = %v", statErr)
	}
}

func TestSaveCreatesConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	if _, stderr, err := executeCLI(t, "save", "--config", path); err != nil {
		t.Fatalf("Execute(save) error = %v, stderr = %q", err, stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if !strings.Contains(string(data), "proxy:") {
		t.Fatalf("saved config = %q, want yaml with proxy section", data)
	}
}

func TestMissingConfigExitCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	_, _, err := executeCLI(t, "serve", "--config", path)
	if err == nil {
		t.Fatal("serve with missing config error = nil, want error")
	}
	var exitErr *exitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %T %v, want *exitError", err, err)
	}
	if exitErr.code != configCode {
		t.Fatalf("exit code = %d, want %d", exitErr.code, configCode)
	}
}

func TestWithExitCodePreservesExistingCode(t *testing.T) {
	err := newExitError(configCode, errors.New("bad config"))
	if got := withExitCode(fatalCode, err); got != err {
		t.Fatalf("withExitCode() = %v, want original error", got)
	}
	got := withExitCode(installCode, errors.New("boom"))
	var exitErr *exitError
	if !errors.As(got, &exitErr) || exitErr.code != installCode {
		t.Fatalf("withExitCode() = %v, want exit code %d", got, installCode)
	}
}

func TestStartCPUProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cpu.pb.gz")
	stop, err := startCPUProfile(path)
	if err != nil {
		t.Fatalf("startCPUProfile() error = %v", err)
	}
	if err := stop(); err != nil {
		t.Fatalf("stop CPU profile: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat CPU profile: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("CPU profile is empty")
	}
}

func TestServeTunnelCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := serveTunnel(ctx, &options{level: "info"}, 0, true, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("serveTunnel(canceled ctx) error = %v, want context.Canceled", err)
	}
}

func TestExitError(t *testing.T) {
	base := errors.New("base")
	err := newExitError(fatalCode, base)
	var exitErr *exitError
	if !errors.As(err, &exitErr) || exitErr.code != fatalCode {
		t.Fatalf("code = %v, want %d", err, fatalCode)
	}
	if !errors.Is(err, base) {
		t.Fatal("exitError must unwrap to base error")
	}
	if newExitError(fatalCode, nil) != nil {
		t.Fatal("newExitError(nil) must return nil")
	}
}
