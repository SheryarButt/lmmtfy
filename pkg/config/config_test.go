package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	// Create a temporary config file
	configContent := `
charts:
  - name: test-chart
    repository: oci://example.com/charts
    versions: ["1.0.0"]
images:
  - source: nginx:latest
target:
  containerRegistry: docker.io/test
  chartRegistry: oci://test.com/charts
`

	tmpfile, err := os.CreateTemp("", "config*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())

	if _, err := tmpfile.Write([]byte(configContent)); err != nil {
		t.Fatal(err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatal(err)
	}

	// Test loading the config
	config, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	// Validate loaded config
	if len(config.Charts) != 1 {
		t.Errorf("Expected 1 chart, got %d", len(config.Charts))
	}

	if config.Charts[0].Name != "test-chart" {
		t.Errorf("Expected chart name 'test-chart', got '%s'", config.Charts[0].Name)
	}

	if len(config.Images) != 1 {
		t.Errorf("Expected 1 image, got %d", len(config.Images))
	}

	if config.Images[0].Source != "nginx:latest" {
		t.Errorf("Expected image source 'nginx:latest', got '%s'", config.Images[0].Source)
	}
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		config  Config
		wantErr bool
	}{
		{
			name: "valid config",
			config: Config{
				Target: TargetConfig{
					ContainerRegistry: "docker.io/test",
					ChartRegistry:     "oci://test.com/charts",
				},
				Charts: []ChartConfig{
					{
						Name:       "test",
						Repository: "oci://example.com/charts",
						Versions:   []string{"1.0.0"},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "missing container registry",
			config: Config{
				Target: TargetConfig{
					ChartRegistry: "oci://test.com/charts",
				},
			},
			wantErr: true,
		},
		{
			name: "missing chart registry with charts",
			config: Config{
				Target: TargetConfig{
					ContainerRegistry: "docker.io/test",
				},
				Charts: []ChartConfig{
					{
						Name:       "test",
						Repository: "oci://example.com/charts",
						Versions:   []string{"1.0.0"},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Config.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigRejectsUnknownFields(t *testing.T) {
	// A typo in a key would otherwise look like a setting that had no effect.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("target:\n  containerRegistery: typo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadConfig(path); err == nil {
		t.Error("expected an error for an unknown field")
	}
}

func TestLoadConfigReadsOptions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `images:
  - source: nginx:latest

target:
  containerRegistry: registry.internal/mirror

options:
  dependencyMode: recursive
  imageTool: skopeo
  concurrency: 8
  maxDepth: 3
  plainHTTPRegistries:
    - registry.internal:5000
  insecureTLSRegistries:
    - secure.example.com
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.Options.DependencyMode != "recursive" || cfg.Options.ImageTool != "skopeo" {
		t.Errorf("unexpected options: %+v", cfg.Options)
	}
	if cfg.Options.Concurrency != 8 || cfg.Options.MaxDepth != 3 {
		t.Errorf("unexpected options: %+v", cfg.Options)
	}

	policy := cfg.RegistryPolicy()
	if !policy.IsPlainHTTP("oci://registry.internal:5000/charts") {
		t.Error("expected registry.internal:5000 to be plain HTTP")
	}
	if !policy.IsInsecureTLS("secure.example.com/app:v1") {
		t.Error("expected secure.example.com to skip certificate verification")
	}
}

func TestRequestedVersionsDefaultsToLatest(t *testing.T) {
	// No versions means the latest published version, which Helm selects when
	// given no constraint.
	got := ChartConfig{Name: "app"}.RequestedVersions()
	if len(got) != 1 || got[0] != "" {
		t.Errorf("RequestedVersions() = %v, want one empty version", got)
	}

	got = ChartConfig{Name: "app", Versions: []string{"1.0.0", "2.0.0"}}.RequestedVersions()
	if len(got) != 2 {
		t.Errorf("RequestedVersions() = %v, want two versions", got)
	}
}

func TestValidateAdditionalRules(t *testing.T) {
	base := func() Config {
		return Config{
			Target: TargetConfig{ContainerRegistry: "registry.internal/mirror"},
			Images: []ImageConfig{{Source: "nginx:latest"}},
		}
	}

	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{name: "valid", mutate: func(*Config) {}},
		{
			name:    "nothing to mirror",
			mutate:  func(c *Config) { c.Images = nil },
			wantErr: true,
		},
		{
			name:    "unparsable image",
			mutate:  func(c *Config) { c.Images = []ImageConfig{{Source: "nginx@"}} },
			wantErr: true,
		},
		{
			name:    "unknown dependency mode",
			mutate:  func(c *Config) { c.Options.DependencyMode = "sideways" },
			wantErr: true,
		},
		{
			name:    "unknown image tool",
			mutate:  func(c *Config) { c.Options.ImageTool = "podman" },
			wantErr: true,
		},
		{
			name:    "negative concurrency",
			mutate:  func(c *Config) { c.Options.Concurrency = -1 },
			wantErr: true,
		},
		{
			name:    "negative maxDepth",
			mutate:  func(c *Config) { c.Options.MaxDepth = -1 },
			wantErr: true,
		},
		{
			name: "chart without versions is allowed",
			mutate: func(c *Config) {
				c.Target.ChartRegistry = "oci://registry.internal/charts"
				c.Charts = []ChartConfig{{Name: "app", Repository: "https://charts.example.com"}}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base()
			tt.mutate(&cfg)
			if err := cfg.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
