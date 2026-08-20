package helm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
	"github.com/sirupsen/logrus"
)

// InspectOptions configures an Inspector.
type InspectOptions struct {
	// WorkDir is where charts are downloaded and expanded.
	WorkDir string
	// Runner executes helm. Defaults to running real subprocesses.
	Runner runner.Runner
	// Policy carries per-registry transport settings.
	Policy registry.Policy
	// WithImages includes the images each chart references.
	WithImages bool
	// RenderValues are values supplied so charts that need them will render.
	RenderValues RenderValues
}

// Inspector reports a chart's dependency structure without mirroring anything.
//
// It shares the download path with mirroring, so what it reports is what a
// mirror run would work from.
type Inspector struct {
	runner       runner.Runner
	puller       *puller
	withImages   bool
	renderValues RenderValues
	// visited guards against a dependency graph that refers back to itself.
	visited map[string]bool
}

// NewInspector creates a chart inspector.
func NewInspector(opts InspectOptions) (*Inspector, error) {
	if opts.WorkDir == "" {
		return nil, errors.New("work directory is required")
	}

	cmdRunner := opts.Runner
	if cmdRunner == nil {
		cmdRunner = runner.Exec{}
	}
	if err := os.MkdirAll(opts.WorkDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create %s: %w", opts.WorkDir, err)
	}

	return &Inspector{
		runner:       cmdRunner,
		puller:       newPuller(cmdRunner, opts.WorkDir, opts.Policy),
		withImages:   opts.WithImages,
		renderValues: opts.RenderValues,
		visited:      make(map[string]bool),
	}, nil
}

// Tree downloads a chart and reports its dependencies, and optionally the
// images each references, as a tree.
func (i *Inspector) Tree(ctx context.Context, spec ChartSpec) (*tree.Node, error) {
	chartDir, err := i.puller.pull(ctx, spec)
	if err != nil {
		return nil, err
	}

	meta, err := LoadMetadata(chartDir)
	if err != nil {
		return nil, err
	}

	// Rendering resolves tags that templates build, and covers the vendored
	// subcharts as well, so one render at the top serves the whole tree.
	var rendered map[string][]string
	if i.withImages {
		rendered = renderedImages(ctx, i.runner, chartDir, i.renderValues)
	}

	node := tree.Chart(meta.Name, meta.Version)
	if err := i.describe(chartDir, meta, rendered, node); err != nil {
		return nil, err
	}
	node.SortChildren()
	return node, nil
}

// describe fills in one chart's images, its vendored subcharts, and any
// dependency it declares without vendoring.
func (i *Inspector) describe(chartDir string, meta *Metadata, rendered map[string][]string, node *tree.Node) error {
	key := meta.Name + ":" + meta.Version
	if i.visited[key] {
		node.Note = "already shown"
		return nil
	}
	i.visited[key] = true

	if i.withImages {
		if err := i.addImages(chartDir, meta, rendered, node); err != nil {
			return err
		}
	}

	chartsDir := filepath.Join(chartDir, chartsDirName)
	if err := expandVendoredArchives(chartsDir); err != nil {
		return fmt.Errorf("failed to expand vendored dependencies: %w", err)
	}

	dirs, err := subchartDirs(chartsDir)
	if err != nil {
		return err
	}

	vendored := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		subMeta, err := LoadMetadata(dir)
		if err != nil {
			return err
		}
		vendored[subMeta.Name] = true

		child := node.Add(tree.Chart(subMeta.Name, subMeta.Version))
		if err := i.describe(dir, subMeta, rendered, child); err != nil {
			return err
		}
	}

	// A dependency declared but not vendored is fetched at install time, so it
	// is named without a version, which only resolving it would establish.
	for _, dep := range meta.Dependencies {
		if vendored[dep.Name] {
			continue
		}
		absent := node.Add(tree.Chart(dep.Name, dep.Version))
		absent.Note = "declared, not vendored"
		if dep.Condition != "" {
			absent.Note += "; enabled by " + dep.Condition
		}
	}

	return nil
}

// addImages records the images a chart's values declare.
func (i *Inspector) addImages(chartDir string, meta *Metadata, rendered map[string][]string, node *tree.Node) error {
	content, err := os.ReadFile(filepath.Join(chartDir, valuesFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	values, err := image.ParseValues(string(content), meta.AppVersion)
	if err != nil {
		return err
	}
	for _, correction := range values.ReconcileWithRendered(rendered) {
		logrus.Debugf("  corrected %s", correction)
	}

	for _, ref := range values.Refs() {
		node.Add(tree.Image(ref.String()))
	}
	return nil
}
