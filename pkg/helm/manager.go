package helm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/diag"
	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
	"github.com/sirupsen/logrus"
)

// DependencyMode selects how a chart's dependencies are mirrored.
type DependencyMode string

const (
	// DependencyModeBundled publishes one self-contained chart: every dependency
	// stays vendored under charts/ with its images rewritten in place.
	DependencyModeBundled DependencyMode = "bundled"

	// DependencyModeRecursive publishes each dependency to the chart registry as
	// a chart in its own right and repoints the parent's Chart.yaml at it.
	DependencyModeRecursive DependencyMode = "recursive"
)

// ParseDependencyMode converts a flag value into a DependencyMode.
func ParseDependencyMode(value string) (DependencyMode, error) {
	switch DependencyMode(strings.ToLower(strings.TrimSpace(value))) {
	case "", DependencyModeBundled:
		return DependencyModeBundled, nil
	case DependencyModeRecursive:
		return DependencyModeRecursive, nil
	default:
		return "", fmt.Errorf("unknown dependency mode %q (want %q or %q)",
			value, DependencyModeBundled, DependencyModeRecursive)
	}
}

// ImageMirrorer mirrors container images and reports where each landed.
type ImageMirrorer interface {
	// MirrorRefs mirrors every reference and returns a map from source
	// reference (ImageReference.String) to the full target reference.
	MirrorRefs(ctx context.Context, refs []*image.ImageReference) (map[string]string, error)
}

// ChartSpec identifies a chart to mirror. Version may be an exact version or a
// semver range, as Helm accepts in either position.
type ChartSpec struct {
	Name       string
	Repository string
	Version    string
}

func (s ChartSpec) String() string {
	if s.Version == "" {
		return s.Name
	}
	return s.Name + ":" + s.Version
}

// Options configures a Manager.
type Options struct {
	// WorkDir is where charts are expanded and packaged.
	WorkDir string
	// Runner executes helm. Defaults to running real subprocesses.
	Runner runner.Runner
	// ImageMirrorer mirrors the images found in each chart.
	ImageMirrorer ImageMirrorer
	// ChartRegistry is the OCI registry packaged charts are pushed to.
	ChartRegistry string
	// DryRun performs every step except pushing.
	DryRun bool
	// DependencyMode selects bundled or recursive dependency handling.
	DependencyMode DependencyMode
	// MaxDepth optionally caps dependency recursion. Zero means unlimited,
	// which is safe because already-processed charts are not revisited.
	MaxDepth int
	// Policy carries per-registry transport settings.
	Policy registry.Policy
	// RenderValues are values supplied so charts that need them will render,
	// which is how image tags are confirmed.
	RenderValues RenderValues
}

// Manager mirrors Helm charts, the images they reference, and their
// dependencies.
type Manager struct {
	runner        runner.Runner
	imageMirrorer ImageMirrorer
	chartRegistry string
	chartsDir     string
	packageDir    string
	dryRun        bool
	depMode       DependencyMode
	maxDepth      int
	policy        registry.Policy
	renderValues  RenderValues

	// processed maps a chart identity to the metadata of a chart mirrored
	// successfully, so the work is not repeated. A chart that fails is absent, so
	// a later chart depending on it does not mistake it for done.
	processed map[string]*Metadata
	// inFlight holds charts currently being processed. Reaching one again means
	// the dependency graph has a cycle.
	inFlight map[string]*Metadata
	puller   *puller
	// roots holds one tree per requested chart, recording what was mirrored.
	// A chart that fails keeps the part of its tree built before it did.
	roots []*tree.Node
}

// NewManager creates a Helm chart manager.
func NewManager(opts Options) (*Manager, error) {
	if opts.WorkDir == "" {
		return nil, errors.New("work directory is required")
	}
	if opts.ImageMirrorer == nil {
		return nil, errors.New("image mirrorer is required")
	}

	mode, err := ParseDependencyMode(string(opts.DependencyMode))
	if err != nil {
		return nil, err
	}

	cmdRunner := opts.Runner
	if cmdRunner == nil {
		cmdRunner = runner.Exec{}
	}

	m := &Manager{
		runner:        cmdRunner,
		imageMirrorer: opts.ImageMirrorer,
		chartRegistry: opts.ChartRegistry,
		chartsDir:     filepath.Join(opts.WorkDir, "charts"),
		packageDir:    filepath.Join(opts.WorkDir, "packages"),
		dryRun:        opts.DryRun,
		depMode:       mode,
		maxDepth:      opts.MaxDepth,
		policy:        opts.Policy,
		renderValues:  opts.RenderValues,
		processed:     make(map[string]*Metadata),
		inFlight:      make(map[string]*Metadata),
	}
	m.puller = newPuller(cmdRunner, m.chartsDir, opts.Policy)

	for _, dir := range []string{m.chartsDir, m.packageDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}
	return m, nil
}

// PackageDir is where packaged charts are written.
func (m *Manager) PackageDir() string { return m.packageDir }

// Trees returns one tree per requested chart, describing the charts and images
// the run touched, in the order the charts were requested.
func (m *Manager) Trees() []*tree.Node {
	for _, root := range m.roots {
		root.SortChildren()
	}
	return m.roots
}

// MirrorChart mirrors a chart together with its images and dependencies, then
// packages and publishes it. It returns the chart's resolved metadata.
func (m *Manager) MirrorChart(ctx context.Context, spec ChartSpec) (*Metadata, error) {
	// A placeholder stands in until the chart's real name and version are known,
	// so a chart that fails before that still appears in the summary.
	root := tree.Chart(spec.Name, spec.Version)
	m.roots = append(m.roots, root)

	meta, err := m.mirrorChart(ctx, spec, 0, root)
	if err != nil {
		root.Failed(firstLineOf(err))
	}
	return meta, err
}

// firstLineOf reduces an error to its opening line, which is the summary; the
// lines beneath it list individual images and are already in the tree.
func firstLineOf(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return strings.TrimSuffix(strings.TrimSpace(line), ":")
}

func (m *Manager) mirrorChart(ctx context.Context, spec ChartSpec, depth int, node *tree.Node) (*Metadata, error) {
	if m.maxDepth > 0 && depth > m.maxDepth {
		return nil, fmt.Errorf("dependency depth limit %d exceeded at %s", m.maxDepth, spec)
	}

	key := specKey(spec)

	// A chart already mirrored needs no second pass.
	if meta, ok := m.processed[key]; ok {
		logrus.Debugf("chart %s already mirrored, reusing result", spec)
		node.Name, node.Version = meta.Name, meta.Version
		node.With(tree.StatusRevisited, "")
		return meta, nil
	}
	// Reaching a chart that is still being processed means the dependency graph
	// has a cycle. Its metadata is already known, so return that rather than
	// descending again forever.
	if meta, ok := m.inFlight[key]; ok {
		logrus.Warnf("dependency cycle reached %s again, not descending further", spec)
		node.With(tree.StatusRevisited, "")
		node.Note = "dependency cycle"
		return meta, nil
	}

	chartDir, err := m.puller.pull(ctx, spec)
	if err != nil {
		return nil, err
	}

	meta, err := LoadMetadata(chartDir)
	if err != nil {
		return nil, err
	}
	// Recorded before descending so a cycle back to this chart terminates, and
	// cleared afterwards so only a successful chart ends up in processed.
	m.inFlight[key] = meta
	defer delete(m.inFlight, key)

	// The requested version may be a range, so the node takes the resolved one.
	node.Name, node.Version = meta.Name, meta.Version

	logrus.Infof("Mirroring chart %s:%s", meta.Name, meta.Version)

	// Rendered before anything is rewritten, this is the authoritative view of
	// which images the chart deploys, including tags its templates construct.
	// One render at the top covers the vendored subcharts too.
	rendered := renderedImages(ctx, m.runner, chartDir, m.renderValues)

	if err := m.mirrorChartImages(ctx, chartDir, meta, rendered, node); err != nil {
		return nil, err
	}

	// Vendored subcharts carry their own images, and they take precedence over
	// Chart.yaml at install time, so their values are rewritten in both modes.
	if err := m.mirrorVendoredSubcharts(ctx, chartDir, rendered, node); err != nil {
		return nil, err
	}

	if m.depMode == DependencyModeRecursive {
		if err := m.publishDependencies(ctx, chartDir, meta, depth, node); err != nil {
			return nil, err
		}
	}

	packagePath, err := m.packageChart(ctx, chartDir, meta)
	if err != nil {
		return nil, err
	}
	if err := m.pushChart(ctx, packagePath, meta); err != nil {
		return nil, err
	}

	m.processed[key] = meta

	status, target := tree.StatusMirrored, m.chartRegistry
	if m.dryRun {
		status = tree.StatusPlanned
	}
	if m.chartRegistry == "" {
		status, target = tree.StatusBundled, ""
	}
	node.With(status, target)

	return meta, nil
}

// specKey identifies a chart request for cycle detection.
func specKey(spec ChartSpec) string {
	return spec.Repository + "|" + spec.Name + "|" + spec.Version
}

// mirrorChartImages mirrors the images declared in a chart's values.yaml and
// repoints the file at the mirrored copies.
func (m *Manager) mirrorChartImages(ctx context.Context, chartDir string, meta *Metadata, rendered map[string][]string, node *tree.Node) error {
	valuesPath := filepath.Join(chartDir, valuesFileName)

	content, err := os.ReadFile(valuesPath)
	if err != nil {
		if os.IsNotExist(err) {
			// A chart without values.yaml declares no images to mirror.
			logrus.Debugf("chart %s has no %s", meta.Name, valuesFileName)
			return nil
		}
		return fmt.Errorf("failed to read %s: %w", valuesPath, err)
	}

	// appVersion resolves declarations that leave the tag empty.
	values, err := image.ParseValues(string(content), meta.AppVersion)
	if err != nil {
		return err
	}

	// Correct any tag that values.yaml alone gets wrong.
	for _, correction := range values.ReconcileWithRendered(rendered) {
		logrus.Debugf("  corrected %s", correction)
	}

	refs := values.Refs()
	if len(refs) == 0 {
		logrus.Infof("No images found in chart %s", meta.Name)
		return nil
	}

	for _, site := range values.Sites() {
		logrus.Debugf("  %s -> %s", site.Path, site.Ref.String())
	}
	logrus.Infof("Found %d image(s) in chart %s", len(refs), meta.Name)

	targets, err := m.imageMirrorer.MirrorRefs(ctx, refs)

	// The tree is recorded whether or not every copy succeeded, so the summary
	// shows which images are missing rather than only that some are.
	for _, ref := range refs {
		image := node.Add(tree.Image(ref.String()))
		if target, ok := targets[ref.String()]; ok {
			status := tree.StatusMirrored
			if m.dryRun {
				status = tree.StatusPlanned
			}
			image.With(status, target)
			continue
		}
		image.Failed("")
	}

	if err != nil {
		return err
	}

	updated, err := values.Rewrite(targets)
	if err != nil {
		return fmt.Errorf("failed to rewrite %s: %w", valuesPath, err)
	}
	if updated == string(content) {
		return nil
	}
	if err := os.WriteFile(valuesPath, []byte(updated), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", valuesPath, err)
	}
	return nil
}

// mirrorVendoredSubcharts rewrites the images of every subchart vendored under
// charts/, recursing into nested subcharts.
func (m *Manager) mirrorVendoredSubcharts(ctx context.Context, chartDir string, rendered map[string][]string, node *tree.Node) error {
	chartsDir := filepath.Join(chartDir, chartsDirName)

	if err := expandVendoredArchives(chartsDir); err != nil {
		return fmt.Errorf("failed to expand vendored dependencies: %w", err)
	}

	dirs, err := subchartDirs(chartsDir)
	if err != nil {
		return err
	}

	for _, dir := range dirs {
		meta, err := LoadMetadata(dir)
		if err != nil {
			return err
		}

		// A vendored subchart travels inside its parent, so it is not published
		// in its own right unless recursive mode also mirrors it separately.
		child := node.Add(tree.Chart(meta.Name, meta.Version).With(tree.StatusBundled, ""))

		if err := m.mirrorChartImages(ctx, dir, meta, rendered, child); err != nil {
			return fmt.Errorf("in its subchart %s, %w", meta.Name, err)
		}
		if err := m.mirrorVendoredSubcharts(ctx, dir, rendered, child); err != nil {
			return err
		}
	}
	return nil
}

// publishDependencies mirrors each declared dependency as a chart in its own
// right and repoints Chart.yaml at the target registry.
//
// Once the parent points at mirrored dependencies, its vendored copies are
// refreshed from the target registry so the packaged chart and its Chart.yaml
// agree. When that refresh is not possible — in dry-run, or without registry
// access — the existing vendored copies are kept: their images have already been
// rewritten, so the chart remains correct, it merely stays self-contained.
func (m *Manager) publishDependencies(ctx context.Context, chartDir string, meta *Metadata, depth int, node *tree.Node) error {
	if len(meta.Dependencies) == 0 {
		return nil
	}
	if m.chartRegistry == "" {
		return errors.New("recursive dependency mode requires a chart registry")
	}

	logrus.Infof("Mirroring %d dependencies of %s as separate charts", len(meta.Dependencies), meta.Name)

	updates := make(map[int]DependencyUpdate)
	for i, dep := range meta.Dependencies {
		if dep.Repository == "" {
			// Nothing to fetch or repoint; it is vendored and already rewritten.
			logrus.Warnf("dependency %s of %s declares no repository, leaving it vendored", dep.Name, meta.Name)
			continue
		}
		if strings.HasPrefix(dep.Repository, "file://") {
			logrus.Warnf("dependency %s of %s is a local path, leaving it vendored", dep.Name, meta.Name)
			continue
		}

		// Recursive mode publishes the dependency in its own right, so it is
		// recorded as a chart of its own rather than as vendored.
		depNode := publishedNode(node, dep.Name)

		depMeta, err := m.mirrorChart(ctx, ChartSpec{
			Name:       dep.Name,
			Repository: dep.Repository,
			Version:    dep.Version,
		}, depth+1, depNode)
		if err != nil {
			depNode.Failed(firstLineOf(err))
			return fmt.Errorf("dependency %s: %w", dep.Name, err)
		}

		// The declared version may be a range; pin the version actually mirrored.
		updates[i] = DependencyUpdate{
			Repository: m.chartRegistry,
			Version:    depMeta.Version,
		}
	}

	if len(updates) == 0 {
		return nil
	}

	if err := m.repointChartYAML(chartDir, updates); err != nil {
		return err
	}

	m.refreshVendoredDependencies(ctx, chartDir, meta)
	return nil
}

// publishedNode returns the node for a dependency being published separately.
//
// The same dependency is already in the tree as a vendored subchart, since
// vendored copies are always rewritten; that node is reused so the dependency
// appears once, now recorded as published rather than bundled.
func publishedNode(parent *tree.Node, name string) *tree.Node {
	for _, child := range parent.Children {
		if child.Kind == tree.KindChart && child.Name == name {
			child.Status = tree.StatusUnknown
			child.Note = ""
			return child
		}
	}
	return parent.Add(tree.Chart(name, ""))
}

// repointChartYAML rewrites dependency repositories and versions in place.
func (m *Manager) repointChartYAML(chartDir string, updates map[int]DependencyUpdate) error {
	path := filepath.Join(chartDir, chartFileName)

	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}

	updated, skipped, err := RepointDependencies(string(content), updates)
	if err != nil {
		return err
	}
	for _, name := range skipped {
		logrus.Warnf("dependency %s has no repository field to repoint", name)
	}

	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// refreshVendoredDependencies re-resolves charts/ from the target registry so it
// matches the repointed Chart.yaml. Failure is not fatal: the vendored copies
// already present have mirrored images and keep the chart packageable.
func (m *Manager) refreshVendoredDependencies(ctx context.Context, chartDir string, meta *Metadata) {
	if m.dryRun {
		logrus.Infof("DRY RUN: would refresh dependencies of %s from %s", meta.Name, m.chartRegistry)
		return
	}

	// The lock pins versions and digests that no longer apply once the
	// dependencies point at another registry.
	if err := removeLock(chartDir); err != nil {
		logrus.Warnf("could not remove %s: %v", lockFileName, err)
		return
	}

	depArgs := append([]string{"dependency", "update", chartDir}, m.policy.HelmFlags(m.chartRegistry)...)
	if _, err := m.runner.Run(ctx, "helm", depArgs...); err != nil {
		logrus.Warnf("could not refresh dependencies of %s from %s (%v); "+
			"keeping the vendored copies, whose images are already mirrored", meta.Name, m.chartRegistry, err)
	}
}

// packageChart packages a chart directory into a .tgz.
func (m *Manager) packageChart(ctx context.Context, chartDir string, meta *Metadata) (string, error) {
	if _, err := m.runner.Run(ctx, "helm", "package", chartDir, "--destination", m.packageDir); err != nil {
		return "", explainHelm("package chart "+meta.Name, "", err)
	}

	packagePath := filepath.Join(m.packageDir, fmt.Sprintf("%s-%s.tgz", meta.Name, meta.Version))
	if _, err := os.Stat(packagePath); err != nil {
		return "", fmt.Errorf("expected package %s was not produced: %w", packagePath, err)
	}
	return packagePath, nil
}

// pushChart publishes a packaged chart to the target chart registry.
func (m *Manager) pushChart(ctx context.Context, packagePath string, meta *Metadata) error {
	if m.chartRegistry == "" {
		logrus.Debugf("no chart registry configured, keeping %s locally", packagePath)
		return nil
	}
	if !isOCI(m.chartRegistry) {
		return fmt.Errorf("chart registry %q is not an OCI registry: only oci:// registries support pushing charts",
			m.chartRegistry)
	}

	if m.dryRun {
		logrus.Infof("DRY RUN: would push %s to %s", filepath.Base(packagePath), m.chartRegistry)
		return nil
	}

	args := append([]string{"push", packagePath, m.chartRegistry}, m.policy.HelmFlags(m.chartRegistry)...)
	if _, err := m.runner.Run(ctx, "helm", args...); err != nil {
		return explainHelm(fmt.Sprintf("publish chart %s:%s to %s", meta.Name, meta.Version, m.chartRegistry),
			m.chartRegistry, err)
	}
	logrus.Infof("Pushed chart %s:%s to %s", meta.Name, meta.Version, m.chartRegistry)
	return nil
}

// explainHelm turns a helm failure into a sentence describing what could not be
// done and why, and records helm's full output at debug level.
//
// what completes "could not <what>". ref is the registry involved, used to name
// the host in any hint, and may be empty.
func explainHelm(what, ref string, err error) error {
	diag.LogLines(logrus.DebugLevel, "could not "+what+":", runner.Detail(err))

	output := runner.Output(err)
	if output == "" {
		output = err.Error()
	}
	return fmt.Errorf("could not %s: %s", what, diag.Explain(output, ref))
}
