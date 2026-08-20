package cmd

import (
	"fmt"
	"os"
	"time"

	"github.com/sheryarbutt/lmmtfy/pkg/helm"
	"github.com/sheryarbutt/lmmtfy/pkg/registry"
	"github.com/sheryarbutt/lmmtfy/pkg/tree"
	"github.com/spf13/cobra"
)

var withImages bool

// treeCmd reports a chart's dependencies without mirroring anything, so a chart
// can be sized up before a run is started.
var treeCmd = &cobra.Command{
	Use:   "dependency-tree CHART",
	Short: "Show a chart's dependencies, and optionally the images they reference",
	Long: `Download a chart and print its dependency tree.

Nothing is mirrored and no target registry is needed, so this can be used to see
what a chart pulls in before deciding to mirror it.

CHART is an oci:// reference including the chart name, or a chart name together
with --chart-repo for a classic HTTP repository.`,
	Example: `  # A chart in an OCI registry
  lmmtfy dependency-tree oci://quay.io/kubermatic-mirror/helm-charts/cortex

  # A chart in an HTTP repository, with the images it references
  lmmtfy dependency-tree prometheus \
    --chart-repo https://prometheus-community.github.io/helm-charts \
    --chart-version 25.8.0 --with-images`,
	Aliases:      []string{"tree", "deps"},
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := configureLogging(); err != nil {
			return err
		}

		name, repository, err := splitChartRef(args[0], chartRepo)
		if err != nil {
			return err
		}

		workDir, cleanup, err := inspectionWorkDir()
		if err != nil {
			return err
		}
		defer cleanup()

		inspector, err := helm.NewInspector(helm.InspectOptions{
			WorkDir:      workDir,
			Policy:       registry.NewPolicy(plainHTTPRegistries, insecureTLSRegistries),
			WithImages:   withImages,
			RenderValues: helm.RenderValues{Set: renderSet, Files: renderValues},
		})
		if err != nil {
			return err
		}

		root, err := inspector.Tree(cmd.Context(), helm.ChartSpec{
			Name:       name,
			Repository: repository,
			Version:    chartVersion,
		})
		if err != nil {
			return err
		}

		// The root chart itself is not one of its own dependencies.
		counts := tree.Tally([]*tree.Node{root})
		summary := fmt.Sprintf("%s %s: %s", root.Name, root.Version,
			plural(counts.Charts-1, "dependency", "dependencies"))
		if withImages {
			summary += ", " + plural(counts.Distinct, "image", "images")
		}
		fmt.Printf("%s\n\n", summary)

		// Nothing was mirrored, so there are no targets or outcomes to report.
		return tree.Render(os.Stdout, []*tree.Node{root}, tree.Options{
			HideImages:  !withImages,
			HideTargets: true,
		})
	},
}

// inspectionWorkDir returns somewhere to expand charts, and how to clean it up.
// A directory the user named is kept, so the downloaded charts can be examined.
func inspectionWorkDir() (dir string, cleanup func(), err error) {
	if outputDir != "" {
		return outputDir, func() {}, nil
	}

	dir, err = os.MkdirTemp("", "lmmtfy-tree-"+time.Now().Format("20060102-150405")+"-")
	if err != nil {
		return "", nil, fmt.Errorf("failed to create a working directory: %w", err)
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}

// plural renders a count with the right form of its noun.
func plural(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func init() {
	treeCmd.Flags().BoolVar(&withImages, "with-images", false,
		"include the container images each chart references")
	treeCmd.Flags().StringVar(&chartRepo, "chart-repo", "",
		"repository hosting the chart, for classic HTTP repositories")
	treeCmd.Flags().StringVar(&chartVersion, "chart-version", "",
		"chart version or semver range (default: the latest published version)")
	treeCmd.Flags().StringSliceVar(&plainHTTPRegistries, "plain-http-registry", nil,
		"registry host served over HTTP rather than HTTPS (repeatable)")
	treeCmd.Flags().StringSliceVar(&insecureTLSRegistries, "insecure-tls-registry", nil,
		"registry host whose TLS certificate is not verified (repeatable)")
	treeCmd.Flags().StringArrayVar(&renderSet, "render-set", nil,
		"value a chart needs before it will render, as key=value (repeatable)")
	treeCmd.Flags().StringArrayVar(&renderValues, "render-values", nil,
		"values file a chart needs before it will render (repeatable)")

	rootCmd.AddCommand(treeCmd)
}
