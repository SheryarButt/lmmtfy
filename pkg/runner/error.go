package runner

import (
	"errors"
	"fmt"
	"strings"
)

// CommandError reports a failed external command.
//
// The tool's output is kept separate from the message so callers can present a
// short explanation by default and the full output only when asked for it.
type CommandError struct {
	// Name is the executable, e.g. "skopeo".
	Name string
	// Args are the arguments it was given.
	Args []string
	// Output is everything the command wrote, combining stdout and stderr.
	Output string
	// Err is the underlying process error, typically an exit status.
	Err error
}

// Error is deliberately brief: it names the command and how it failed, without
// the output, which is often many lines of tool diagnostics.
func (e *CommandError) Error() string {
	return fmt.Sprintf("%s failed: %v", e.command(), e.Err)
}

// Unwrap exposes the underlying process error.
func (e *CommandError) Unwrap() error { return e.Err }

// command renders the executable and its first argument, which for the tools
// driven here is the subcommand: "skopeo copy", "helm pull".
func (e *CommandError) command() string {
	if len(e.Args) > 0 {
		return e.Name + " " + e.Args[0]
	}
	return e.Name
}

// Detail returns the full command line and its output, for debug logging.
func (e *CommandError) Detail() string {
	var b strings.Builder
	b.WriteString(e.Name)
	for _, arg := range e.Args {
		b.WriteString(" ")
		b.WriteString(arg)
	}
	fmt.Fprintf(&b, "\nexited with: %v", e.Err)
	if out := strings.TrimSpace(e.Output); out != "" {
		b.WriteString("\noutput:\n")
		b.WriteString(out)
	}
	return b.String()
}

// Detail returns the fullest available description of an error, including the
// output of any command that produced it. Use it for debug logging, where the
// whole picture is wanted; the error's own message stays short.
func Detail(err error) string {
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Detail()
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// Output returns the raw output of the command behind an error, if any.
func Output(err error) string {
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Output
	}
	return ""
}
