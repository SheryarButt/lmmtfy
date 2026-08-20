package image

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sirupsen/logrus"
)

// TestMain silences progress logging so the test output stays readable.
func TestMain(m *testing.M) {
	logrus.SetOutput(io.Discard)
	os.Exit(m.Run())
}

func newTestMirrorer(t *testing.T, fake *runner.Fake, opts Options) *Mirrorer {
	t.Helper()
	if opts.TargetRegistry == "" {
		opts.TargetRegistry = "registry.internal/mirror"
	}
	opts.Runner = fake
	m, err := NewMirrorer(opts)
	if err != nil {
		t.Fatalf("NewMirrorer failed: %v", err)
	}
	return m
}

func mustParse(t *testing.T, refs ...string) []*ImageReference {
	t.Helper()
	var parsed []*ImageReference
	for _, r := range refs {
		ref, err := ParseImageReference(r)
		if err != nil {
			t.Fatalf("ParseImageReference(%q) failed: %v", r, err)
		}
		parsed = append(parsed, ref)
	}
	return parsed
}

func TestMirrorRefsUsesSkopeoWithAllArchitectures(t *testing.T) {
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{})

	targets, err := m.MirrorRefs(context.Background(), mustParse(t, "quay.io/prometheus/prometheus:v2.48.0"))
	if err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}

	want := "registry.internal/mirror/prometheus:v2.48.0"
	if got := targets["quay.io/prometheus/prometheus:v2.48.0"]; got != want {
		t.Errorf("target = %q, want %q", got, want)
	}

	calls := fake.CallsTo("skopeo")
	if len(calls) != 1 {
		t.Fatalf("expected 1 skopeo call, got %v", fake.Commands())
	}
	cmd := calls[0].String()
	// --all is what preserves every architecture in the manifest.
	for _, expected := range []string{
		"copy", "--all",
		"docker://quay.io/prometheus/prometheus:v2.48.0",
		"docker://" + want,
	} {
		if !strings.Contains(cmd, expected) {
			t.Errorf("skopeo call %q is missing %q", cmd, expected)
		}
	}
}

func TestMirrorRefsAppliesPerRegistryTransport(t *testing.T) {
	// A public source over verified HTTPS copied into an internal registry
	// served over HTTP must verify only the source.
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{
		TargetRegistry: "registry.internal:5000/mirror",
		Policy:         registry.NewPolicy([]string{"registry.internal:5000"}, nil),
	})

	if _, err := m.MirrorRefs(context.Background(), mustParse(t, "quay.io/example/app:v1")); err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}

	cmd := fake.CallsTo("skopeo")[0].String()
	if !strings.Contains(cmd, "--src-tls-verify=true") {
		t.Errorf("expected the public source to be verified: %s", cmd)
	}
	if !strings.Contains(cmd, "--dest-tls-verify=false") {
		t.Errorf("expected the HTTP target not to be verified: %s", cmd)
	}
}

func TestMirrorRefsFallsBackToDockerWhenSkopeoMissing(t *testing.T) {
	fake := &runner.Fake{Unavailable: []string{"skopeo"}}
	m := newTestMirrorer(t, fake, Options{})

	if _, err := m.MirrorRefs(context.Background(), mustParse(t, "nginx:1.20")); err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}

	if len(fake.CallsTo("skopeo")) != 0 {
		t.Error("skopeo should not be invoked when it is unavailable")
	}

	want := []string{
		"docker pull docker.io/library/nginx:1.20",
		"docker tag docker.io/library/nginx:1.20 registry.internal/mirror/nginx:1.20",
		"docker push registry.internal/mirror/nginx:1.20",
	}
	got := fake.Commands()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestMirrorRefsDoesNotFallBackOnCopyFailure(t *testing.T) {
	// A failed copy usually means a missing credential or an absent source.
	// Retrying with docker would only produce a second, more confusing failure.
	fake := &runner.Fake{
		Handler: func(name string, args []string) ([]byte, error) {
			if name == "skopeo" {
				return []byte("unauthorized"), fmt.Errorf("exit status 1: unauthorized")
			}
			return nil, nil
		},
	}
	m := newTestMirrorer(t, fake, Options{})

	if _, err := m.MirrorRefs(context.Background(), mustParse(t, "nginx:1.20")); err == nil {
		t.Fatal("expected an error when the copy fails")
	}
	if len(fake.CallsTo("docker")) != 0 {
		t.Errorf("docker should not be tried after a copy failure: %v", fake.Commands())
	}
}

func TestMirrorRefsRequestedToolMustBeInstalled(t *testing.T) {
	fake := &runner.Fake{Unavailable: []string{"skopeo"}}
	m := newTestMirrorer(t, fake, Options{Tool: ToolSkopeo})

	_, err := m.MirrorRefs(context.Background(), mustParse(t, "nginx:1.20"))
	if err == nil || !strings.Contains(err.Error(), "skopeo") {
		t.Errorf("expected an error naming skopeo, got %v", err)
	}
}

func TestMirrorRefsReportsEveryFailureAndKeepsSuccesses(t *testing.T) {
	// One bad image must not discard the images that copied successfully.
	fake := &runner.Fake{
		Handler: func(name string, args []string) ([]byte, error) {
			for _, arg := range args {
				if strings.Contains(arg, "docker://registry.internal/mirror/broken") {
					return nil, fmt.Errorf("manifest unknown")
				}
			}
			return nil, nil
		},
	}
	m := newTestMirrorer(t, fake, Options{})

	refs := mustParse(t, "example/good:v1", "example/broken:v1", "example/broken-too:v1")
	targets, err := m.MirrorRefs(context.Background(), refs)

	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "2 of 3 images could not be copied") {
		t.Errorf("error should count every failure: %v", err)
	}
	if !strings.Contains(err.Error(), "example/broken:v1") {
		t.Errorf("error should name the failed image: %v", err)
	}
	if got := targets["docker.io/example/good:v1"]; got != "registry.internal/mirror/good:v1" {
		t.Errorf("successful image should still be reported, got %q", got)
	}
}

func TestMirrorRefsRejectsFlatteningCollisions(t *testing.T) {
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{})

	// Both flatten to "prometheus" under the target namespace.
	refs := mustParse(t, "quay.io/prometheus/prometheus:v1", "docker.io/library/prometheus:v1")
	_, err := m.MirrorRefs(context.Background(), refs)

	if err == nil {
		t.Fatal("expected a collision error")
	}
	if !strings.Contains(err.Error(), "overwrite") {
		t.Errorf("error should explain the overwrite: %v", err)
	}
	if len(fake.Calls()) != 0 {
		t.Errorf("nothing should be copied when targets collide: %v", fake.Commands())
	}
}

func TestMirrorRefsCopiesEachImageOnce(t *testing.T) {
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{})

	// The same image is commonly declared in several places.
	refs := mustParse(t, "nginx:1.20", "docker.io/library/nginx:1.20", "nginx:1.20")
	if _, err := m.MirrorRefs(context.Background(), refs); err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}

	if got := len(fake.CallsTo("skopeo")); got != 1 {
		t.Errorf("expected 1 copy, got %d: %v", got, fake.Commands())
	}
}

func TestMirrorRefsRespectsConcurrencyLimit(t *testing.T) {
	var (
		mu      sync.Mutex
		running int
		peak    int
		total   int64
	)

	fake := &runner.Fake{
		Handler: func(name string, args []string) ([]byte, error) {
			mu.Lock()
			running++
			if running > peak {
				peak = running
			}
			mu.Unlock()

			atomic.AddInt64(&total, 1)
			// Hold the slot long enough for peers to pile up if unbounded.
			done := make(chan struct{})
			go func() { close(done) }()
			<-done

			mu.Lock()
			running--
			mu.Unlock()
			return nil, nil
		},
	}

	m := newTestMirrorer(t, fake, Options{Concurrency: 2})

	var names []string
	for i := 0; i < 20; i++ {
		names = append(names, fmt.Sprintf("example/app%d:v1", i))
	}
	if _, err := m.MirrorRefs(context.Background(), mustParse(t, names...)); err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}

	if total != 20 {
		t.Errorf("copied %d images, want 20", total)
	}
	if peak > 2 {
		t.Errorf("peak concurrency was %d, want at most 2", peak)
	}
}

func TestMirrorRefsDryRunCopiesNothing(t *testing.T) {
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{DryRun: true})

	targets, err := m.MirrorRefs(context.Background(), mustParse(t, "nginx:1.20"))
	if err != nil {
		t.Fatalf("MirrorRefs failed: %v", err)
	}
	if len(fake.Calls()) != 0 {
		t.Errorf("dry run should invoke nothing, got %v", fake.Commands())
	}
	// Targets are still resolved so values files can be rewritten and inspected.
	if got, want := targets["docker.io/library/nginx:1.20"], "registry.internal/mirror/nginx:1.20"; got != want {
		t.Errorf("target = %q, want %q", got, want)
	}
}

func TestMirrorImagesKeysResultsByTheGivenString(t *testing.T) {
	fake := &runner.Fake{}
	m := newTestMirrorer(t, fake, Options{})

	targets, err := m.MirrorImages(context.Background(), []string{"nginx:1.20"})
	if err != nil {
		t.Fatalf("MirrorImages failed: %v", err)
	}
	if _, ok := targets["nginx:1.20"]; !ok {
		t.Errorf("expected the caller's string as the key, got %v", targets)
	}
}

func TestNewMirrorerRequiresTargetRegistry(t *testing.T) {
	if _, err := NewMirrorer(Options{}); err == nil {
		t.Error("expected an error without a target registry")
	}
}

func TestParseTool(t *testing.T) {
	for _, tt := range []struct {
		input   string
		want    Tool
		wantErr bool
	}{
		{"", ToolAuto, false},
		{"auto", ToolAuto, false},
		{"SKOPEO", ToolSkopeo, false},
		{" docker ", ToolDocker, false},
		{"podman", "", true},
	} {
		got, err := ParseTool(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseTool(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			continue
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("ParseTool(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
