package image

import (
	"testing"
)

func TestParseImageReference(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected ImageReference
		wantErr  bool
	}{
		{
			name:  "simple image with tag",
			input: "nginx:1.20",
			expected: ImageReference{
				Registry:   "docker.io",
				Repository: "library/nginx",
				Tag:        "1.20",
				Original:   "nginx:1.20",
			},
		},
		{
			name:  "image with registry and tag",
			input: "quay.io/prometheus/prometheus:v2.48.0",
			expected: ImageReference{
				Registry:   "quay.io",
				Repository: "prometheus/prometheus",
				Tag:        "v2.48.0",
				Original:   "quay.io/prometheus/prometheus:v2.48.0",
			},
		},
		{
			name:  "image with digest",
			input: "nginx@sha256:abcd1234",
			expected: ImageReference{
				Registry:   "docker.io",
				Repository: "library/nginx",
				Digest:     "sha256:abcd1234",
				Original:   "nginx@sha256:abcd1234",
			},
		},
		{
			name:  "namespaced image on docker.io",
			input: "bitnami/nginx:1.20",
			expected: ImageReference{
				Registry:   "docker.io",
				Repository: "bitnami/nginx",
				Tag:        "1.20",
				Original:   "bitnami/nginx:1.20",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseImageReference(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseImageReference() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr {
				if result.Registry != tt.expected.Registry {
					t.Errorf("Registry = %v, want %v", result.Registry, tt.expected.Registry)
				}
				if result.Repository != tt.expected.Repository {
					t.Errorf("Repository = %v, want %v", result.Repository, tt.expected.Repository)
				}
				if result.Tag != tt.expected.Tag {
					t.Errorf("Tag = %v, want %v", result.Tag, tt.expected.Tag)
				}
				if result.Digest != tt.expected.Digest {
					t.Errorf("Digest = %v, want %v", result.Digest, tt.expected.Digest)
				}
			}
		})
	}
}

func TestDetectImageDeclarations(t *testing.T) {
	yamlContent := `
# Simple image reference
image: nginx:1.20

# Repository with tag
image:
  repository: quay.io/prometheus/prometheus
  tag: v2.48.0

# Another simple reference
sidecar:
  image: busybox:latest

# Registry, repository, tag separately
components:
  image:
    registry: docker.io
    repository: bitnami/memcached-exporter
    tag: 0.11.2-debian-11-r0
`

	images, err := DetectImageDeclarations(yamlContent)
	if err != nil {
		t.Fatalf("DetectImageDeclarations failed: %v", err)
	}

	expectedImages := []string{
		"nginx:1.20",
		"busybox:latest",
		"quay.io/prometheus/prometheus:v2.48.0",
	}

	if len(images) < len(expectedImages) {
		t.Errorf("Expected at least %d images, got %d: %v", len(expectedImages), len(images), images)
	}

	// Check if expected images are found
	imageMap := make(map[string]bool)
	for _, img := range images {
		imageMap[img] = true
	}

	for _, expected := range expectedImages {
		if !imageMap[expected] {
			t.Errorf("Expected image %s not found in detected images: %v", expected, images)
		}
	}
}

func TestToTarget(t *testing.T) {
	ref := &ImageReference{
		Registry:   "docker.io",
		Repository: "library/nginx",
		Tag:        "1.20",
		Original:   "nginx:1.20",
	}

	// The source path is flattened to its last segment so the result fits
	// registries allowing only one level below the namespace (Docker Hub).
	target := ref.ToTarget("my-registry.com")
	expected := "my-registry.com/nginx:1.20"

	if target != expected {
		t.Errorf("ToTarget() = %v, want %v", target, expected)
	}
}

func TestToTargetFlattensNestedPaths(t *testing.T) {
	tests := []struct {
		name           string
		source         string
		targetRegistry string
		expected       string
	}{
		{
			name:           "nested path flattens to last segment",
			source:         "quay.io/prometheus/prometheus:v2.48.0",
			targetRegistry: "docker.io/sheryarbutt",
			expected:       "docker.io/sheryarbutt/prometheus:v2.48.0",
		},
		{
			name:           "official image drops implicit library namespace",
			source:         "nginx:1.20",
			targetRegistry: "docker.io/sheryarbutt",
			expected:       "docker.io/sheryarbutt/nginx:1.20",
		},
		{
			name:           "deep path keeps only the image name",
			source:         "quay.io/kubermatic-mirror/images/velero-plugin-for-aws:v1.10.0",
			targetRegistry: "my-registry.com/mirrors",
			expected:       "my-registry.com/mirrors/velero-plugin-for-aws:v1.10.0",
		},
		{
			name:           "digest-only source gets a tag derived from the digest",
			source:         "nginx@sha256:abcd1234",
			targetRegistry: "my-registry.com",
			expected:       "my-registry.com/nginx:sha256-abcd1234",
		},
		{
			name:           "trailing slash on target registry is not doubled",
			source:         "redis:7-alpine",
			targetRegistry: "my-registry.com/mirrors/",
			expected:       "my-registry.com/mirrors/redis:7-alpine",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, err := ParseImageReference(tt.source)
			if err != nil {
				t.Fatalf("ParseImageReference(%q) failed: %v", tt.source, err)
			}
			if got := ref.ToTarget(tt.targetRegistry); got != tt.expected {
				t.Errorf("ToTarget() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestParseImageReferenceRegistryPort(t *testing.T) {
	// A registry port must not be mistaken for a tag.
	ref, err := ParseImageReference("localhost:5000/nginx")
	if err != nil {
		t.Fatalf("ParseImageReference failed: %v", err)
	}
	if ref.Registry != "localhost:5000" {
		t.Errorf("Registry = %v, want localhost:5000", ref.Registry)
	}
	if ref.Repository != "nginx" {
		t.Errorf("Repository = %v, want nginx", ref.Repository)
	}
	if ref.Tag != "latest" {
		t.Errorf("Tag = %v, want latest", ref.Tag)
	}
}

func TestDetectTargetCollisions(t *testing.T) {
	sources := []string{
		"quay.io/prometheus/prometheus:v2.48.0",
		"docker.io/library/prometheus:v2.48.0",
		"nginx:1.20",
	}

	var refs []*ImageReference
	for _, s := range sources {
		ref, err := ParseImageReference(s)
		if err != nil {
			t.Fatalf("ParseImageReference(%q) failed: %v", s, err)
		}
		refs = append(refs, ref)
	}

	collisions := DetectTargetCollisions(refs, "docker.io/sheryarbutt")
	if len(collisions) != 1 {
		t.Fatalf("expected 1 collision, got %d: %v", len(collisions), collisions)
	}
	colliding, ok := collisions["docker.io/sheryarbutt/prometheus:v2.48.0"]
	if !ok {
		t.Fatalf("expected collision on the flattened prometheus target, got %v", collisions)
	}
	if len(colliding) != 2 {
		t.Errorf("expected 2 colliding sources, got %v", colliding)
	}
}
