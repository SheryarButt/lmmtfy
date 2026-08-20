// Package runner executes the external tools this project drives — helm, skopeo
// and docker — behind an interface, so callers can be tested without invoking
// real binaries.
package runner

import (
	"context"
	"os/exec"
)

// Runner executes external commands.
type Runner interface {
	// Run executes the command and returns its combined output. On failure the
	// error includes that output.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Available reports whether the named executable can be found.
	Available(name string) bool
}

// Exec runs commands as subprocesses.
type Exec struct{}

// Run executes the command and returns its combined output.
//
// A failure is reported as a *CommandError, which carries the output separately
// from its message. Tools such as helm and skopeo explain themselves in that
// output, but it runs to many lines, so callers decide when to show it.
func (Exec) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, &CommandError{
			Name:   name,
			Args:   args,
			Output: string(output),
			Err:    err,
		}
	}
	return output, nil
}

// Available reports whether the named executable is on PATH.
func (Exec) Available(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
