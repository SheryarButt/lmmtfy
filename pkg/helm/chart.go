package helm

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/sheryarbutt/lmmtfy/pkg/yamledit"
	"gopkg.in/yaml.v3"
)

const (
	chartFileName  = "Chart.yaml"
	lockFileName   = "Chart.lock"
	valuesFileName = "values.yaml"
	chartsDirName  = "charts"
)

// Metadata is the subset of Chart.yaml this tool reads.
//
// It is used for reading only. Chart.yaml is never re-marshalled from this
// struct, since that would discard every field not listed here; edits go
// through RepointDependencies instead.
type Metadata struct {
	APIVersion   string       `yaml:"apiVersion"`
	Name         string       `yaml:"name"`
	Version      string       `yaml:"version"`
	AppVersion   string       `yaml:"appVersion"`
	Type         string       `yaml:"type"`
	Dependencies []Dependency `yaml:"dependencies"`
}

// Dependency is a declared subchart.
type Dependency struct {
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
	Repository string `yaml:"repository"`
	Alias      string `yaml:"alias"`
	Condition  string `yaml:"condition"`
}

// DirName returns the directory a dependency occupies under charts/, which is
// its alias when one is set.
func (d Dependency) DirName() string {
	if d.Alias != "" {
		return d.Alias
	}
	return d.Name
}

// LoadMetadata reads Chart.yaml from a chart directory.
func LoadMetadata(chartDir string) (*Metadata, error) {
	path := filepath.Join(chartDir, chartFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}

	var meta Metadata
	if err := yaml.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	if meta.Name == "" {
		return nil, fmt.Errorf("%s: chart name is missing", path)
	}
	return &meta, nil
}

// DependencyUpdate is a change to one declared dependency, addressed by its
// index in the dependencies list. Empty fields are left as they are.
type DependencyUpdate struct {
	Repository string
	Version    string
}

// RepointDependencies rewrites dependency repository and version values in
// Chart.yaml content, leaving every other field and all formatting intact.
//
// A dependency that declares no repository cannot be repointed textually — there
// is no value to replace — so it is reported in skipped for the caller to warn
// about. Such dependencies are expected to be vendored under charts/.
func RepointDependencies(content string, updates map[int]DependencyUpdate) (string, []string, error) {
	if len(updates) == 0 {
		return content, nil, nil
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return "", nil, fmt.Errorf("failed to parse %s: %w", chartFileName, err)
	}
	root := yamledit.Root(&doc)
	if root == nil {
		return "", nil, fmt.Errorf("%s is empty", chartFileName)
	}

	deps := yamledit.Child(root, "dependencies")
	if deps == nil || deps.Kind != yaml.SequenceNode {
		return "", nil, fmt.Errorf("%s has no dependencies list", chartFileName)
	}

	var edits []yamledit.Edit
	var skipped []string

	for idx, update := range updates {
		if idx < 0 || idx >= len(deps.Content) {
			return "", nil, fmt.Errorf("dependency index %d out of range", idx)
		}
		dep := deps.Content[idx]

		name := ""
		if n := yamledit.Child(dep, "name"); n != nil {
			name = n.Value
		}

		if update.Repository != "" {
			repo := yamledit.Child(dep, "repository")
			if repo == nil {
				skipped = append(skipped, name)
			} else {
				edits = append(edits, yamledit.Edit{Node: repo, Value: update.Repository})
			}
		}

		if update.Version != "" {
			if version := yamledit.Child(dep, "version"); version != nil {
				// Chart versions are quoted defensively: an unquoted "1.10"
				// would decode as the number 1.1.
				edits = append(edits, yamledit.Edit{Node: version, Value: update.Version, QuoteNumeric: true})
			}
		}
	}

	out, err := yamledit.Apply(content, edits)
	if err != nil {
		return "", nil, err
	}
	return out, skipped, nil
}

// removeLock deletes Chart.lock, which pins dependency versions and digests
// that no longer hold once dependencies have been repointed at another registry.
func removeLock(chartDir string) error {
	err := os.Remove(filepath.Join(chartDir, lockFileName))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
