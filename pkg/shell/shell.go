// Package shell runs external commands and reports their combined output in errors.
package shell

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Command wraps an external command before it is executed.
type Command struct {
	cmd *exec.Cmd
}

// New prepares command with args for execution.
func New(command string, args ...string) *Command {
	return &Command{cmd: exec.Command(command, args...)}
}

// NewContext prepares command with args that is killed when ctx is done.
func NewContext(ctx context.Context, command string, args ...string) *Command {
	return &Command{cmd: exec.CommandContext(ctx, command, args...)}
}

// String returns the command line separated by spaces.
func (c *Command) String() string {
	return strings.Join(c.cmd.Args, " ")
}

// Run executes the command and returns its combined output. The returned error
// wraps the underlying error and includes trimmed command output when present.
func (c *Command) Run() (string, error) {
	out, err := c.cmd.CombinedOutput()
	if err != nil {
		return string(out), commandError(err, out)
	}
	return string(out), nil
}

// RunCode executes the command and returns its combined output and exit code.
// The exit code is -1 when the command could not be started.
func (c *Command) RunCode() (string, int, error) {
	out, err := c.cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return string(out), exitErr.ExitCode(), commandError(err, out)
		}
		return string(out), -1, commandError(err, out)
	}
	return string(out), 0, nil
}

func commandError(err error, out []byte) error {
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, msg)
}
