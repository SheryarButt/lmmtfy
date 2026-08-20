package helm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/diag"
	"github.com/sheryarbutt/lmmtfy/pkg/image"
	"github.com/sheryarbutt/lmmtfy/pkg/runner"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

// RenderValues are values supplied only so that a chart will render, for the
// purpose of confirming which images it deploys. They do not affect what is
// mirrored beyond the tags they reveal.
type RenderValues struct {
	// Set are individual assignments, as helm's --set takes them.
	Set []string
	// Files are values files, as helm's --values takes them.
	Files []string
}

// args renders the values as helm arguments.
func (v RenderValues) args() []string {
	var args []string
	for _, file := range v.Files {
		args = append(args, "--values", file)
	}
	for _, assignment := range v.Set {
		args = append(args, "--set", assignment)
	}
	return args
}

// renderedImages returns the images a chart actually deploys, keyed by
// "registry/repository" with the tags observed for each.
//
// Scanning values.yaml alone cannot see tags that templates construct. The
// common case is a chart that defaults an empty tag to its appVersion with a "v"
// prefix, as in `default (printf "v%s" .Chart.AppVersion) .Values.image.tag`:
// values say "2.10.1" while the chart deploys "v2.10.1". Rendering the chart
// resolves that.
//
// Rendering is best effort. Some charts refuse to render until given values, and
// RenderValues supplies those; without them the caller falls back to what
// values.yaml declares, which is where a tag can be wrong.
func renderedImages(ctx context.Context, r runner.Runner, chartDir string, values RenderValues) map[string][]string {
	args := append([]string{"template", "lmmtfy-render", chartDir}, values.args()...)

	output, err := r.Run(ctx, "helm", args...)
	if err != nil {
		// Worth a warning rather than a debug line: this is exactly when a tag
		// can come out wrong, because nothing is left to check values against.
		logrus.Warnf("Could not render %s, so image tags come from values.yaml alone "+
			"and may differ from what the chart deploys. Pass --render-set or "+
			"--render-values if the chart needs values to render.", filepath.Base(chartDir))
		diag.LogLines(logrus.DebugLevel, "the render failed with:", runner.Detail(err))
		return nil
	}

	images, err := parseRenderedImages(output)
	if err != nil {
		logrus.Debugf("could not read rendered manifests of %s: %v", chartDir, err)
		return nil
	}
	return images
}

// parseRenderedImages collects image references from rendered manifests.
func parseRenderedImages(manifests []byte) (map[string][]string, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(manifests))
	found := make(map[string]map[string]bool)

	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The decoder does not advance past a syntax error, so continuing
			// would spin forever. Rendered output is machine-generated, and an
			// error means something unexpected; stop and use what was collected,
			// leaving the remaining tags to come from values.yaml.
			logrus.Debugf("stopping at an unparsable rendered document: %v", err)
			break
		}

		collectImageScalars(&doc, func(ref string) {
			repo, tag, ok := splitRenderedRef(ref)
			if !ok {
				return
			}
			if found[repo] == nil {
				found[repo] = make(map[string]bool)
			}
			found[repo][tag] = true
		})
	}

	if len(found) == 0 {
		return nil, nil
	}

	result := make(map[string][]string, len(found))
	for repo, tags := range found {
		for tag := range tags {
			result[repo] = append(result[repo], tag)
		}
	}
	return result, nil
}

// collectImageScalars visits every scalar "image" value in a manifest tree.
//
// In rendered Kubernetes manifests an image is always a plain string, so unlike
// values.yaml there is no structured form to consider.
func collectImageScalars(node *yaml.Node, visit func(ref string)) {
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			collectImageScalars(child, visit)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Value == imageKeyName && value.Kind == yaml.ScalarNode {
				if ref := strings.TrimSpace(value.Value); ref != "" {
					visit(ref)
				}
			}
			collectImageScalars(value, visit)
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			collectImageScalars(child, visit)
		}
	}
}

// imageKeyName is the manifest field holding a container image.
const imageKeyName = "image"

// splitRenderedRef splits a rendered reference into its "registry/repository"
// key and tag, applying the same normalization the parser uses so keys match.
func splitRenderedRef(ref string) (repoKey, tag string, ok bool) {
	parsed, err := image.ParseImageReference(ref)
	if err != nil {
		return "", "", false
	}
	if parsed.Tag == "" {
		return "", "", false
	}
	return parsed.Registry + "/" + parsed.Repository, parsed.Tag, true
}
