package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
	"github.com/sirupsen/logrus"
)

// TestMain silences progress logging, which would otherwise bury the test
// output of every package under the logs of the code being exercised.
func TestMain(m *testing.M) {
	logrus.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// fakeMirrorer records the images it was asked to mirror and maps each onto a
// target registry the way the real mirrorer does.
type fakeMirrorer struct {
	targetRegistry string
	mirrored       []string
}

func (f *fakeMirrorer) MirrorRefs(ctx context.Context, refs []*image.ImageReference) (map[string]string, error) {
	targets := make(map[string]string, len(refs))
	for _, ref := range refs {
		f.mirrored = append(f.mirrored, ref.String())
		targets[ref.String()] = ref.ToTarget(f.targetRegistry)
	}
	return targets, nil
}

// chartFixture is a chart the simulated helm produces when asked to pull.
type chartFixture struct {
	chartYAML string
	values    string
	// subcharts are vendored under charts/, keyed by directory name.
	subcharts map[string]chartFixture
}

// helmSim simulates the helm commands the manager runs, creating on disk what a
// real pull would produce so the manager's file handling is exercised for real.
type helmSim struct {
	t *testing.T
	// charts is keyed by chart name.
	charts map[string]chartFixture
	// rendered is the manifest output `helm template` returns.
	rendered string
	// failDependencyUpdate makes `helm dependency update` fail, as it would
	// without access to the target registry.
	failDependencyUpdate bool
	// beforeReturn adjusts a freshly pulled chart directory, for fixtures that
	// are easier to build on disk than to describe declaratively.
	beforeReturn func(chartDir string) error
}

func (h *helmSim) handle(name string, args []string) ([]byte, error) {
	if name != "helm" {
		return nil, nil
	}

	switch {
	case args[0] == "pull":
		return nil, h.pull(args)
	case args[0] == "package":
		return nil, h.pkg(args)
	case args[0] == "template":
		return []byte(h.rendered), nil
	case args[0] == "dependency":
		if h.failDependencyUpdate {
			return nil, fmt.Errorf("failed to fetch dependencies")
		}
		return nil, nil
	case args[0] == "push":
		return nil, nil
	}
	return nil, nil
}

// pull writes the requested chart into the destination, as helm does.
func (h *helmSim) pull(args []string) error {
	chartName := h.requestedChart(args)
	dest := flagValue(args, "--destination")
	if dest == "" {
		return fmt.Errorf("pull without --destination")
	}

	fixture, ok := h.charts[chartName]
	if !ok {
		return fmt.Errorf("chart %q not found in repository", chartName)
	}

	chartDir := filepath.Join(dest, chartName)
	if err := writeChart(chartDir, fixture); err != nil {
		return err
	}
	if h.beforeReturn != nil {
		return h.beforeReturn(chartDir)
	}
	return nil
}

// makeTGZ packages a directory the way a vendored chart archive is stored, with
// every entry under a top-level directory named for the chart.
func makeTGZ(t *testing.T, dir, prefix string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.Join(prefix, rel)
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatalf("failed to build the archive: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// requestedChart extracts the chart name from either invocation form.
func (h *helmSim) requestedChart(args []string) string {
	ref := args[1]
	if strings.HasPrefix(ref, "oci://") {
		return ref[strings.LastIndex(ref, "/")+1:]
	}
	return ref
}

// pkg produces the archive helm package would write.
func (h *helmSim) pkg(args []string) error {
	chartDir := args[1]
	dest := flagValue(args, "--destination")

	meta, err := LoadMetadata(chartDir)
	if err != nil {
		return err
	}
	// helm refuses to package a chart whose declared dependencies are missing
	// from charts/, which is what keeps the vendored copies in place.
	for _, dep := range meta.Dependencies {
		if dep.Repository == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(chartDir, chartsDirName, dep.DirName())); err != nil {
			return fmt.Errorf("found in Chart.yaml, but missing in charts/ directory: %s", dep.Name)
		}
	}

	archive := filepath.Join(dest, fmt.Sprintf("%s-%s.tgz", meta.Name, meta.Version))
	return os.WriteFile(archive, []byte("archive"), 0o644)
}

func writeChart(dir string, fixture chartFixture) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, chartFileName), []byte(fixture.chartYAML), 0o644); err != nil {
		return err
	}
	if fixture.values != "" {
		if err := os.WriteFile(filepath.Join(dir, valuesFileName), []byte(fixture.values), 0o644); err != nil {
			return err
		}
	}
	for name, sub := range fixture.subcharts {
		if err := writeChart(filepath.Join(dir, chartsDirName, name), sub); err != nil {
			return err
		}
	}
	return nil
}

func flagValue(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func newTestManager(t *testing.T, sim *helmSim, opts Options) (*Manager, *runner.Fake, *fakeMirrorer) {
	t.Helper()

	fake := &runner.Fake{Handler: sim.handle}
	mirrorer := &fakeMirrorer{targetRegistry: "registry.internal/mirror"}

	if opts.WorkDir == "" {
		opts.WorkDir = t.TempDir()
	}
	opts.Runner = fake
	opts.ImageMirrorer = mirrorer

	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	return m, fake, mirrorer
}

const simpleChartYAML = `apiVersion: v2
name: appchart
version: 2.1.0
appVersion: "1.9"
`

const simpleValues = "image: quay.io/example/app:v1\n"

func TestPullArgsForOCIRepository(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, fake, _ := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name:       "appchart",
		Repository: "oci://quay.io/org/helm-charts",
		Version:    "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	pull := findCall(t, fake, "pull")
	// An OCI registry takes the chart as a path under the registry reference.
	if !strings.Contains(pull, "oci://quay.io/org/helm-charts/appchart") {
		t.Errorf("expected an OCI chart reference, got %q", pull)
	}
	if strings.Contains(pull, "--repo") {
		t.Errorf("--repo does not apply to OCI references: %q", pull)
	}
	for _, expected := range []string{"--version 2.1.0", "--untar", "--destination"} {
		if !strings.Contains(pull, expected) {
			t.Errorf("pull %q is missing %q", pull, expected)
		}
	}
}

func TestPullArgsForHTTPRepository(t *testing.T) {
	// Joining an HTTP repository URL and the chart name yields a 404; helm needs
	// the chart name with the repository passed separately.
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"prometheus": {chartYAML: "apiVersion: v2\nname: prometheus\nversion: 25.8.0\n", values: simpleValues},
	}}
	m, fake, _ := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name:       "prometheus",
		Repository: "https://prometheus-community.github.io/helm-charts",
		Version:    "25.8.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	pull := findCall(t, fake, "pull")
	if !strings.Contains(pull, "pull prometheus --repo https://prometheus-community.github.io/helm-charts") {
		t.Errorf("expected the chart name with --repo, got %q", pull)
	}
}

func TestPullOmitsVersionWhenNoneRequested(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, fake, _ := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name:       "appchart",
		Repository: "https://charts.example.com",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	if pull := findCall(t, fake, "pull"); strings.Contains(pull, "--version") {
		t.Errorf("expected no --version so helm selects the latest, got %q", pull)
	}
}

func TestMirrorChartRewritesValuesAndReportsResolvedMetadata(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, _, mirrorer := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	meta, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}
	if meta.Version != "2.1.0" {
		t.Errorf("Version = %q, want 2.1.0", meta.Version)
	}

	if len(mirrorer.mirrored) != 1 || mirrorer.mirrored[0] != "quay.io/example/app:v1" {
		t.Errorf("mirrored = %v, want [quay.io/example/app:v1]", mirrorer.mirrored)
	}

	values := readValues(t, m, "appchart")
	if !strings.Contains(values, "image: registry.internal/mirror/app:v1") {
		t.Errorf("values were not repointed:\n%s", values)
	}
}

func TestMirrorChartResolvesEmptyTagFromAppVersion(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {
			chartYAML: simpleChartYAML,
			values:    "image:\n  repository: quay.io/example/app\n  tag: \"\"\n",
		},
	}}
	m, _, mirrorer := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	// appVersion is "1.9" in the fixture.
	if len(mirrorer.mirrored) != 1 || !strings.HasSuffix(mirrorer.mirrored[0], ":1.9") {
		t.Errorf("mirrored = %v, want the appVersion as the tag", mirrorer.mirrored)
	}
}

func TestMirrorChartPrefersRenderedTags(t *testing.T) {
	// The chart declares 2.10.1 but its template deploys v2.10.1.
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
	m, _, mirrorer := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	if len(mirrorer.mirrored) != 1 || mirrorer.mirrored[0] != "registry.k8s.io/ksm:v2.10.1" {
		t.Errorf("mirrored = %v, want the rendered tag v2.10.1", mirrorer.mirrored)
	}
}

// dependentCharts is a parent with one vendored subchart, each with an image.
func dependentCharts() map[string]chartFixture {
	return map[string]chartFixture{
		"appchart": {
			chartYAML: `apiVersion: v2
name: appchart
version: 2.1.0
description: keep me
dependencies:
  - name: libchart
    version: "1.0.*"
    repository: https://charts.example.com
    condition: libchart.enabled
`,
			values: "image: quay.io/example/app:v1\n",
			subcharts: map[string]chartFixture{
				"libchart": {
					chartYAML: "apiVersion: v2\nname: libchart\nversion: 1.0.0\n",
					values:    "image: quay.io/example/lib:v2\n",
				},
			},
		},
		"libchart": {
			chartYAML: "apiVersion: v2\nname: libchart\nversion: 1.0.0\n",
			values:    "image: quay.io/example/lib:v2\n",
		},
	}
}

func TestBundledModeRewritesVendoredSubchartsAndPublishesOnlyTheParent(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, fake, mirrorer := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeBundled,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	// Both the parent's and the subchart's images are mirrored.
	assertMirrored(t, mirrorer, "quay.io/example/app:v1", "quay.io/example/lib:v2")

	// Only one chart is published: the self-contained parent.
	pushes := callsContaining(fake, "push")
	if len(pushes) != 1 || !strings.Contains(pushes[0], "appchart-2.1.0.tgz") {
		t.Errorf("expected only the parent to be pushed, got %v", pushes)
	}

	// The dependency is not fetched separately; it is already vendored.
	if pulls := callsContaining(fake, "pull"); len(pulls) != 1 {
		t.Errorf("expected a single pull, got %v", pulls)
	}

	// The subchart's own values are repointed, since vendored copies win at
	// install time.
	sub := readFile(t, filepath.Join(chartDirOf(t, m, "appchart"), chartsDirName, "libchart", valuesFileName))
	if !strings.Contains(sub, "registry.internal/mirror/lib:v2") {
		t.Errorf("subchart values were not repointed:\n%s", sub)
	}

	// Chart.yaml is left alone in bundled mode.
	chartYAML := readFile(t, filepath.Join(chartDirOf(t, m, "appchart"), chartFileName))
	if !strings.Contains(chartYAML, "repository: https://charts.example.com") {
		t.Errorf("bundled mode should not repoint Chart.yaml:\n%s", chartYAML)
	}
}

func TestRecursiveModePublishesDependenciesAndRepointsChartYAML(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	// Both charts are published, the dependency before the parent that needs it.
	pushes := callsContaining(fake, "push")
	if len(pushes) != 2 {
		t.Fatalf("expected 2 pushes, got %v", pushes)
	}
	if !strings.Contains(pushes[0], "libchart-1.0.0.tgz") {
		t.Errorf("the dependency should be pushed first, got %v", pushes)
	}
	if !strings.Contains(pushes[1], "appchart-2.1.0.tgz") {
		t.Errorf("the parent should be pushed last, got %v", pushes)
	}

	chartYAML := readFile(t, filepath.Join(chartDirOf(t, m, "appchart"), chartFileName))
	if !strings.Contains(chartYAML, "repository: oci://registry.internal/charts") {
		t.Errorf("Chart.yaml was not repointed:\n%s", chartYAML)
	}
	// The declared range is pinned to the version actually mirrored.
	if !strings.Contains(chartYAML, `version: "1.0.0"`) {
		t.Errorf("expected the resolved version to be pinned:\n%s", chartYAML)
	}
	// Unrelated fields survive.
	if !strings.Contains(chartYAML, "description: keep me") ||
		!strings.Contains(chartYAML, "condition: libchart.enabled") {
		t.Errorf("Chart.yaml lost fields:\n%s", chartYAML)
	}
}

func TestRecursiveModeKeepsVendoredCopiesWhenTheRefreshFails(t *testing.T) {
	// Without access to the target registry the dependencies cannot be
	// refetched, so the rewritten vendored copies must stay and the chart must
	// still package.
	sim := &helmSim{t: t, charts: dependentCharts(), failDependencyUpdate: true}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart should tolerate a failed refresh: %v", err)
	}

	if _, err := os.Stat(filepath.Join(chartDirOf(t, m, "appchart"), chartsDirName, "libchart")); err != nil {
		t.Errorf("the vendored dependency should be kept: %v", err)
	}
	if len(callsContaining(fake, "push")) != 2 {
		t.Errorf("both charts should still be published: %v", fake.Commands())
	}
}

func TestRecursiveModeRequiresAChartRegistry(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, _, _ := newTestManager(t, sim, Options{DependencyMode: DependencyModeRecursive})

	_, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com",
	})
	if err == nil || !strings.Contains(err.Error(), "chart registry") {
		t.Errorf("expected an error about the chart registry, got %v", err)
	}
}

func TestRecursiveModeBreaksDependencyCycles(t *testing.T) {
	// two charts depending on each other
	cyclic := map[string]chartFixture{
		"a": {
			chartYAML: `apiVersion: v2
name: a
version: 1.0.0
dependencies:
  - name: b
    version: 1.0.0
    repository: https://charts.example.com
`,
			subcharts: map[string]chartFixture{
				"b": {chartYAML: "apiVersion: v2\nname: b\nversion: 1.0.0\n"},
			},
		},
		"b": {
			chartYAML: `apiVersion: v2
name: b
version: 1.0.0
dependencies:
  - name: a
    version: 1.0.0
    repository: https://charts.example.com
`,
			subcharts: map[string]chartFixture{
				"a": {chartYAML: "apiVersion: v2\nname: a\nversion: 1.0.0\n"},
			},
		},
	}

	sim := &helmSim{t: t, charts: cyclic}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "a", Repository: "https://charts.example.com", Version: "1.0.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	// Each chart is pulled once; revisiting is what would recurse forever.
	if pulls := callsContaining(fake, "pull"); len(pulls) != 2 {
		t.Errorf("expected 2 pulls, got %v", pulls)
	}
}

func TestMaxDepthCapsRecursion(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, _, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
		MaxDepth:       1,
	})

	// Depth 0 is the parent, depth 1 the dependency, so depth 2 would exceed it.
	// One level of dependencies is still allowed.
	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed at the allowed depth: %v", err)
	}
}

func TestDryRunPackagesButDoesNotPush(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry: "oci://registry.internal/charts",
		DryRun:        true,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	if len(callsContaining(fake, "push")) != 0 {
		t.Errorf("dry run must not push: %v", fake.Commands())
	}
	// Everything short of publishing still runs, so the output is inspectable.
	if len(callsContaining(fake, "package")) != 1 {
		t.Errorf("dry run should still package: %v", fake.Commands())
	}
	if _, err := os.Stat(filepath.Join(m.PackageDir(), "appchart-2.1.0.tgz")); err != nil {
		t.Errorf("expected the packaged chart on disk: %v", err)
	}
}

func TestPushRejectsNonOCIChartRegistry(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, _, _ := newTestManager(t, sim, Options{ChartRegistry: "https://charts.example.com"})

	_, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	})
	if err == nil || !strings.Contains(err.Error(), "OCI") {
		t.Errorf("expected an error about OCI registries, got %v", err)
	}
}

func TestRegistryPolicyFlagsAreAppliedToPush(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry: "oci://registry.internal:5000/charts",
		Policy:        registry.NewPolicy([]string{"registry.internal:5000"}, nil),
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	push := callsContaining(fake, "push")[0]
	if !strings.Contains(push, "--plain-http") {
		t.Errorf("expected --plain-http on the push, got %q", push)
	}
	// The public source repository keeps its default transport.
	if pull := findCall(t, fake, "pull"); strings.Contains(pull, "--plain-http") {
		t.Errorf("the HTTPS source should not get --plain-http: %q", pull)
	}
}

func TestVendoredArchivesAreExpandedBeforeRewriting(t *testing.T) {
	// Dependencies are sometimes vendored as .tgz rather than directories.
	workDir := t.TempDir()
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, _, mirrorer := newTestManager(t, sim, Options{
		WorkDir:       workDir,
		ChartRegistry: "oci://registry.internal/charts",
	})

	// Build a chart whose subchart is an archive.
	subDir := filepath.Join(t.TempDir(), "libchart")
	if err := writeChart(subDir, chartFixture{
		chartYAML: "apiVersion: v2\nname: libchart\nversion: 1.0.0\n",
		values:    "image: quay.io/example/lib:v2\n",
	}); err != nil {
		t.Fatal(err)
	}
	archive := makeTGZ(t, subDir, "libchart")

	sim.charts["appchart"] = chartFixture{chartYAML: simpleChartYAML, values: simpleValues}
	sim.beforeReturn = func(chartDir string) error {
		chartsDir := filepath.Join(chartDir, chartsDirName)
		if err := os.MkdirAll(chartsDir, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(chartsDir, "libchart-1.0.0.tgz"), archive, 0o644)
	}

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	assertMirrored(t, mirrorer, "quay.io/example/app:v1", "quay.io/example/lib:v2")

	// The archive is replaced by its expanded directory so the subchart is not
	// embedded twice.
	chartsDir := filepath.Join(chartDirOf(t, m, "appchart"), chartsDirName)
	if _, err := os.Stat(filepath.Join(chartsDir, "libchart-1.0.0.tgz")); !os.IsNotExist(err) {
		t.Error("expected the vendored archive to be removed after expansion")
	}
	if _, err := os.Stat(filepath.Join(chartsDir, "libchart", valuesFileName)); err != nil {
		t.Errorf("expected the expanded subchart: %v", err)
	}
}

func TestChartWithoutValuesIsNotAnError(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML},
	}}
	m, _, mirrorer := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("a chart without values.yaml should mirror cleanly: %v", err)
	}
	if len(mirrorer.mirrored) != 0 {
		t.Errorf("expected no images, got %v", mirrorer.mirrored)
	}
}

func TestPullFailureIsReported(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{}}
	m, _, _ := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})

	_, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "missing", Repository: "https://charts.example.com", Version: "1.0.0",
	})
	// The message says what could not be done and why, not which command ran.
	if err == nil || !strings.Contains(err.Error(), "could not download chart missing:1.0.0") {
		t.Errorf("expected a download failure naming the chart, got %v", err)
	}
}

func TestNewManagerValidatesOptions(t *testing.T) {
	if _, err := NewManager(Options{ImageMirrorer: &fakeMirrorer{}}); err == nil {
		t.Error("expected an error without a work directory")
	}
	if _, err := NewManager(Options{WorkDir: t.TempDir()}); err == nil {
		t.Error("expected an error without an image mirrorer")
	}
	if _, err := NewManager(Options{
		WorkDir:        t.TempDir(),
		ImageMirrorer:  &fakeMirrorer{},
		DependencyMode: "sideways",
	}); err == nil {
		t.Error("expected an error for an unknown dependency mode")
	}
}

func TestParseDependencyMode(t *testing.T) {
	for _, tt := range []struct {
		input   string
		want    DependencyMode
		wantErr bool
	}{
		{"", DependencyModeBundled, false},
		{"bundled", DependencyModeBundled, false},
		{"RECURSIVE", DependencyModeRecursive, false},
		{" recursive ", DependencyModeRecursive, false},
		{"flat", "", true},
	} {
		got, err := ParseDependencyMode(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseDependencyMode(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			continue
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("ParseDependencyMode(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// --- helpers ---

func findCall(t *testing.T, fake *runner.Fake, verb string) string {
	t.Helper()
	calls := callsContaining(fake, verb)
	if len(calls) == 0 {
		t.Fatalf("no %q call was made, got %v", verb, fake.Commands())
	}
	return calls[0]
}

func callsContaining(fake *runner.Fake, verb string) []string {
	var matching []string
	for _, call := range fake.CallsTo("helm") {
		if len(call.Args) > 0 && call.Args[0] == verb {
			matching = append(matching, call.String())
		}
	}
	return matching
}

// chartDirOf returns where the manager expanded a chart.
func chartDirOf(t *testing.T, m *Manager, name string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(m.chartsDir, "*", name))
	if err != nil || len(matches) == 0 {
		t.Fatalf("could not locate the expanded chart %s (%v)", name, err)
	}
	return matches[0]
}

func readValues(t *testing.T, m *Manager, name string) string {
	t.Helper()
	return readFile(t, filepath.Join(chartDirOf(t, m, name), valuesFileName))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	return string(data)
}

func assertMirrored(t *testing.T, mirrorer *fakeMirrorer, want ...string) {
	t.Helper()
	seen := make(map[string]bool)
	for _, img := range mirrorer.mirrored {
		seen[img] = true
	}
	for _, img := range want {
		if !seen[img] {
			t.Errorf("expected %s to be mirrored, got %v", img, mirrorer.mirrored)
		}
	}
}

func TestFailedChartIsNotCachedAsSuccessful(t *testing.T) {
	// A chart is recorded as done only once it has been published. Were it
	// recorded before its images were mirrored, a later chart depending on it
	// would skip it and repoint at a chart that was never pushed.
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, fake, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
	})

	// Fail every image in the dependency.
	m.imageMirrorer = &failingMirrorer{failFor: "quay.io/example/lib:v2"}

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "libchart", Repository: "https://charts.example.com", Version: "1.0.0",
	}); err == nil {
		t.Fatal("expected the chart to fail")
	}

	if _, cached := m.processed[specKey(ChartSpec{
		Name: "libchart", Repository: "https://charts.example.com", Version: "1.0.0",
	})]; cached {
		t.Error("a failed chart must not be recorded as successfully mirrored")
	}
	if len(m.inFlight) != 0 {
		t.Errorf("in-flight bookkeeping leaked: %v", m.inFlight)
	}
	if len(callsContaining(fake, "push")) != 0 {
		t.Errorf("nothing should be published when images fail: %v", fake.Commands())
	}

	// A retry re-attempts the chart rather than reporting the cached failure.
	m.imageMirrorer = &fakeMirrorer{targetRegistry: "registry.internal/mirror"}
	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "libchart", Repository: "https://charts.example.com", Version: "1.0.0",
	}); err != nil {
		t.Fatalf("the chart should be attempted again, got %v", err)
	}
	if len(callsContaining(fake, "push")) != 1 {
		t.Errorf("expected the retry to publish, got %v", fake.Commands())
	}
}

// failingMirrorer fails one named image and mirrors the rest.
type failingMirrorer struct {
	failFor string
}

func (f *failingMirrorer) MirrorRefs(ctx context.Context, refs []*image.ImageReference) (map[string]string, error) {
	targets := make(map[string]string, len(refs))
	var failed bool
	for _, ref := range refs {
		if ref.String() == f.failFor {
			failed = true
			continue
		}
		targets[ref.String()] = ref.ToTarget("registry.internal/mirror")
	}
	if failed {
		return targets, fmt.Errorf("failed to mirror 1 of %d image(s): image %s: manifest unknown", len(refs), f.failFor)
	}
	return targets, nil
}

func TestTreeRecordsWhatWasMirrored(t *testing.T) {
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, _, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeBundled,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	trees := m.Trees()
	if len(trees) != 1 {
		t.Fatalf("expected 1 tree, got %d", len(trees))
	}

	var b strings.Builder
	if err := tree.Render(&b, trees, tree.Options{}); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	rendered := b.String()

	for _, want := range []string{
		// The requested chart, published, with where it went.
		"[chart] appchart 2.1.0 → oci://registry.internal/charts (mirrored)",
		// Its vendored dependency, which travels inside it. An image follows it,
		// so it is drawn as a tee rather than an elbow.
		"├── [chart] libchart 1.0.0 (bundled into parent)",
		// An image of each, with where it was copied to.
		"quay.io/example/app:v1 → registry.internal/mirror/app:v1",
		"quay.io/example/lib:v2 → registry.internal/mirror/lib:v2",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("tree is missing %q:\n%s", want, rendered)
		}
	}
}

func TestTreeRecordsAFailedChartAndItsFailedImage(t *testing.T) {
	// A chart that fails still appears, with the part of its tree that was built
	// before it did, so the summary shows which image is missing.
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, _, _ := newTestManager(t, sim, Options{ChartRegistry: "oci://registry.internal/charts"})
	m.imageMirrorer = &failingMirrorer{failFor: "quay.io/example/app:v1"}

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err == nil {
		t.Fatal("expected the chart to fail")
	}

	var b strings.Builder
	if err := tree.Render(&b, m.Trees(), tree.Options{}); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	rendered := b.String()

	if !strings.Contains(rendered, "quay.io/example/app:v1 (failed)") {
		t.Errorf("the failed image should be marked:\n%s", rendered)
	}
	if !strings.Contains(rendered, "[chart] appchart 2.1.0 (failed:") {
		t.Errorf("the chart should be marked failed:\n%s", rendered)
	}
	if counts := tree.Tally(m.Trees()); counts.FailedCharts != 1 || counts.FailedImages != 1 {
		t.Errorf("failures = %d charts, %d images; want one of each",
			counts.FailedCharts, counts.FailedImages)
	}
}

func TestTreeRecordsDependenciesPublishedSeparately(t *testing.T) {
	// In recursive mode a dependency is published in its own right, so it is not
	// reported as bundled, and it appears once rather than twice.
	sim := &helmSim{t: t, charts: dependentCharts()}
	m, _, _ := newTestManager(t, sim, Options{
		ChartRegistry:  "oci://registry.internal/charts",
		DependencyMode: DependencyModeRecursive,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	var b strings.Builder
	if err := tree.Render(&b, m.Trees(), tree.Options{}); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	rendered := b.String()

	if strings.Contains(rendered, "libchart 1.0.0 (bundled into parent)") {
		t.Errorf("a separately published dependency should not read as bundled:\n%s", rendered)
	}
	if got := strings.Count(rendered, "[chart] libchart"); got != 1 {
		t.Errorf("libchart should appear once, got %d:\n%s", got, rendered)
	}
	if !strings.Contains(rendered, "[chart] libchart 1.0.0 → oci://registry.internal/charts (mirrored)") {
		t.Errorf("the dependency should report where it was published:\n%s", rendered)
	}
}

func TestTreeMarksDryRunAsPlanned(t *testing.T) {
	sim := &helmSim{t: t, charts: map[string]chartFixture{
		"appchart": {chartYAML: simpleChartYAML, values: simpleValues},
	}}
	m, _, _ := newTestManager(t, sim, Options{
		ChartRegistry: "oci://registry.internal/charts",
		DryRun:        true,
	})

	if _, err := m.MirrorChart(context.Background(), ChartSpec{
		Name: "appchart", Repository: "https://charts.example.com", Version: "2.1.0",
	}); err != nil {
		t.Fatalf("MirrorChart failed: %v", err)
	}

	var b strings.Builder
	if err := tree.Render(&b, m.Trees(), tree.Options{}); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if !strings.Contains(b.String(), "(would mirror)") {
		t.Errorf("a dry run should be reported as planned:\n%s", b.String())
	}
}
