// Package runner executes the external tools this project drives — helm, skopeo
// and docker — behind an interface, so callers can be tested without invoking
// real binaries.
package runner

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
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
// On failure the output is folded into the error: helm and skopeo report the
// actual cause there, while the process exit status alone says only that
// something went wrong.
func (Exec) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if detail := strings.TrimSpace(string(output)); detail != "" {
			return output, fmt.Errorf("%s: %s", err, detail)
		}
		return output, err
	}
	return output, nil
}

// Available reports whether the named executable is on PATH.
func (Exec) Available(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
