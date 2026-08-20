package runner

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCommandErrorKeepsOutputOutOfItsMessage(t *testing.T) {
	// The point of the type: the message stays short enough to show a user,
	// while the output remains available for debug logging.
	err := &CommandError{
		Name:   "skopeo",
		Args:   []string{"copy", "--all", "docker://a", "docker://b"},
		Output: "time=\"...\" level=fatal msg=\"requested access to the resource is denied\"",
		Err:    errors.New("exit status 1"),
	}

	msg := err.Error()
	if !strings.Contains(msg, "skopeo copy") {
		t.Errorf("message should name the command: %q", msg)
	}
	if strings.Contains(msg, "requested access") {
		t.Errorf("message should not carry the output: %q", msg)
	}

	detail := err.Detail()
	for _, want := range []string{"skopeo copy --all", "exit status 1", "requested access"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail should contain %q: %q", want, detail)
		}
	}
}

func TestCommandErrorUnwraps(t *testing.T) {
	inner := errors.New("exit status 125")
	err := fmt.Errorf("copying failed: %w", &CommandError{Name: "docker", Err: inner})

	if !errors.Is(err, inner) {
		t.Error("the underlying process error should remain reachable")
	}

	var cmdErr *CommandError
	if !errors.As(err, &cmdErr) {
		t.Fatal("the command error should be recoverable from a wrapped error")
	}
	if cmdErr.Name != "docker" {
		t.Errorf("Name = %q, want docker", cmdErr.Name)
	}
}

func TestDetailAndOutputReachThroughWrapping(t *testing.T) {
	wrapped := fmt.Errorf("chart failed: %w", &CommandError{
		Name:   "helm",
		Args:   []string{"pull", "missing"},
		Output: "Error: chart not found",
		Err:    errors.New("exit status 1"),
	})

	if got := Detail(wrapped); !strings.Contains(got, "Error: chart not found") {
		t.Errorf("Detail() lost the output: %q", got)
	}
	if got := Output(wrapped); got != "Error: chart not found" {
		t.Errorf("Output() = %q", got)
	}
}

func TestDetailFallsBackToTheErrorMessage(t *testing.T) {
	if got := Detail(errors.New("plain failure")); got != "plain failure" {
		t.Errorf("Detail() = %q", got)
	}
	if got := Detail(nil); got != "" {
		t.Errorf("Detail(nil) = %q, want empty", got)
	}
	if got := Output(errors.New("plain failure")); got != "" {
		t.Errorf("Output() of a non-command error = %q, want empty", got)
	}
}

func TestCommandErrorWithoutArgs(t *testing.T) {
	err := &CommandError{Name: "skopeo", Err: errors.New("not found")}
	if !strings.Contains(err.Error(), "skopeo failed") {
		t.Errorf("unexpected message %q", err.Error())
	}
}
