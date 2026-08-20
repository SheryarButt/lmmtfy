package cmd

import (
	"os"
	"strings"
	"testing"
)

func TestSplitChartRef(t *testing.T) {
	tests := []struct {
		name       string
		ref        string
		repo       string
		wantName   string
		wantRepo   string
		wantErr    string
		wantErrAny bool
	}{
		{
			name:     "oci reference carries the chart name in its last segment",
			ref:      "oci://quay.io/kubermatic-mirror/helm-charts/cortex",
			wantName: "cortex",
			wantRepo: "oci://quay.io/kubermatic-mirror/helm-charts",
		},
		{
			name:     "trailing slash is ignored",
			ref:      "oci://quay.io/org/helm-charts/cortex/",
			wantName: "cortex",
			wantRepo: "oci://quay.io/org/helm-charts",
		},
		{
			name:     "chart name with an explicit repository",
			ref:      "prometheus",
			repo:     "https://prometheus-community.github.io/helm-charts",
			wantName: "prometheus",
			wantRepo: "https://prometheus-community.github.io/helm-charts",
		},
		{
			name:     "explicit repository loses its trailing slash",
			ref:      "prometheus",
			repo:     "https://charts.example.com/",
			wantName: "prometheus",
			wantRepo: "https://charts.example.com",
		},
		{
			name:    "an http url does not identify a chart",
			ref:     "https://prometheus-community.github.io/helm-charts",
			wantErr: "--chart-repo",
		},
		{
			name:    "a bare name without a repository is not enough",
			ref:     "cortex",
			wantErr: "oci://",
		},
		{
			name:    "an oci registry without a chart path is not enough",
			ref:     "oci://quay.io",
			wantErr: "chart name",
		},
		{
			name:    "a path is not accepted alongside an explicit repository",
			ref:     "org/cortex",
			repo:    "https://charts.example.com",
			wantErr: "plain chart name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, repo, err := splitChartRef(tt.ref, tt.repo)

			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected an error containing %q, got name=%q repo=%q", tt.wantErr, name, repo)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error %q does not mention %q", err, tt.wantErr)
				}
				return
			}

			if err != nil {
				t.Fatalf("splitChartRef failed: %v", err)
			}
			if name != tt.wantName {
				t.Errorf("name = %q, want %q", name, tt.wantName)
			}
			if repo != tt.wantRepo {
				t.Errorf("repo = %q, want %q", repo, tt.wantRepo)
			}
		})
	}
}

func TestConfigFromFlagsRequiresRegistries(t *testing.T) {
	t.Cleanup(resetFlags)

	// A container registry is always needed.
	imageName = "nginx:1.20"
	containerRegistry = ""
	if _, err := configFromFlags(); err == nil {
		t.Error("expected an error without --container-registry")
	}

	// Charts additionally need somewhere to publish to.
	resetFlags()
	chartRef = "oci://quay.io/org/helm-charts/cortex"
	containerRegistry = "registry.internal/mirror"
	chartRegistry = ""
	if _, err := configFromFlags(); err == nil {
		t.Error("expected an error without --chart-registry")
	}
}

func TestConfigFromFlagsBuildsAChartRequest(t *testing.T) {
	t.Cleanup(resetFlags)

	chartRef = "oci://quay.io/org/helm-charts/cortex"
	chartVersion = "2.1.0"
	chartRegistry = "oci://registry.internal/charts"
	containerRegistry = "registry.internal/mirror"
	dependencyMode = "recursive"
	plainHTTPRegistries = []string{"registry.internal"}

	cfg, err := configFromFlags()
	if err != nil {
		t.Fatalf("configFromFlags failed: %v", err)
	}

	if len(cfg.Charts) != 1 {
		t.Fatalf("expected 1 chart, got %d", len(cfg.Charts))
	}
	chart := cfg.Charts[0]
	if chart.Name != "cortex" || chart.Repository != "oci://quay.io/org/helm-charts" {
		t.Errorf("unexpected chart %+v", chart)
	}
	if len(chart.Versions) != 1 || chart.Versions[0] != "2.1.0" {
		t.Errorf("Versions = %v, want [2.1.0]", chart.Versions)
	}
	if cfg.Options.DependencyMode != "recursive" {
		t.Errorf("DependencyMode = %q, want recursive", cfg.Options.DependencyMode)
	}
	if !cfg.RegistryPolicy().IsPlainHTTP("oci://registry.internal/charts") {
		t.Error("expected the registry policy to be carried through")
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("the assembled config should be valid: %v", err)
	}
}

func TestConfigFromFlagsOmitsVersionWhenUnset(t *testing.T) {
	t.Cleanup(resetFlags)

	chartRef = "oci://quay.io/org/helm-charts/cortex"
	chartRegistry = "oci://registry.internal/charts"
	containerRegistry = "registry.internal/mirror"

	cfg, err := configFromFlags()
	if err != nil {
		t.Fatalf("configFromFlags failed: %v", err)
	}
	// No version means the latest published one.
	if len(cfg.Charts[0].Versions) != 0 {
		t.Errorf("Versions = %v, want none", cfg.Charts[0].Versions)
	}
}

func TestConfigFromFlagsBuildsAnImageRequest(t *testing.T) {
	t.Cleanup(resetFlags)

	imageName = "velero/velero:v1.13.0"
	containerRegistry = "registry.internal/mirror"

	cfg, err := configFromFlags()
	if err != nil {
		t.Fatalf("configFromFlags failed: %v", err)
	}
	if len(cfg.Images) != 1 || cfg.Images[0].Source != "velero/velero:v1.13.0" {
		t.Errorf("unexpected images %+v", cfg.Images)
	}
	// An image alone needs no chart registry.
	if err := cfg.Validate(); err != nil {
		t.Errorf("the assembled config should be valid: %v", err)
	}
}

func TestResolveConfigFileRequiresAnExplicitFileToExist(t *testing.T) {
	t.Cleanup(resetFlags)

	cfgFile = "does-not-exist.yaml"
	if _, err := resolveConfigFile(); err == nil {
		t.Error("expected an error for a missing --config file")
	}
}

func TestResolveConfigFileIgnoresTheDefaultWhenFlagsNameASource(t *testing.T) {
	t.Cleanup(resetFlags)

	// Running from a directory that happens to hold config.yaml must not
	// override an explicitly requested image.
	imageName = "nginx:1.20"
	path, err := resolveConfigFile()
	if err != nil {
		t.Fatalf("resolveConfigFile failed: %v", err)
	}
	if path != "" {
		t.Errorf("expected no config file, got %q", path)
	}
}

func TestConfigureLoggingRejectsAnUnknownLevel(t *testing.T) {
	t.Cleanup(resetFlags)

	logLevel = "chatty"
	if err := configureLogging(); err == nil {
		t.Error("expected an error for an unknown log level")
	}
}

// resetFlags returns the package-level flag variables to their zero values, so
// tests do not leak state into one another.
func resetFlags() {
	cfgFile = ""
	chartRef = ""
	chartRepo = ""
	chartVersion = ""
	chartRegistry = ""
	containerRegistry = ""
	imageName = ""
	dryRun = false
	outputDir = ""
	dependencyMode = ""
	imageTool = ""
	concurrency = 0
	logLevel = "info"
	plainHTTPRegistries = nil
	insecureTLSRegistries = nil
	withImages = false
}

func TestPlural(t *testing.T) {
	for _, tt := range []struct {
		n              int
		singular, many string
		want           string
	}{
		{1, "dependency", "dependencies", "1 dependency"},
		{0, "dependency", "dependencies", "0 dependencies"},
		{4, "dependency", "dependencies", "4 dependencies"},
		{1, "image", "images", "1 image"},
		{8, "image", "images", "8 images"},
	} {
		if got := plural(tt.n, tt.singular, tt.many); got != tt.want {
			t.Errorf("plural(%d, %q, %q) = %q, want %q", tt.n, tt.singular, tt.many, got, tt.want)
		}
	}
}

func TestDependencyTreeCommandIsRegistered(t *testing.T) {
	// The command is reachable under its name and its aliases.
	for _, name := range []string{"dependency-tree", "tree", "deps"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Errorf("Find(%q) failed: %v", name, err)
			continue
		}
		if cmd.Name() != "dependency-tree" {
			t.Errorf("%q resolved to %q", name, cmd.Name())
		}
	}
}

func TestDependencyTreeRequiresExactlyOneChart(t *testing.T) {
	if err := treeCmd.Args(treeCmd, []string{}); err == nil {
		t.Error("expected an error with no chart named")
	}
	if err := treeCmd.Args(treeCmd, []string{"a", "b"}); err == nil {
		t.Error("expected an error with two charts named")
	}
	if err := treeCmd.Args(treeCmd, []string{"cortex"}); err != nil {
		t.Errorf("one chart should be accepted: %v", err)
	}
}

func TestInspectionWorkDirKeepsADirectoryTheUserNamed(t *testing.T) {
	t.Cleanup(resetFlags)

	// A directory the user asked for holds the downloaded charts afterwards.
	outputDir = t.TempDir()
	dir, cleanup, err := inspectionWorkDir()
	if err != nil {
		t.Fatalf("inspectionWorkDir failed: %v", err)
	}
	cleanup()
	if dir != outputDir {
		t.Errorf("dir = %q, want %q", dir, outputDir)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("a directory the user named should survive: %v", err)
	}

	// Without one, a temporary directory is used and removed.
	outputDir = ""
	dir, cleanup, err = inspectionWorkDir()
	if err != nil {
		t.Fatalf("inspectionWorkDir failed: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the temporary directory should exist: %v", err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the temporary directory should be removed")
	}
}
