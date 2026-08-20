package helm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
)

// puller fetches charts and expands them into a working directory.
//
// It is shared by mirroring and by read-only inspection, which need the same
// fetching behaviour and differ only in what they do with the result.
type puller struct {
	runner runner.Runner
	dir    string
	policy registry.Policy
	// seq keeps each pull's destination distinct.
	seq int
}

func newPuller(r runner.Runner, dir string, policy registry.Policy) *puller {
	return &puller{runner: r, dir: dir, policy: policy}
}

// pull fetches and expands a chart, returning the directory it was expanded to.
//
// Each chart is pulled into its own destination so the expanded directory can be
// located unambiguously: helm names it after the chart's own metadata, which
// need not match the name requested.
func (p *puller) pull(ctx context.Context, spec ChartSpec) (string, error) {
	if spec.Name == "" {
		return "", errors.New("chart name is required")
	}
	if spec.Repository == "" {
		return "", fmt.Errorf("chart %s: repository is required", spec.Name)
	}

	p.seq++
	dest := filepath.Join(p.dir, fmt.Sprintf("%s-%d", sanitize(spec.Name), p.seq))
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", dest, err)
	}

	if _, err := p.runner.Run(ctx, "helm", p.args(spec, dest)...); err != nil {
		return "", explainHelm("download chart "+spec.String(), spec.Repository, err)
	}

	dir, err := soleChartDir(dest)
	if err != nil {
		return "", fmt.Errorf("chart %s: %w", spec, err)
	}
	return dir, nil
}

// args builds the helm pull invocation. OCI registries take the chart as a path
// under the registry reference, while classic HTTP repositories take the chart
// name with the repository passed separately.
func (p *puller) args(spec ChartSpec, dest string) []string {
	args := []string{"pull"}
	if isOCI(spec.Repository) {
		args = append(args, strings.TrimSuffix(spec.Repository, "/")+"/"+spec.Name)
	} else {
		args = append(args, spec.Name, "--repo", spec.Repository)
	}
	if spec.Version != "" {
		args = append(args, "--version", spec.Version)
	}
	args = append(args, p.policy.HelmFlags(spec.Repository)...)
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
