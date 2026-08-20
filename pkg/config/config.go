package config

import (
	"bytes"
	"fmt"
	"os"

	"github.com/sheryarbutt/lmmtfy/pkg/helm"
	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"gopkg.in/yaml.v3"
)

// Config represents the main configuration structure
type Config struct {
	Charts  []ChartConfig `yaml:"charts"`
	Images  []ImageConfig `yaml:"images"`
	Target  TargetConfig  `yaml:"target"`
	Options Options       `yaml:"options"`
}

// ChartConfig represents a Helm chart to be mirrored
type ChartConfig struct {
	Name       string   `yaml:"name"`
	Repository string   `yaml:"repository"`
	Versions   []string `yaml:"versions"`
}

// RequestedVersions returns the versions to mirror. An empty list means the
// latest version the repository offers, which Helm selects when given no
// version constraint.
func (c ChartConfig) RequestedVersions() []string {
	if len(c.Versions) == 0 {
		return []string{""}
	}
	return c.Versions
}

// ImageConfig represents a container image to be mirrored
type ImageConfig struct {
	Source string `yaml:"source"`
}

// TargetConfig represents the target registries
type TargetConfig struct {
	ContainerRegistry string `yaml:"containerRegistry"`
	ChartRegistry     string `yaml:"chartRegistry"`
}

// Options holds settings that tune how mirroring runs. Every field has a
// working default, so the section may be omitted entirely.
type Options struct {
	// DependencyMode is "bundled" (default) to publish one self-contained chart,
	// or "recursive" to publish each dependency as a chart in its own right.
	DependencyMode string `yaml:"dependencyMode"`
	// ImageTool is "auto" (default), "skopeo" or "docker".
	ImageTool string `yaml:"imageTool"`
	// Concurrency bounds how many images are copied at once.
	Concurrency int `yaml:"concurrency"`
	// MaxDepth optionally caps dependency recursion. Zero means unlimited.
	MaxDepth int `yaml:"maxDepth"`
	// PlainHTTPRegistries are registry hosts served over HTTP rather than HTTPS,
	// given as host or host:port, e.g. "registry.internal:5000".
	PlainHTTPRegistries []string `yaml:"plainHTTPRegistries"`
	// InsecureTLSRegistries are registry hosts whose TLS certificate should be
	// accepted without verification, for registries using a private CA.
	InsecureTLSRegistries []string `yaml:"insecureTLSRegistries"`
	// RenderSet supplies individual values, as helm's --set takes them, so that
	// charts refusing to render without them can still be checked for the tags
	// their templates build.
	RenderSet []string `yaml:"renderSet"`
	// RenderValues supplies values files for the same purpose.
	RenderValues []string `yaml:"renderValues"`
}

// RenderValues returns the values used only to render charts.
func (c *Config) RenderValues() helm.RenderValues {
	return helm.RenderValues{Set: c.Options.RenderSet, Files: c.Options.RenderValues}
}

// RegistryPolicy returns the transport settings for the registries in play.
func (c *Config) RegistryPolicy() registry.Policy {
	return registry.NewPolicy(c.Options.PlainHTTPRegistries, c.Options.InsecureTLSRegistries)
}

// LoadConfig loads configuration from a YAML file
func LoadConfig(configPath string) (*Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config Config
	// Unknown fields are rejected so a typo in a key is reported rather than
	// silently ignored, which would look like the setting had no effect.
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	return &config, nil
}

// Validate validates the configuration
func (c *Config) Validate() error {
	if c.Target.ContainerRegistry == "" {
		return fmt.Errorf("target container registry is required")
	}

	if len(c.Charts) == 0 && len(c.Images) == 0 {
		return fmt.Errorf("nothing to mirror: specify at least one chart or image")
	}

	if len(c.Charts) > 0 && c.Target.ChartRegistry == "" {
		return fmt.Errorf("target chart registry is required when charts are specified")
	}

	for i, chart := range c.Charts {
		if chart.Name == "" {
			return fmt.Errorf("chart %d: name is required", i)
		}
		if chart.Repository == "" {
			return fmt.Errorf("chart %d: repository is required", i)
		}
	}

	for i, img := range c.Images {
		if img.Source == "" {
			return fmt.Errorf("image %d: source is required", i)
		}
		if _, err := image.ParseImageReference(img.Source); err != nil {
			return fmt.Errorf("image %d: %w", i, err)
		}
	}

	if _, err := helm.ParseDependencyMode(c.Options.DependencyMode); err != nil {
		return fmt.Errorf("options: %w", err)
	}
	if _, err := image.ParseTool(c.Options.ImageTool); err != nil {
		return fmt.Errorf("options: %w", err)
	}
	if c.Options.Concurrency < 0 {
		return fmt.Errorf("options: concurrency cannot be negative")
	}
	if c.Options.MaxDepth < 0 {
		return fmt.Errorf("options: maxDepth cannot be negative")
	}

	return nil
}
