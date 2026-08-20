// Package diag turns the output of helm, skopeo and docker into explanations a
// person can act on.
//
// These tools report failures in their own vocabulary — "requested access to the
// resource is denied", "manifest unknown", "x509: certificate signed by unknown
// authority". Each says something specific about what to do next, so the output
// is matched against the causes that actually come up when mirroring and
// translated into a sentence and, where one exists, a concrete next step.
package diag

import (
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sirupsen/logrus"
)

// Cause explains a failure and, where possible, what to do about it.
//
// The zero value means the output was not recognised; callers should fall back
// to reporting the tool's own first line.
type Cause struct {
	// Summary is a short phrase completing "could not ...: <summary>".
	Summary string
	// Hint is an optional next step.
	Hint string
}

// Known reports whether the output was recognised.
func (c Cause) Known() bool { return c.Summary != "" }

// String renders the cause and any hint as one sentence.
func (c Cause) String() string {
	if c.Hint == "" {
		return c.Summary
	}
	return c.Summary + ". " + c.Hint
}

// rule matches tool output and explains it. Rules are tried in order, so the
// more specific ones come first.
type rule struct {
	// patterns are matched case-insensitively; any one is enough.
	patterns []string
	// explain builds the cause. host is the registry the operation involved,
	// which may be empty.
	explain func(host string) Cause
}

var rules = []rule{
	{
		// A registry serving HTTP where HTTPS was attempted. Checked before the
		// certificate rules, whose wording it can otherwise resemble.
		patterns: []string{"server gave http response to https client"},
		explain: func(host string) Cause {
			return Cause{
				Summary: "the registry speaks plain HTTP, not HTTPS",
				Hint:    hintFlag("--plain-http-registry", host),
			}
		},
	},
	{
		patterns: []string{"x509:", "certificate signed by unknown authority", "certificate is not trusted", "tls: failed to verify"},
		explain: func(host string) Cause {
			return Cause{
				Summary: "the registry's TLS certificate could not be verified",
				Hint:    hintFlag("--insecure-tls-registry", host),
			}
		},
	},
	{
		patterns: []string{"requested access to the resource is denied", "unauthorized", "authentication required", "denied:", "403 forbidden"},
		explain: func(host string) Cause {
			hint := "The image may have been withdrawn upstream, or it is private."
			if host != "" {
				hint += " If it is private, log in with: docker login " + host
			}
			return Cause{Summary: "access was denied", Hint: hint}
		},
	},
	{
		patterns: []string{"manifest unknown", "manifest for", "no such manifest", "not found in", "404 not found", "chart not found"},
		explain: func(string) Cause {
			return Cause{
				Summary: "it does not exist at that version",
				Hint:    "Check the tag or chart version is spelled correctly and still published.",
			}
		},
	},
	{
		patterns: []string{"name unknown", "repository name not known", "repository does not exist"},
		explain: func(string) Cause {
			return Cause{
				Summary: "the repository does not exist",
				Hint:    "Check the registry and repository path.",
			}
		},
	},
	{
		patterns: []string{"toomanyrequests", "rate limit", "429 too many requests"},
		explain: func(string) Cause {
			return Cause{
				Summary: "the registry is rate limiting requests",
				Hint:    "Wait and try again, or authenticate to raise the limit. A lower --concurrency also helps.",
			}
		},
	},
	{
		patterns: []string{"no such host", "connection refused", "i/o timeout", "network is unreachable", "temporary failure in name resolution", "dial tcp"},
		explain: func(host string) Cause {
			summary := "the registry could not be reached"
			if host != "" {
				summary = "the registry " + host + " could not be reached"
			}
			return Cause{Summary: summary, Hint: "Check the address and your network connection."}
		},
	},
	{
		patterns: []string{"no space left on device"},
		explain: func(string) Cause {
			return Cause{
				Summary: "the disk is full",
				Hint:    "Free some space, or point --output-dir at a larger volume.",
			}
		},
	},
	{
		patterns: []string{"unknown flag", "unknown shorthand flag"},
		explain: func(string) Cause {
			return Cause{
				Summary: "the installed helm does not support a flag this needs",
				Hint:    "The plain-HTTP and insecure-TLS options require helm 3.13 or later.",
			}
		},
	},
	{
		patterns: []string{"found in chart.yaml, but missing in charts/"},
		explain: func(string) Cause {
			return Cause{
				Summary: "the chart declares dependencies that are not vendored",
				Hint:    "This is a bug in lmmtfy; please report it with the chart name.",
			}
		},
	},
}

// hintFlag suggests a per-registry flag, naming the host when it is known.
func hintFlag(flag, host string) string {
	if host == "" {
		return "Pass " + flag + " for that registry."
	}
	return "If that is expected, pass " + flag + " " + host
}

// Classify explains tool output. ref is the registry reference the operation
// concerned — an image reference or a repository URL — and is used to name the
// host in hints; it may be empty.
func Classify(output, ref string) Cause {
	lower := strings.ToLower(output)
	host := registry.Host(ref)

	for _, r := range rules {
		for _, pattern := range r.patterns {
			if strings.Contains(lower, pattern) {
				return r.explain(host)
			}
		}
	}
	return Cause{}
}

// FirstLine returns the most useful single line of tool output, for failures
// that Classify does not recognise.
//
// skopeo and helm prefix their diagnostics with timestamps and log levels, and
// the substance follows a "msg=" or "Error:" marker, so those are preferred over
// the raw first line.
func FirstLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if idx := strings.Index(line, "msg=\""); idx >= 0 {
			rest := line[idx+len("msg=\""):]
			if end := strings.LastIndex(rest, "\""); end > 0 {
				return rest[:end]
			}
			return rest
		}
		if rest, ok := strings.CutPrefix(line, "Error:"); ok {
			return strings.TrimSpace(rest)
		}
	}

	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// Explain describes a failure in one sentence, preferring a recognised cause and
// falling back to the tool's own words.
func Explain(output, ref string) string {
	if cause := Classify(output, ref); cause.Known() {
		return cause.String()
	}
	if line := FirstLine(output); line != "" {
		return line
	}
	return "the reason was not reported"
}

// LogLines reports a multi-line message as one log entry per line.
//
// A newline inside a single log message is escaped by the formatter, so command
// output logged as one entry arrives as an unreadable single line. Splitting it
// keeps it legible, at the cost of several entries.
func LogLines(level logrus.Level, header, body string) {
	logrus.StandardLogger().Log(level, header)
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			logrus.StandardLogger().Log(level, "  "+line)
		}
	}
}
