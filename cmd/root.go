package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/config"
	"github.com/sheryarbutt/lmmtfy/pkg/mirror"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

// defaultConfigFile is looked for when no source is named on the command line.
const defaultConfigFile = "config.yaml"

var (
	cfgFile               string
	chartRef              string
	chartRepo             string
	chartVersion          string
	chartRegistry         string
	containerRegistry     string
	imageName             string
	dryRun                bool
	outputDir             string
	dependencyMode        string
	imageTool             string
	concurrency           int
	logLevel              string
	plainHTTPRegistries   []string
	insecureTLSRegistries []string
	renderSet             []string
	renderValues          []string
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "lmmtfy",
	Short: "Let Me Mirror That For You - Helm chart and container image mirroring tool",
	Long: `LMMTFY is a tool for mirroring Helm charts and container images.
It can mirror entire Helm charts with their dependencies and all referenced images,
or individual container images.`,
	// Errors are reported once, by main. Cobra would otherwise print the error
	// as well, and every failure would appear twice.
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := configureLogging(); err != nil {
			return err
		}

		cfg, err := buildConfig(cmd)
		if err != nil {
			return err
		}
		if cfg == nil {
			return cmd.Help()
		}

		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid configuration: %w", err)
		}

		return mirror.New(cfg, dryRun, outputDir).MirrorAll()
	},
}

// Execute adds all child commands to the root command and sets flags appropriately.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	// Global flags
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is ./config.yaml when present)")
	rootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "resolve and rewrite everything, but push nothing")
	rootCmd.PersistentFlags().StringVar(&outputDir, "output-dir", "",
		"directory to write rewritten charts and packaged archives to (kept after the run)")
	rootCmd.PersistentFlags().StringVar(&logLevel, "log-level", "info", "log level (debug, info, warn, error)")

	// Chart mirroring flags
	rootCmd.Flags().StringVar(&chartRef, "chart", "",
		"chart to mirror: an oci:// reference including the chart name, or a chart name when --chart-repo is given")
	rootCmd.Flags().StringVar(&chartRepo, "chart-repo", "",
		"repository hosting the chart, for classic HTTP repositories")
	rootCmd.Flags().StringVar(&chartVersion, "chart-version", "",
		"chart version or semver range (default: the latest published version)")
	rootCmd.Flags().StringVar(&chartRegistry, "chart-registry", "", "target chart registry (oci://)")
	rootCmd.Flags().StringVar(&containerRegistry, "container-registry", "", "target container registry")

	// Image mirroring flags
	rootCmd.Flags().StringVar(&imageName, "image", "", "container image to mirror")

	// Behaviour flags
	rootCmd.Flags().StringVar(&dependencyMode, "dependency-mode", "bundled",
		"how to mirror chart dependencies: bundled (one self-contained chart) or recursive (publish each dependency separately)")
	rootCmd.Flags().StringVar(&imageTool, "image-tool", "auto",
		"program used to copy images: auto, skopeo or docker")
	rootCmd.Flags().IntVar(&concurrency, "concurrency", 0,
		"how many images to copy at once (default 4)")

	// Registry transport
	rootCmd.Flags().StringSliceVar(&plainHTTPRegistries, "plain-http-registry", nil,
		"registry host served over HTTP rather than HTTPS (repeatable)")
	rootCmd.Flags().StringSliceVar(&insecureTLSRegistries, "insecure-tls-registry", nil,
		"registry host whose TLS certificate is not verified (repeatable)")

	// Values used only to render charts while confirming image tags
	rootCmd.Flags().StringArrayVar(&renderSet, "render-set", nil,
		"value a chart needs before it will render, as key=value (repeatable)")
	rootCmd.Flags().StringArrayVar(&renderValues, "render-values", nil,
		"values file a chart needs before it will render (repeatable)")
}

// configureLogging sets up log output for a command-line tool: messages only,
// without the timestamp and level noise of a service log.
func configureLogging() error {
	level, err := logrus.ParseLevel(logLevel)
	if err != nil {
		return fmt.Errorf("invalid log level %q: %w", logLevel, err)
	}

	logrus.SetLevel(level)
	logrus.SetOutput(os.Stderr)
	logrus.SetFormatter(&logrus.TextFormatter{
		DisableTimestamp:       true,
		DisableLevelTruncation: true,
	})
	return nil
}

// buildConfig assembles the configuration from a file or from flags. It returns
// nil when the command was invoked with nothing to do, so usage can be shown.
func buildConfig(cmd *cobra.Command) (*config.Config, error) {
	path, err := resolveConfigFile()
	if err != nil {
		return nil, err
	}

	if path != "" {
		cfg, err := config.LoadConfig(path)
		if err != nil {
			return nil, err
		}
		logrus.Infof("Using config file: %s", path)
		applyFlagOverrides(cmd, cfg)
		return cfg, nil
	}

	if chartRef == "" && imageName == "" {
		return nil, nil
	}
	return configFromFlags()
}

// resolveConfigFile returns the config file to read, if any. An explicit
// --config must exist; the default file is used only when it happens to be
// there and no chart or image was named on the command line.
func resolveConfigFile() (string, error) {
	if cfgFile != "" {
		if _, err := os.Stat(cfgFile); err != nil {
			return "", fmt.Errorf("config file %s: %w", cfgFile, err)
		}
		return cfgFile, nil
	}

	if chartRef != "" || imageName != "" {
		return "", nil
	}
	if _, err := os.Stat(defaultConfigFile); err == nil {
		return defaultConfigFile, nil
	}
	return "", nil
}

// configFromFlags builds a configuration for a single chart or image.
func configFromFlags() (*config.Config, error) {
	cfg := &config.Config{
		Target: config.TargetConfig{
			ContainerRegistry: containerRegistry,
			ChartRegistry:     chartRegistry,
		},
		Options: config.Options{
			DependencyMode:        dependencyMode,
			ImageTool:             imageTool,
			Concurrency:           concurrency,
			PlainHTTPRegistries:   plainHTTPRegistries,
			InsecureTLSRegistries: insecureTLSRegistries,
			RenderSet:             renderSet,
			RenderValues:          renderValues,
		},
	}

	if containerRegistry == "" {
		return nil, fmt.Errorf("--container-registry is required")
	}

	if chartRef != "" {
		name, repository, err := splitChartRef(chartRef, chartRepo)
		if err != nil {
			return nil, err
		}
		if chartRegistry == "" {
			return nil, fmt.Errorf("--chart-registry is required when mirroring a chart")
		}

		chart := config.ChartConfig{Name: name, Repository: repository}
		if chartVersion != "" {
			chart.Versions = []string{chartVersion}
		}
		cfg.Charts = append(cfg.Charts, chart)
	}

	if imageName != "" {
		cfg.Images = append(cfg.Images, config.ImageConfig{Source: imageName})
	}

	return cfg, nil
}

// splitChartRef determines the chart name and its repository.
//
// With an explicit repository, the reference is simply the chart name. Otherwise
// the reference must be an oci:// URL whose last path segment names the chart,
// as in oci://quay.io/org/helm-charts/cortex. Classic HTTP repositories cannot
// be split this way — their URL does not contain the chart name — so they
// require --chart-repo.
func splitChartRef(ref, repository string) (name, repo string, err error) {
	ref = strings.TrimSuffix(strings.TrimSpace(ref), "/")

	if repository != "" {
		if strings.Contains(ref, "/") {
			return "", "", fmt.Errorf("--chart must be a plain chart name when --chart-repo is given, got %q", ref)
		}
		return ref, strings.TrimSuffix(repository, "/"), nil
	}

	if !strings.HasPrefix(ref, "oci://") {
		if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
			return "", "", fmt.Errorf(
				"an HTTP chart repository URL does not identify a chart: pass the chart name to --chart and the repository to --chart-repo")
		}
		return "", "", fmt.Errorf(
			"--chart must be an oci:// reference including the chart name, or a chart name together with --chart-repo, got %q", ref)
	}

	slash := strings.LastIndex(ref, "/")
	// The reference needs at least one path segment beyond "oci://host".
	if slash < 0 || slash == len("oci://")-1 || strings.Count(strings.TrimPrefix(ref, "oci://"), "/") == 0 {
		return "", "", fmt.Errorf("--chart %q does not include a chart name", ref)
	}

	name = ref[slash+1:]
	repo = ref[:slash]
	if name == "" {
		return "", "", fmt.Errorf("--chart %q does not include a chart name", ref)
	}
	return name, repo, nil
}

// applyFlagOverrides lets command-line flags win over file settings, but only
// where the user actually set them.
func applyFlagOverrides(cmd *cobra.Command, cfg *config.Config) {
	if cmd.Flags().Changed("container-registry") {
		cfg.Target.ContainerRegistry = containerRegistry
	}
	if cmd.Flags().Changed("chart-registry") {
		cfg.Target.ChartRegistry = chartRegistry
	}
	if cmd.Flags().Changed("dependency-mode") {
		cfg.Options.DependencyMode = dependencyMode
	}
	if cmd.Flags().Changed("image-tool") {
		cfg.Options.ImageTool = imageTool
	}
	if cmd.Flags().Changed("concurrency") {
		cfg.Options.Concurrency = concurrency
	}
	if cmd.Flags().Changed("plain-http-registry") {
		cfg.Options.PlainHTTPRegistries = plainHTTPRegistries
	}
	if cmd.Flags().Changed("insecure-tls-registry") {
		cfg.Options.InsecureTLSRegistries = insecureTLSRegistries
	}
	if cmd.Flags().Changed("render-set") {
		cfg.Options.RenderSet = renderSet
	}
	if cmd.Flags().Changed("render-values") {
		cfg.Options.RenderValues = renderValues
	}
}
