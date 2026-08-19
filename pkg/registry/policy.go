// Package registry describes how to reach individual registries.
//
// Mirroring commonly involves internal registries that are served over plain
// HTTP or present a certificate from a private CA, while public source
// registries are reached over verified HTTPS. Transport settings therefore
// belong to a registry host rather than to a run, and are recorded here per
// host, the same way container runtimes express insecure registries.
package registry

import (
	"strings"
)

// Policy records which registry hosts need relaxed transport settings.
//
// The zero Policy treats every registry as HTTPS with a verified certificate.
type Policy struct {
	plainHTTP   map[string]bool
	insecureTLS map[string]bool
}

// NewPolicy builds a policy from lists of registry hosts. Hosts are matched
// exactly, including any port, e.g. "localhost:5000".
func NewPolicy(plainHTTP, insecureTLS []string) Policy {
	return Policy{
		plainHTTP:   hostSet(plainHTTP),
		insecureTLS: hostSet(insecureTLS),
	}
}

func hostSet(hosts []string) map[string]bool {
	if len(hosts) == 0 {
		return nil
	}
	set := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		if h := Host(host); h != "" {
			set[h] = true
		}
	}
	return set
}

// IsPlainHTTP reports whether the registry behind ref is served over HTTP.
func (p Policy) IsPlainHTTP(ref string) bool {
	return p.plainHTTP[Host(ref)]
}

// IsInsecureTLS reports whether the certificate of the registry behind ref
// should be accepted without verification.
func (p Policy) IsInsecureTLS(ref string) bool {
	return p.insecureTLS[Host(ref)]
}

// HelmFlags returns the transport flags helm needs for a reference. They are
// accepted by pull, push and dependency update alike.
func (p Policy) HelmFlags(ref string) []string {
	var flags []string
	if p.IsPlainHTTP(ref) {
		flags = append(flags, "--plain-http")
	}
	if p.IsInsecureTLS(ref) {
		flags = append(flags, "--insecure-skip-tls-verify")
	}
	return flags
}

// SkopeoTLSVerify reports whether skopeo should verify TLS for a reference.
// Plain HTTP and an unverified certificate are the same setting to skopeo.
func (p Policy) SkopeoTLSVerify(ref string) bool {
	return !p.IsPlainHTTP(ref) && !p.IsInsecureTLS(ref)
}

// Host extracts the registry host from a reference.
//
// It accepts the shapes this tool passes around: a bare host ("localhost:5000"),
// a URL ("oci://host/path", "https://host/path") and an image reference
// ("host/namespace/image:tag"). A reference with no host component, such as the
// short form "nginx:1.20", yields the empty string.
func Host(ref string) string {
	s := strings.TrimSpace(ref)
	if s == "" {
		return ""
	}

	// Strip a scheme, if any.
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+len("://"):]
	}

	if slash := strings.Index(s, "/"); slash >= 0 {
		// With a path, the first segment is a registry when it carries a domain,
		// a port, or is localhost. Anything else is a Docker Hub namespace.
		first := s[:slash]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			return first
		}
		return ""
	}

	// Without a path, "registry.internal:5000" and "nginx:1.20" have the same
	// shape. What separates them is that a port is numeric and a tag is not.
	if colon := strings.Index(s, ":"); colon > 0 {
		if !isNumeric(s[colon+1:]) {
			return ""
		}
		return s
	}

	// A bare name is a host only if it is a domain or localhost; otherwise it is
	// an image name such as "nginx".
	if s == "localhost" || strings.Contains(s, ".") {
		return s
	}
	return ""
}

// isNumeric reports whether s is a non-empty run of digits.
func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
