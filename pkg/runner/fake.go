package runner

import (
	"context"
	"strings"
	"sync"
)

// Call is one recorded command invocation.
type Call struct {
	Name string
	Args []string
}

// String renders the call as it would appear on a command line.
func (c Call) String() string {
	return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
}

// Fake is a Runner that records invocations instead of executing them, for use
// in tests.
type Fake struct {
	// Handler, when set, produces the output and error for each call and may
	// perform side effects such as creating the files a real command would.
	Handler func(name string, args []string) ([]byte, error)
	// Unavailable lists executables that Available reports as missing.
	Unavailable []string

	mu    sync.Mutex
	calls []Call
}

// Run records the call and delegates to Handler when one is set.
func (f *Fake) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, Call{Name: name, Args: args})
	f.mu.Unlock()

	if f.Handler != nil {
		return f.Handler(name, args)
	}
	return nil, nil
}

// Available reports whether the executable was not listed as unavailable.
func (f *Fake) Available(name string) bool {
	for _, missing := range f.Unavailable {
		if missing == name {
			return false
		}
	}
	return true
}

// Calls returns the recorded invocations in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// CallsTo returns the recorded invocations of one executable.
func (f *Fake) CallsTo(name string) []Call {
	var matching []Call
	for _, call := range f.Calls() {
		if call.Name == name {
			matching = append(matching, call)
		}
	}
	return matching
}

// Commands renders every recorded call as a command line.
func (f *Fake) Commands() []string {
	calls := f.Calls()
	out := make([]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, call.String())
	}
	return out
}
