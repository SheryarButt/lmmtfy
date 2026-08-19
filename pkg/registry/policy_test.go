package registry

import "testing"

func TestHost(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"localhost:5000", "localhost:5000"},
		{"localhost", "localhost"},
		{"oci://registry.internal:5000/charts", "registry.internal:5000"},
		{"https://prometheus-community.github.io/helm-charts", "prometheus-community.github.io"},
		{"quay.io/prometheus/prometheus:v2.48.0", "quay.io"},
		{"registry.internal:5000/mirror/app:v1", "registry.internal:5000"},
		{"docker.io/library/nginx", "docker.io"},
		// A short reference names no registry.
		{"nginx:1.20", ""},
		{"nginx", ""},
		{"bitnami/nginx:1.20", ""},
		{"", ""},
		{"   ", ""},
	}

	for _, tt := range tests {
		if got := Host(tt.input); got != tt.want {
			t.Errorf("Host(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestZeroPolicyTreatsEveryRegistryAsSecure(t *testing.T) {
	var p Policy

	for _, ref := range []string{"localhost:5000/app", "oci://registry.internal/charts", "quay.io/example/app:v1"} {
		if p.IsPlainHTTP(ref) {
			t.Errorf("IsPlainHTTP(%q) = true, want false", ref)
		}
		if p.IsInsecureTLS(ref) {
			t.Errorf("IsInsecureTLS(%q) = true, want false", ref)
		}
		if !p.SkopeoTLSVerify(ref) {
			t.Errorf("SkopeoTLSVerify(%q) = false, want true", ref)
		}
		if flags := p.HelmFlags(ref); len(flags) != 0 {
			t.Errorf("HelmFlags(%q) = %v, want none", ref, flags)
		}
	}
}

func TestPolicyMatchesByHost(t *testing.T) {
	p := NewPolicy([]string{"registry.internal:5000"}, []string{"secure.example.com"})

	// The setting follows the host, whatever shape the reference takes.
	for _, ref := range []string{
		"registry.internal:5000",
		"oci://registry.internal:5000/charts",
		"registry.internal:5000/mirror/app:v1",
	} {
		if !p.IsPlainHTTP(ref) {
			t.Errorf("IsPlainHTTP(%q) = false, want true", ref)
		}
		if p.SkopeoTLSVerify(ref) {
			t.Errorf("SkopeoTLSVerify(%q) = true, want false", ref)
		}
	}

	// A different host, and a different port on the same host, are unaffected.
	for _, ref := range []string{"quay.io/example/app:v1", "registry.internal:6000/mirror/app:v1"} {
		if p.IsPlainHTTP(ref) {
			t.Errorf("IsPlainHTTP(%q) = true, want false", ref)
		}
	}

	if !p.IsInsecureTLS("oci://secure.example.com/charts") {
		t.Error("expected secure.example.com to skip certificate verification")
	}
	if p.IsPlainHTTP("oci://secure.example.com/charts") {
		t.Error("skipping verification does not imply plain HTTP")
	}
}

func TestHelmFlags(t *testing.T) {
	tests := []struct {
		name        string
		plainHTTP   []string
		insecureTLS []string
		ref         string
		want        []string
	}{
		{
			name:      "plain http",
			plainHTTP: []string{"registry.internal:5000"},
			ref:       "oci://registry.internal:5000/charts",
			want:      []string{"--plain-http"},
		},
		{
			name:        "unverified certificate",
			insecureTLS: []string{"registry.internal"},
			ref:         "oci://registry.internal/charts",
			want:        []string{"--insecure-skip-tls-verify"},
		},
		{
			name:        "both",
			plainHTTP:   []string{"registry.internal"},
			insecureTLS: []string{"registry.internal"},
			ref:         "oci://registry.internal/charts",
			want:        []string{"--plain-http", "--insecure-skip-tls-verify"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewPolicy(tt.plainHTTP, tt.insecureTLS).HelmFlags(tt.ref)
			if len(got) != len(tt.want) {
				t.Fatalf("HelmFlags = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("HelmFlags[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestSkopeoTLSVerifyIsFalseForEitherRelaxation(t *testing.T) {
	// skopeo makes no distinction between HTTP and an unverified certificate.
	plain := NewPolicy([]string{"a.example.com"}, nil)
	if plain.SkopeoTLSVerify("a.example.com/app:v1") {
		t.Error("expected verification to be off for a plain HTTP registry")
	}

	untrusted := NewPolicy(nil, []string{"b.example.com"})
	if untrusted.SkopeoTLSVerify("b.example.com/app:v1") {
		t.Error("expected verification to be off for an untrusted certificate")
	}
}
