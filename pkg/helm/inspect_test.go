package helm

import (
	"context"
	"strings"
	"testing"

	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
)

func newTestInspector(t *testing.T, sim *helmSim, withImages bool) *Inspector {
	t.Helper()

	i, err := NewInspector(InspectOptions{
		WorkDir:    t.TempDir(),
		Runner:     &runner.Fake{Handler: sim.handle},
		WithImages: withImages,
	})
	if err != nil {
		t.Fatalf("NewInspector failed: %v", err)
	}
	return i
}

// flatten renders a tree to lines, for asserting on structure.
func flatten(t *testing.T, root *tree.Node, opts tree.Options) []string {
	t.Helper()
	var b strings.Builder
	if err := tree.Render(&b, []*tree.Node{root}, opts); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

func TestInspectorReportsVendoredDependencies(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	i := newTestInspector(t, sim, false)

	root, err := i.Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}

	if root.Name != "appchart" || root.Version != "2.1.0" {
		t.Errorf("root = %s %s, want appchart 2.1.0", root.Name, root.Version)
	}

	lines := flatten(t, root, tree.Options{HideImages: true, HideTargets: true})
	want := []string{
		"[chart] appchart 2.1.0",
		"└── [chart] libchart 1.0.0",
	}
	if len(lines) != len(want) {
		t.Fatalf("got %v, want %v", lines, want)
	}
	for idx := range want {
		if lines[idx] != want[idx] {
			t.Errorf("line %d = %q, want %q", idx, lines[idx], want[idx])
		}
	}
}

func TestInspectorIncludesImagesOnlyWhenAsked(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}

	without, err := newTestInspector(t, sim, false).Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}
	if counts := tree.Tally([]*tree.Node{without}); counts.Images != 0 {
		t.Errorf("expected no images, got %d", counts.Images)
	}

	with, err := newTestInspector(t, sim, true).Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}

	rendered := strings.Join(flatten(t, with, tree.Options{HideTargets: true}), "\n")
	for _, want := range []string{"quay.io/example/app:v1", "quay.io/example/lib:v2"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("expected %s in:\n%s", want, rendered)
		}
	}
}

func TestInspectorMarksDependenciesThatAreNotVendored(t *testing.T) {
	// A dependency declared but absent from charts/ is fetched at install time,
	// which is worth distinguishing from one that travels with the chart.
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {
			chartYAML: `apiVersion: v2
name: appchart
version: 2.1.0
dependencies:
  - name: absent
    version: "2.0.0"
    repository: https://charts.example.com
    condition: absent.enabled
`,
			values: simpleValues,
		},
	}}

	root, err := newTestInspector(t, sim, false).Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}

	rendered := strings.Join(flatten(t, root, tree.Options{}), "\n")
	if !strings.Contains(rendered, "declared, not vendored") {
		t.Errorf("expected the dependency to be marked absent:\n%s", rendered)
	}
	if !strings.Contains(rendered, "enabled by absent.enabled") {
		t.Errorf("expected the condition to be reported:\n%s", rendered)
	}
}

func TestInspectorAppliesRenderedTags(t *testing.T) {
	// Inspection should report the tag the chart deploys, as mirroring does.
	sim := &helmSim{
		t: t,
		charts: map[string]chartFixture{
			"appchart": {
				chartYAML: simpleChartYAML,
				values:    "image:\n  repository: registry.k8s.io/ksm\n  tag: \"\"\n",
			},
		},
		rendered: `apiVersion: v1
kind: Pod
spec:
  containers:
    - name: c
      image: registry.k8s.io/ksm:v2.10.1
`,
	}

	root, err := newTestInspector(t, sim, true).Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com",
	})
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}

	rendered := strings.Join(flatten(t, root, tree.Options{}), "\n")
	if !strings.Contains(rendered, "registry.k8s.io/ksm:v2.10.1") {
		t.Errorf("expected the rendered tag, got:\n%s", rendered)
	}
}

func TestInspectorNothingIsPushedOrPackaged(t *testing.T) {
	// Inspection is read-only; it must not publish or package anything.
	sim := &helmSim{t: t, charts: dependentCharts()}
	fake := &runner.Fake{Handler: sim.handle}

	i, err := NewInspector(InspectOptions{WorkDir: t.TempDir(), Runner: fake, WithImages: true})
	if err != nil {
		t.Fatalf("NewInspector failed: %v", err)
	}
	if _, err := i.Tree(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("Tree failed: %v", err)
	}

	for _, call := range fake.CallsTo("helm") {
		switch call.Args[0] {
		case "push", "package", "dependency":
			t.Errorf("inspection should not run %q", call.String())
		}
	}
}

func TestInspectorReportsAMissingChart(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{}}

	_, err := newTestInspector(t, sim, false).Tree(context.Background(), ChartSpec{
		Name: "missing", Repository: "https://charts.example.com",
	})
	if err == nil || !strings.Contains(err.Error(), "could not download chart missing") {
		t.Errorf("expected a download failure, got %v", err)
	}
}

func TestNewInspectorRequiresAWorkDir(t *testing.T) {
	if _, err := NewInspector(InspectOptions{}); err == nil {
		t.Error("expected an error without a work directory")
	}
}
