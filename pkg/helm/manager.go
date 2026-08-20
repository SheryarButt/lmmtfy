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

	// processed maps a chart identity to the metadata of a chart mirrored
	// successfully, so the work is not repeated. A chart that fails is absent, so
	// a later chart depending on it does not mistake it for done.
	processed map[string]*Metadata
	// inFlight holds charts currently being processed. Reaching one again means
	// the dependency graph has a cycle.
	inFlight map[string]*Metadata
	pullSeq  int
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
		processed:     make(map[string]*Metadata),
		inFlight:      make(map[string]*Metadata),
	}

	for _, dir := range []string{m.chartsDir, m.packageDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}
	return m, nil
}

// PackageDir is where packaged charts are written.
func (m *Manager) PackageDir() string { return m.packageDir }

// MirrorChart mirrors a chart together with its images and dependencies, then
// packages and publishes it. It returns the chart's resolved metadata.
func (m *Manager) MirrorChart(ctx context.Context, spec ChartSpec) (*Metadata, error) {
	return m.mirrorChart(ctx, spec, 0)
}

func (m *Manager) mirrorChart(ctx context.Context, spec ChartSpec, depth int) (*Metadata, error) {
	if m.maxDepth > 0 && depth > m.maxDepth {
		return nil, fmt.Errorf("dependency depth limit %d exceeded at %s", m.maxDepth, spec)
	}

	key := specKey(spec)

	// A chart already mirrored needs no second pass.
	if meta, ok := m.processed[key]; ok {
		logrus.Debugf("chart %s already mirrored, reusing result", spec)
		return meta, nil
	}
	// Reaching a chart that is still being processed means the dependency graph
	// has a cycle. Its metadata is already known, so return that rather than
	// descending again forever.
	if meta, ok := m.inFlight[key]; ok {
		logrus.Warnf("dependency cycle reached %s again, not descending further", spec)
		return meta, nil
	}

	chartDir, err := m.pull(ctx, spec)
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

	logrus.Infof("Mirroring chart %s:%s", meta.Name, meta.Version)

	// Rendered before anything is rewritten, this is the authoritative view of
	// which images the chart deploys, including tags its templates construct.
	// One render at the top covers the vendored subcharts too.
	rendered := m.renderedImages(ctx, chartDir)

	if err := m.mirrorChartImages(ctx, chartDir, meta, rendered); err != nil {
		return nil, err
	}

	// Vendored subcharts carry their own images, and they take precedence over
	// Chart.yaml at install time, so their values are rewritten in both modes.
	if err := m.mirrorVendoredSubcharts(ctx, chartDir, rendered); err != nil {
		return nil, err
	}

	if m.depMode == DependencyModeRecursive {
		if err := m.publishDependencies(ctx, chartDir, meta, depth); err != nil {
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
	return meta, nil
}

// specKey identifies a chart request for cycle detection.
func specKey(spec ChartSpec) string {
	return spec.Repository + "|" + spec.Name + "|" + spec.Version
}

// pull fetches and expands a chart, returning the directory it was expanded to.
//
// Each chart is pulled into its own destination so the expanded directory can be
// located unambiguously: helm names it after the chart's own metadata, which
// need not match the name requested.
func (m *Manager) pull(ctx context.Context, spec ChartSpec) (string, error) {
	if spec.Name == "" {
		return "", errors.New("chart name is required")
	}
	if spec.Repository == "" {
		return "", fmt.Errorf("chart %s: repository is required", spec.Name)
	}

	m.pullSeq++
	dest := filepath.Join(m.chartsDir, fmt.Sprintf("%s-%d", sanitize(spec.Name), m.pullSeq))
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", dest, err)
	}

	if _, err := m.runner.Run(ctx, "helm", m.pullArgs(spec, dest)...); err != nil {
		return "", explainHelm("download chart "+spec.String(), spec.Repository, err)
	}

	dir, err := soleChartDir(dest)
	if err != nil {
		return "", fmt.Errorf("chart %s: %w", spec, err)
	}
	return dir, nil
}

// pullArgs builds the helm pull invocation. OCI registries take the chart as a
// path under the registry reference, while classic HTTP repositories take the
// chart name with the repository passed separately.
func (m *Manager) pullArgs(spec ChartSpec, dest string) []string {
	args := []string{"pull"}
	if isOCI(spec.Repository) {
		args = append(args, strings.TrimSuffix(spec.Repository, "/")+"/"+spec.Name)
	} else {
		args = append(args, spec.Name, "--repo", spec.Repository)
	}
	if spec.Version != "" {
		args = append(args, "--version", spec.Version)
	}
	args = append(args, m.policy.HelmFlags(spec.Repository)...)
	return append(args, "--untar", "--destination", dest)
}

func isOCI(repository string) bool {
	return strings.HasPrefix(repository, "oci://")
}

// soleChartDir returns the single chart directory helm expanded into dest.
func soleChartDir(dest string) (string, error) {
	entries, err := os.ReadDir(dest)
	if err != nil {
		return "", err
	}

	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}

	switch len(dirs) {
	case 1:
		dir := filepath.Join(dest, dirs[0])
		if _, err := os.Stat(filepath.Join(dir, chartFileName)); err != nil {
			return "", fmt.Errorf("expanded chart has no %s", chartFileName)
		}
		return dir, nil
	case 0:
		return "", fmt.Errorf("helm pull produced no chart directory in %s", dest)
	default:
		return "", fmt.Errorf("helm pull produced %d directories in %s, expected 1", len(dirs), dest)
	}
}

// mirrorChartImages mirrors the images declared in a chart's values.yaml and
// repoints the file at the mirrored copies.
func (m *Manager) mirrorChartImages(ctx context.Context, chartDir string, meta *Metadata, rendered map[string][]string) error {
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
func (m *Manager) mirrorVendoredSubcharts(ctx context.Context, chartDir string, rendered map[string][]string) error {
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
		if err := m.mirrorChartImages(ctx, dir, meta, rendered); err != nil {
			return fmt.Errorf("in its subchart %s, %w", meta.Name, err)
		}
		if err := m.mirrorVendoredSubcharts(ctx, dir, rendered); err != nil {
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
func (m *Manager) publishDependencies(ctx context.Context, chartDir string, meta *Metadata, depth int) error {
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

		depMeta, err := m.mirrorChart(ctx, ChartSpec{
			Name:       dep.Name,
			Repository: dep.Repository,
			Version:    dep.Version,
		}, depth+1)
		if err != nil {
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

// sanitize makes a string safe to use as a path component.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-', r == '_', r == '.':
			return r
		default:
			return '-'
		}
	}, s)
}
