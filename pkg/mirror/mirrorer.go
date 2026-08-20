package mirror

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sheryarbutt/lmmtfy/pkg/config"
	"github.com/sheryarbutt/lmmtfy/pkg/diag"
	"github.com/sheryarbutt/lmmtfy/pkg/helm"
	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
	"github.com/sirupsen/logrus"
)

// Mirrorer orchestrates the mirroring process
type Mirrorer struct {
	config    *config.Config
	dryRun    bool
	outputDir string
	workDir   string
	// ephemeral records that workDir is a temporary directory this process
	// created, and so may be removed when the run finishes. A directory the user
	// named is never deleted.
	ephemeral bool
	// trees records what the run touched, for the closing summary.
	trees []*tree.Node
	// now supplies the timestamp used to name temporary directories.
	now func() time.Time
}

// New creates a new mirrorer instance.
//
// When outputDir is set it becomes the working directory, so the rewritten
// charts and packaged archives can be inspected after the run. Otherwise a
// temporary directory is used and removed afterwards.
func New(cfg *config.Config, dryRun bool, outputDir string) *Mirrorer {
	return &Mirrorer{
		config:    cfg,
		dryRun:    dryRun,
		outputDir: outputDir,
		ephemeral: outputDir == "",
		now:       time.Now,
	}
}

// MirrorAll mirrors all charts and images specified in the configuration
func (m *Mirrorer) MirrorAll() error {
	ctx := context.Background()

	if err := m.prepareWorkDir(); err != nil {
		return err
	}
	if m.ephemeral {
		defer func() {
			if err := os.RemoveAll(m.workDir); err != nil {
				logrus.Warnf("could not remove working directory %s: %v", m.workDir, err)
			}
		}()
	} else {
		logrus.Infof("Working directory: %s", m.workDir)
	}

	tool, err := image.ParseTool(m.config.Options.ImageTool)
	if err != nil {
		return err
	}
	imageMirrorer, err := image.NewMirrorer(image.Options{
		TargetRegistry: m.config.Target.ContainerRegistry,
		DryRun:         m.dryRun,
		Concurrency:    m.config.Options.Concurrency,
		Tool:           tool,
		Policy:         m.config.RegistryPolicy(),
	})
	if err != nil {
		return err
	}

	// Each phase runs to completion even if the other fails, so one unavailable
	// image cannot cost a whole run. Failures are collected and reported at the
	// end, and the process still exits non-zero.
	var failures []error

	if err := m.mirrorStandaloneImages(ctx, imageMirrorer); err != nil {
		diag.LogLines(logrus.ErrorLevel, "Not every standalone image was mirrored:", err.Error())
		failures = append(failures, fmt.Errorf("standalone images: %w", err))
	}

	if err := m.mirrorCharts(ctx, imageMirrorer); err != nil {
		failures = append(failures, err)
	}

	m.printSummary()

	if m.dryRun {
		logrus.Info("Dry run complete: nothing was pushed")
	}
	if !m.ephemeral {
		logrus.Infof("Output written to %s", m.workDir)
	}

	if len(failures) > 0 {
		return &runFailure{problems: failures}
	}
	return nil
}

// runFailure reports everything that went wrong in a run.
//
// Failures are listed rather than nested into one sentence: a run can fail in
// several unrelated places, and a chain of colons buries the last cause behind
// the path taken to reach it.
type runFailure struct {
	problems []error
}

func (f *runFailure) Error() string {
	var b strings.Builder

	if len(f.problems) == 1 {
		b.WriteString(f.problems[0].Error())
	} else {
		fmt.Fprintf(&b, "%d problems occurred:", len(f.problems))
		for _, problem := range f.problems {
			b.WriteString("\n")
			b.WriteString(indent(problem.Error(), "  "))
		}
	}

	// The cause is already summarised; the tool output behind it is a debug
	// concern, so say where to find it rather than printing it here.
	b.WriteString("\n\nRe-run with --log-level debug to see the full output from helm and skopeo.")
	return b.String()
}

func (f *runFailure) Unwrap() []error { return f.problems }

// indent prefixes every line, so nested detail stays visually nested.
func indent(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

// printSummary writes what the run mirrored as a tree.
//
// It goes to stdout rather than the log: it is the result of the run, not a
// record of its progress, and belongs somewhere it can be piped or read on its
// own. Nothing is printed when there is nothing to show.
func (m *Mirrorer) printSummary() {
	if len(m.trees) == 0 {
		return
	}

	counts := tree.Tally(m.trees)

	// The heading says what was attempted rather than what succeeded, since
	// claiming success above a tree that reports failures would contradict it.
	verb := "Mirrored"
	switch {
	case counts.Failed() > 0:
		verb = "Attempted"
	case m.dryRun:
		verb = "Would mirror"
	}

	fmt.Println()
	fmt.Printf("%s %s and %s:\n\n", verb,
		plural(counts.Charts, "chart", "charts"), plural(counts.Distinct, "image", "images"))

	if err := tree.Render(os.Stdout, m.trees, tree.Options{}); err != nil {
		logrus.Warnf("could not write the summary: %v", err)
		return
	}

	if counts.Failed() == 0 {
		return
	}

	var parts []string
	if counts.FailedImages > 0 {
		parts = append(parts, plural(counts.FailedImages, "image", "images")+" could not be copied")
	}
	if counts.FailedCharts > 0 {
		parts = append(parts, plural(counts.FailedCharts, "chart", "charts")+" not published")
	}
	fmt.Printf("\n%s.\n", strings.Join(parts, ", and "))
}

// plural renders a count with the right form of its noun.
func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, pluralForm)
}

// prepareWorkDir resolves and creates the working directory.
func (m *Mirrorer) prepareWorkDir() error {
	m.workDir = m.outputDir
	if m.workDir == "" {
		m.workDir = filepath.Join(os.TempDir(), "lmmtfy-"+m.now().Format("20060102-150405"))
	}

	if err := os.MkdirAll(m.workDir, 0o755); err != nil {
		return fmt.Errorf("failed to create work directory: %w", err)
	}
	return nil
}

// mirrorStandaloneImages mirrors individual container images
func (m *Mirrorer) mirrorStandaloneImages(ctx context.Context, imageMirrorer *image.Mirrorer) error {
	if len(m.config.Images) == 0 {
		return nil
	}

	logrus.Infof("Mirroring %d standalone image(s)", len(m.config.Images))

	images := make([]string, 0, len(m.config.Images))
	for _, img := range m.config.Images {
		images = append(images, img.Source)
	}

	mirrored, err := imageMirrorer.MirrorImages(ctx, images)

	// Standalone images belong to no chart, so they are gathered under a heading
	// of their own to keep them in the summary.
	root := tree.Group("Images requested on their own")
	for _, source := range images {
		node := root.Add(tree.Image(source))
		if target, ok := mirrored[source]; ok {
			status := tree.StatusMirrored
			if m.dryRun {
				status = tree.StatusPlanned
			}
			node.With(status, target)
			continue
		}
		node.Failed("")
	}
	m.trees = append(m.trees, root)

	if err != nil {
		return err
	}

	logrus.Infof("Mirrored %d standalone image(s)", len(mirrored))
	return nil
}

// mirrorCharts mirrors Helm charts with their dependencies and images
func (m *Mirrorer) mirrorCharts(ctx context.Context, imageMirrorer *image.Mirrorer) error {
	if len(m.config.Charts) == 0 {
		return nil
	}

	depMode, err := helm.ParseDependencyMode(m.config.Options.DependencyMode)
	if err != nil {
		return err
	}

	manager, err := helm.NewManager(helm.Options{
		WorkDir:        m.workDir,
		ImageMirrorer:  imageMirrorer,
		ChartRegistry:  m.config.Target.ChartRegistry,
		DryRun:         m.dryRun,
		DependencyMode: depMode,
		MaxDepth:       m.config.Options.MaxDepth,
		Policy:         m.config.RegistryPolicy(),
		RenderValues:   m.config.RenderValues(),
	})
	if err != nil {
		return err
	}

	total := 0
	for _, chartConfig := range m.config.Charts {
		total += len(chartConfig.RequestedVersions())
	}
	logrus.Infof("Mirroring %d chart(s) in %s dependency mode", total, depMode)

	// A chart whose images cannot all be mirrored is abandoned rather than
	// published, since the published chart would reference images that are not
	// in the target registry. The remaining charts are still attempted.
	var failures []error
	mirrored := 0

	for _, chartConfig := range m.config.Charts {
		for _, version := range chartConfig.RequestedVersions() {
			spec := helm.ChartSpec{
				Name:       chartConfig.Name,
				Repository: chartConfig.Repository,
				Version:    version,
			}

			meta, err := manager.MirrorChart(ctx, spec)
			if err != nil {
				diag.LogLines(logrus.ErrorLevel, fmt.Sprintf("Chart %s was not published:", describe(spec)), err.Error())
				failures = append(failures, fmt.Errorf("chart %s was not published, because %w", describe(spec), err))
				continue
			}
			mirrored++
			logrus.Infof("Completed chart %s:%s", meta.Name, meta.Version)
		}
	}

	m.trees = append(m.trees, manager.Trees()...)

	logrus.Infof("Charts: %d of %d published", mirrored, total)
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return nil
}

// describe renders a chart spec for error messages, naming the version only
// when one was requested.
func describe(spec helm.ChartSpec) string {
	if spec.Version == "" {
		return spec.Name + " (latest)"
	}
	return spec.Name + ":" + spec.Version
}
