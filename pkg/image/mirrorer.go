package image

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/sheryarbutt/lmmtfy/pkg/diag"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sirupsen/logrus"
)

// Tool selects the program used to copy images between registries.
type Tool string

const (
	// ToolAuto prefers skopeo and falls back to docker when it is unavailable.
	ToolAuto Tool = "auto"
	// ToolSkopeo copies with skopeo, preserving multi-architecture manifests.
	ToolSkopeo Tool = "skopeo"
	// ToolDocker copies by pulling, tagging and pushing with docker. This
	// resolves multi-architecture images to a single platform.
	ToolDocker Tool = "docker"
)

// ParseTool converts a flag value into a Tool.
func ParseTool(value string) (Tool, error) {
	switch Tool(strings.ToLower(strings.TrimSpace(value))) {
	case "", ToolAuto:
		return ToolAuto, nil
	case ToolSkopeo:
		return ToolSkopeo, nil
	case ToolDocker:
		return ToolDocker, nil
	default:
		return "", fmt.Errorf("unknown image tool %q (want %q, %q or %q)", value, ToolAuto, ToolSkopeo, ToolDocker)
	}
}

// DefaultConcurrency is how many images are copied at once when unset.
const DefaultConcurrency = 4

// Options configures a Mirrorer.
type Options struct {
	// TargetRegistry is the registry and namespace images are copied to.
	TargetRegistry string
	// DryRun resolves and reports targets without copying anything.
	DryRun bool
	// Concurrency bounds how many images are copied at once. Zero selects
	// DefaultConcurrency.
	Concurrency int
	// Tool selects the copy program. Zero value selects ToolAuto.
	Tool Tool
	// Runner executes the copy program. Defaults to real subprocesses.
	Runner runner.Runner
	// Policy carries per-registry transport settings.
	Policy registry.Policy
}

// Mirrorer copies container images into a target registry.
type Mirrorer struct {
	targetRegistry string
	dryRun         bool
	concurrency    int
	tool           Tool
	runner         runner.Runner
	policy         registry.Policy

	// resolveTool runs once, so the choice of program and any warning about
	// losing multi-architecture manifests is reported a single time.
	resolveTool sync.Once
	resolved    Tool
	resolveErr  error
}

// NewMirrorer creates an image mirrorer.
func NewMirrorer(opts Options) (*Mirrorer, error) {
	if opts.TargetRegistry == "" {
		return nil, errors.New("target container registry is required")
	}

	tool := opts.Tool
	if tool == "" {
		tool = ToolAuto
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	cmdRunner := opts.Runner
	if cmdRunner == nil {
		cmdRunner = runner.Exec{}
	}

	return &Mirrorer{
		targetRegistry: opts.TargetRegistry,
		dryRun:         opts.DryRun,
		concurrency:    concurrency,
		tool:           tool,
		runner:         cmdRunner,
		policy:         opts.Policy,
	}, nil
}

// MirrorRefs copies every reference into the target registry and returns a map
// from source reference to target reference.
//
// Images are copied concurrently. A failure does not abandon the images that
// succeeded: every image is attempted and the failures are reported together.
func (m *Mirrorer) MirrorRefs(ctx context.Context, refs []*ImageReference) (map[string]string, error) {
	results := make(map[string]string, len(refs))
	if len(refs) == 0 {
		return results, nil
	}

	// Flattening source paths onto the target namespace can map two distinct
	// images to one place. Detect that before copying rather than silently
	// overwriting one with the other.
	if collisions := DetectTargetCollisions(refs, m.targetRegistry); len(collisions) > 0 {
		return nil, collisionError(collisions)
	}

	// The same image can be declared in several places; copy it once.
	unique := make([]*ImageReference, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if key := ref.String(); !seen[key] {
			seen[key] = true
			unique = append(unique, ref)
		}
	}

	var (
		mu     sync.Mutex
		errs   []error
		wg     sync.WaitGroup
		tokens = make(chan struct{}, m.concurrency)
	)

	for _, ref := range unique {
		wg.Add(1)
		go func(ref *ImageReference) {
			defer wg.Done()

			select {
			case tokens <- struct{}{}:
				defer func() { <-tokens }()
			case <-ctx.Done():
				mu.Lock()
				errs = append(errs, ctx.Err())
				mu.Unlock()
				return
			}

			target, err := m.mirror(ctx, ref)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ref.String(), err))
				return
			}
			results[ref.String()] = target
		}(ref)
	}

	wg.Wait()

	if len(errs) > 0 {
		// Sort so the report is stable regardless of completion order.
		sort.Slice(errs, func(i, j int) bool { return errs[i].Error() < errs[j].Error() })
		return results, fmt.Errorf("%s could not be copied:\n%w",
			describeFailedCount(len(errs), len(unique)), indentErrors(errs))
	}
	return results, nil
}

// MirrorImages copies images given as strings, returning a map from source to
// target reference. Source keys are the strings as supplied.
func (m *Mirrorer) MirrorImages(ctx context.Context, images []string) (map[string]string, error) {
	refs := make([]*ImageReference, 0, len(images))
	for _, img := range images {
		ref, err := ParseImageReference(img)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}

	byRef, err := m.MirrorRefs(ctx, refs)

	// Report results under the caller's original strings.
	results := make(map[string]string, len(refs))
	for _, ref := range refs {
		if target, ok := byRef[ref.String()]; ok {
			results[ref.Original] = target
		}
	}
	return results, err
}

// MirrorImage copies a single image and returns its target reference.
func (m *Mirrorer) MirrorImage(ctx context.Context, sourceImage string) (string, error) {
	ref, err := ParseImageReference(sourceImage)
	if err != nil {
		return "", fmt.Errorf("failed to parse source image %s: %w", sourceImage, err)
	}
	return m.mirror(ctx, ref)
}

// mirror copies one image into the target registry.
func (m *Mirrorer) mirror(ctx context.Context, ref *ImageReference) (string, error) {
	source := ref.PullRef()
	target := ref.ToTarget(m.targetRegistry)

	if m.dryRun {
		logrus.Infof("DRY RUN: would mirror %s to %s", source, target)
		return target, nil
	}

	tool, err := m.selectTool()
	if err != nil {
		return "", err
	}

	logrus.Infof("Mirroring %s to %s", source, target)

	switch tool {
	case ToolSkopeo:
		err = m.copyWithSkopeo(ctx, source, target)
	case ToolDocker:
		err = m.copyWithDocker(ctx, source, target)
	default:
		return "", fmt.Errorf("unsupported image tool %q", tool)
	}
	if err != nil {
		return "", err
	}

	logrus.Infof("Mirrored %s to %s", source, target)
	return target, nil
}

// selectTool decides which program copies images, once per run.
//
// Availability is checked up front rather than by attempting skopeo and falling
// back when it errors: a failed copy usually means a missing credential or an
// absent source, and retrying that with docker only produces a second, more
// confusing failure.
func (m *Mirrorer) selectTool() (Tool, error) {
	m.resolveTool.Do(func() {
		switch m.tool {
		case ToolSkopeo:
			if !m.runner.Available("skopeo") {
				m.resolveErr = errors.New("skopeo was requested but is not installed")
				return
			}
			m.resolved = ToolSkopeo

		case ToolDocker:
			if !m.runner.Available("docker") {
				m.resolveErr = errors.New("docker was requested but is not installed")
				return
			}
			m.resolved = ToolDocker
			logrus.Warn("Copying with docker: multi-architecture manifests will be reduced to a single platform")

		default:
			if m.runner.Available("skopeo") {
				m.resolved = ToolSkopeo
				return
			}
			if m.runner.Available("docker") {
				m.resolved = ToolDocker
				logrus.Warn("skopeo is not installed, falling back to docker: " +
					"multi-architecture manifests will be reduced to a single platform. " +
					"Install skopeo to mirror all architectures.")
				return
			}
			m.resolveErr = errors.New("neither skopeo nor docker is installed")
		}
	})
	return m.resolved, m.resolveErr
}

// copyWithSkopeo copies an image preserving every architecture in the manifest.
func (m *Mirrorer) copyWithSkopeo(ctx context.Context, source, target string) error {
	// Source and target can have different transport settings: a public source
	// over verified HTTPS copied into an internal registry over HTTP.
	args := []string{"copy", "--all",
		fmt.Sprintf("--src-tls-verify=%t", m.policy.SkopeoTLSVerify(source)),
		fmt.Sprintf("--dest-tls-verify=%t", m.policy.SkopeoTLSVerify(target)),
	}
	args = append(args, "docker://"+source, "docker://"+target)

	if _, err := m.runner.Run(ctx, "skopeo", args...); err != nil {
		return explainCopy(source, target, err)
	}
	return nil
}

// copyWithDocker copies an image by pulling, retagging and pushing it.
func (m *Mirrorer) copyWithDocker(ctx context.Context, source, target string) error {
	if !m.policy.SkopeoTLSVerify(target) {
		// The docker daemon decides which registries may be used insecurely;
		// there is no per-command override.
		logrus.Debug("docker requires the target registry to be listed in the " +
			"daemon's insecure-registries configuration")
	}
	if _, err := m.runner.Run(ctx, "docker", "pull", source); err != nil {
		return explainCopy(source, target, err)
	}
	if _, err := m.runner.Run(ctx, "docker", "tag", source, target); err != nil {
		return explainCopy(source, target, err)
	}
	if _, err := m.runner.Run(ctx, "docker", "push", target); err != nil {
		return explainCopy(source, target, err)
	}
	return nil
}

// explainCopy turns a copy failure into a sentence naming what went wrong, and
// records the tool's full output at debug level.
//
// Whether the source or the target is at fault decides which registry a hint
// should name, so the output is attributed to whichever reference it mentions.
func explainCopy(source, target string, err error) error {
	diag.LogLines(logrus.DebugLevel,
		fmt.Sprintf("copying %s to %s failed:", source, target), runner.Detail(err))

	output := runner.Output(err)
	if output == "" {
		output = err.Error()
	}

	ref := source
	if aboutTarget(output, source, target) {
		ref = target
	}
	return errors.New(diag.Explain(output, ref))
}

// aboutTarget reports whether output concerns the destination registry rather
// than the source. Output naming only the target's host is about the target.
func aboutTarget(output, source, target string) bool {
	targetHost := registry.Host(target)
	sourceHost := registry.Host(source)
	if targetHost == "" || targetHost == sourceHost {
		return false
	}
	lower := strings.ToLower(output)
	return strings.Contains(lower, strings.ToLower(targetHost)) &&
		!strings.Contains(lower, strings.ToLower(sourceHost))
}

// describeFailedCount phrases how many images of how many failed.
func describeFailedCount(failed, total int) string {
	if total == 1 {
		return "the image"
	}
	return fmt.Sprintf("%d of %d images", failed, total)
}

// indentErrors joins failures one per line, indented, so a list of them reads
// as a list rather than a run-on sentence.
func indentErrors(errs []error) error {
	lines := make([]string, 0, len(errs))
	for _, err := range errs {
		lines = append(lines, "  - "+err.Error())
	}
	return errors.New(strings.Join(lines, "\n"))
}

// collisionError describes source images that would overwrite one another.
func collisionError(collisions map[string][]string) error {
	targets := make([]string, 0, len(collisions))
	for target := range collisions {
		targets = append(targets, target)
	}
	sort.Strings(targets)

	var b strings.Builder
	b.WriteString("distinct source images map to the same target, which would overwrite one another:")
	for _, target := range targets {
		sources := collisions[target]
		sort.Strings(sources)
		fmt.Fprintf(&b, "\n  %s <- %s", target, strings.Join(sources, ", "))
	}
	b.WriteString("\nMirror the conflicting images in separate runs using different target namespaces.")
	return errors.New(b.String())
}
