package shell

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRun(t *testing.T) {
	out, err := New("sh", "-c", "printf 'hello'").Run()
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if out != "hello" {
		t.Fatalf("Run() output = %q, want hello", out)
	}
}

func TestRunErrorIncludesOutput(t *testing.T) {
	out, err := New("sh", "-c", "printf 'failure details' >&2; exit 7").Run()
	if err == nil {
		t.Fatal("Run() error = nil, want error")
	}
	if out != "failure details" {
		t.Fatalf("Run() output = %q, want failure details", out)
	}
	if !strings.Contains(err.Error(), "failure details") {
		t.Fatalf("error = %q, want command output included", err)
	}
}

func TestRunCode(t *testing.T) {
	out, code, err := New("sh", "-c", "printf 'partial'; exit 3").RunCode()
	if err == nil {
		t.Fatal("RunCode() error = nil, want error")
	}
	if out != "partial" {
		t.Fatalf("RunCode() output = %q, want partial", out)
	}
	if code != 3 {
		t.Fatalf("RunCode() code = %d, want 3", code)
	}
	if !strings.Contains(err.Error(), "partial") {
		t.Fatalf("error = %q, want command output included", err)
	}
}

func TestRunCodeNotStarted(t *testing.T) {
	_, code, err := New("t2s-command-that-does-not-exist").RunCode()
	if err == nil {
		t.Fatal("RunCode() error = nil, want error")
	}
	if code != -1 {
		t.Fatalf("RunCode() code = %d, want -1", code)
	}
}

func TestString(t *testing.T) {
	cmd := New("echo", "a", "b")
	if got := cmd.String(); got != "echo a b" {
		t.Fatalf("String() = %q, want echo a b", got)
	}
}

func TestNewContextCancelsCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := NewContext(ctx, "sh", "-c", "sleep 5").Run()
	if err == nil {
		t.Fatal("Run() error = nil, want context cancellation error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Run() took %s, command was not canceled", elapsed)
	}
}
