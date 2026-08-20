package diag

import (
	"strings"
	"testing"
)

func TestClassifyRecognisesTheFailuresThatComeUp(t *testing.T) {
	tests := []struct {
		name       string
		output     string
		ref        string
		wantPhrase string
		wantHint   string
	}{
		{
			name:       "withdrawn or private image",
			output:     `level=fatal msg="initializing source docker://bitnami/bitnami-shell:11-debian-11-r95: reading manifest 11-debian-11-r95 in docker.io/bitnami/bitnami-shell: requested access to the resource is denied"`,
			ref:        "docker.io/bitnami/bitnami-shell:11-debian-11-r95",
			wantPhrase: "access was denied",
			wantHint:   "docker login docker.io",
		},
		{
			name:       "missing tag",
			output:     "Error: manifest unknown",
			ref:        "quay.io/example/app:v9",
			wantPhrase: "does not exist at that version",
		},
		{
			name:       "chart version absent from repository",
			output:     `Error: chart "ingress-nginx" version "4.8.4" not found in https://kubernetes.github.io/ingress-nginx repository`,
			ref:        "https://kubernetes.github.io/ingress-nginx",
			wantPhrase: "does not exist at that version",
		},
		{
			name:       "repository absent",
			output:     "Error response from daemon: name unknown",
			ref:        "registry.internal/nope",
			wantPhrase: "repository does not exist",
		},
		{
			name:       "http registry reached over https",
			output:     `Get "https://registry.internal:5000/v2/": http: server gave HTTP response to HTTPS client`,
			ref:        "oci://registry.internal:5000/charts",
			wantPhrase: "plain HTTP",
			wantHint:   "--plain-http-registry registry.internal:5000",
		},
		{
			name:       "untrusted certificate",
			output:     "x509: certificate signed by unknown authority",
			ref:        "oci://registry.internal/charts",
			wantPhrase: "certificate could not be verified",
			wantHint:   "--insecure-tls-registry registry.internal",
		},
		{
			name:       "rate limited",
			output:     "toomanyrequests: You have reached your pull rate limit",
			ref:        "docker.io/library/nginx:1.20",
			wantPhrase: "rate limiting",
			wantHint:   "--concurrency",
		},
		{
			name:       "registry unreachable",
			output:     `dial tcp: lookup registry.internal: no such host`,
			ref:        "registry.internal/mirror/app:v1",
			wantPhrase: "registry.internal could not be reached",
		},
		{
			name:       "disk full",
			output:     "write /var/lib/containers: no space left on device",
			ref:        "",
			wantPhrase: "disk is full",
		},
		{
			name:       "helm too old for a flag",
			output:     "Error: unknown flag: --plain-http",
			ref:        "",
			wantPhrase: "does not support a flag",
			wantHint:   "3.13",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cause := Classify(tt.output, tt.ref)
			if !cause.Known() {
				t.Fatalf("output was not recognised: %q", tt.output)
			}
			if !strings.Contains(cause.String(), tt.wantPhrase) {
				t.Errorf("cause %q does not mention %q", cause, tt.wantPhrase)
			}
			if tt.wantHint != "" && !strings.Contains(cause.Hint, tt.wantHint) {
				t.Errorf("hint %q does not mention %q", cause.Hint, tt.wantHint)
			}
		})
	}
}

func TestClassifyPrefersPlainHTTPOverCertificateWording(t *testing.T) {
	// A registry serving HTTP where HTTPS was tried mentions both, and the
	// actionable advice is the plain-HTTP flag, not disabling verification.
	output := `Get "https://registry.internal:5000/v2/": http: server gave HTTP response to HTTPS client`
	cause := Classify(output, "oci://registry.internal:5000/charts")

	if !strings.Contains(cause.Hint, "--plain-http-registry") {
		t.Errorf("expected the plain-HTTP hint, got %q", cause.Hint)
	}
}

func TestClassifyReturnsUnknownForUnfamiliarOutput(t *testing.T) {
	if cause := Classify("something entirely unexpected happened", "x.io/y"); cause.Known() {
		t.Errorf("expected an unrecognised cause, got %q", cause)
	}
}

func TestClassifyWithoutAHostOmitsTheLoginHint(t *testing.T) {
	// A short reference names no registry, so there is no host to suggest.
	cause := Classify("requested access to the resource is denied", "nginx:1.20")
	if strings.Contains(cause.Hint, "docker login") {
		t.Errorf("hint should not suggest logging in to an unknown host: %q", cause.Hint)
	}
	if !strings.Contains(cause.Summary, "access was denied") {
		t.Errorf("unexpected summary %q", cause.Summary)
	}
}

func TestFirstLinePrefersTheSubstance(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{
			name:   "skopeo log line",
			output: `time="2026-08-19T13:14:40+02:00" level=fatal msg="something went wrong downstream"`,
			want:   "something went wrong downstream",
		},
		{
			name:   "helm error prefix",
			output: "Error: something helm did not like",
			want:   "something helm did not like",
		},
		{
			name:   "plain output",
			output: "  just a line\nand another",
			want:   "just a line",
		},
		{
			name:   "substance on a later line",
			output: "warning: ignore me\nError: the real problem",
			want:   "the real problem",
		},
		{
			name:   "empty",
			output: "   \n  ",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FirstLine(tt.output); got != tt.want {
				t.Errorf("FirstLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExplainFallsBackToTheToolsOwnWords(t *testing.T) {
	got := Explain(`level=fatal msg="a cause with no rule"`, "x.io/y")
	if got != "a cause with no rule" {
		t.Errorf("Explain() = %q, want the tool's own message", got)
	}

	if got := Explain("", ""); got != "the reason was not reported" {
		t.Errorf("Explain() with no output = %q", got)
	}
}
