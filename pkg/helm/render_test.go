package helm

import (
	"sort"
	"testing"
	"time"
)

func TestParseRenderedImages(t *testing.T) {
	manifests := []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  template:
    spec:
      initContainers:
        - name: init
          image: quay.io/example/init:v1
      containers:
        - name: app
          image: "registry.k8s.io/ksm/ksm:v2.10.1"
        - name: sidecar
          image: nginx:1.20
---
apiVersion: v1
kind: Service
metadata:
  name: app
spec:
  ports:
    - port: 80
---
apiVersion: v1
kind: Pod
metadata:
  name: other
spec:
  containers:
    - name: repeat
      image: quay.io/example/init:v2
`)

	got, err := parseRenderedImages(manifests)
	if err != nil {
		t.Fatalf("parseRenderedImages failed: %v", err)
	}

	want := map[string][]string{
		"quay.io/example/init":    {"v1", "v2"},
		"registry.k8s.io/ksm/ksm": {"v2.10.1"},
		// Short references are normalized the same way the parser does, so keys
		// match what the values scan produces.
		"docker.io/library/nginx": {"1.20"},
	}

	if len(got) != len(want) {
		t.Errorf("got %d repositories, want %d: %v", len(got), len(want), got)
	}
	for repo, wantTags := range want {
		gotTags := got[repo]
		sort.Strings(gotTags)
		if len(gotTags) != len(wantTags) {
			t.Errorf("%s tags = %v, want %v", repo, gotTags, wantTags)
			continue
		}
		for i := range wantTags {
			if gotTags[i] != wantTags[i] {
				t.Errorf("%s tags = %v, want %v", repo, gotTags, wantTags)
				break
			}
		}
	}
}

func TestParseRenderedImagesIgnoresNonImageFields(t *testing.T) {
	// "image" appears only as a container field; a mapping named image in
	// rendered output is not a reference.
	manifests := []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
data:
  note: "image: not-a-container"
`)

	got, err := parseRenderedImages(manifests)
	if err != nil {
		t.Fatalf("parseRenderedImages failed: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected no images, got %v", got)
	}
}

func TestParseRenderedImagesStopsOnAnUnparsableDocument(t *testing.T) {
	// yaml.v3 does not advance past a syntax error, so this must terminate
	// rather than spin. Anything read before the error is still usable.
	manifests := []byte(`apiVersion: v1
kind: Pod
spec:
  containers:
    - name: good
      image: quay.io/example/good:v1
---
kind: Pod
	badtab: x
---
apiVersion: v1
kind: Pod
spec:
  containers:
    - name: unreached
      image: quay.io/example/unreached:v1
`)

	done := make(chan map[string][]string, 1)
	go func() {
		got, err := parseRenderedImages(manifests)
		if err != nil {
			t.Errorf("parseRenderedImages returned an error: %v", err)
		}
		done <- got
	}()

	select {
	case got := <-done:
		if _, ok := got["quay.io/example/good"]; !ok {
			t.Errorf("expected the images read before the error, got %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("parseRenderedImages did not terminate on an unparsable document")
	}
}

func TestParseRenderedImagesHandlesEmptyOutput(t *testing.T) {
	got, err := parseRenderedImages(nil)
	if err != nil {
		t.Fatalf("parseRenderedImages failed: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected no images, got %v", got)
	}
}

func TestSplitRenderedRef(t *testing.T) {
	tests := []struct {
		ref      string
		wantRepo string
		wantTag  string
		wantOK   bool
	}{
		{"quay.io/example/app:v1", "quay.io/example/app", "v1", true},
		{"nginx:1.20", "docker.io/library/nginx", "1.20", true},
		// A digest-only reference names no tag to compare against.
		{"quay.io/example/app@sha256:abcd", "", "", false},
		{"", "", "", false},
	}

	for _, tt := range tests {
		repo, tag, ok := splitRenderedRef(tt.ref)
		if ok != tt.wantOK {
			t.Errorf("splitRenderedRef(%q) ok = %v, want %v", tt.ref, ok, tt.wantOK)
			continue
		}
		if ok && (repo != tt.wantRepo || tag != tt.wantTag) {
			t.Errorf("splitRenderedRef(%q) = (%q, %q), want (%q, %q)",
				tt.ref, repo, tag, tt.wantRepo, tt.wantTag)
		}
	}
}
