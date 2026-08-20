package image

import (
	"fmt"
	"strings"

	"github.com/sheryarbutt/lmmtfy/pkg/yamledit"
	"gopkg.in/yaml.v3"
)

// imageKey is the mapping key whose value holds an image declaration.
const imageKey = "image"

// ImageSite is a single image declaration located in a values file, together
// with the source positions needed to rewrite it in place.
//
// Three forms occur. The scalar form holds a whole reference in one value
// ("image: nginx:1.20"). The structured form spreads it across children of the
// image key ("image:" with repository/registry/tag/digest beneath it). The split
// form holds the repository in the scalar and the tag in a sibling key, which
// templates join back together:
//
//	etcd:
//	  image: quay.io/coreos/etcd
//	  tag: v3.5.28
type ImageSite struct {
	// Ref is the image the declaration resolves to.
	Ref *ImageReference
	// Path is the dotted location in the values tree, for diagnostics.
	Path string

	scalar     *yaml.Node
	registry   *yaml.Node
	repository *yaml.Node
	tag        *yaml.Node
	digest     *yaml.Node
}

// ValuesFile is a parsed values.yaml retaining its original text, so rewrites
// can be spliced in without reformatting untouched lines.
type ValuesFile struct {
	content string
	sites   []*ImageSite
}

// ParseValues parses values file content and locates every image declaration.
//
// appVersion supplies the tag for declarations that leave it empty, which is the
// Helm convention for "track the chart's appVersion" (`tag: ""`). When
// appVersion is empty such declarations fall back to "latest".
func ParseValues(content, appVersion string) (*ValuesFile, error) {
	vf := &ValuesFile{content: content}

	var root yaml.Node
	if err := yaml.Unmarshal([]byte(content), &root); err != nil {
		return nil, fmt.Errorf("failed to parse values: %w", err)
	}

	// An empty document has no nodes to walk.
	if root.Kind == 0 || len(root.Content) == 0 {
		return vf, nil
	}

	var errs []string
	walk(root.Content[0], "", func(key string, value, parent *yaml.Node, path string) {
		if key != imageKey {
			return
		}
		site, err := newSite(value, parent, path, appVersion)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", path, err))
			return
		}
		if site != nil {
			vf.sites = append(vf.sites, site)
		}
	})

	// A malformed declaration is worth surfacing rather than silently mirroring
	// an incomplete set of images.
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid image declarations: %s", strings.Join(errs, "; "))
	}

	return vf, nil
}

// Sites returns the image declarations found, in document order.
func (v *ValuesFile) Sites() []*ImageSite { return v.sites }

// Refs returns the distinct images referenced by this file.
func (v *ValuesFile) Refs() []*ImageReference {
	seen := make(map[string]bool)
	var refs []*ImageReference
	for _, s := range v.sites {
		if key := s.Ref.String(); !seen[key] {
			seen[key] = true
			refs = append(refs, s.Ref)
		}
	}
	return refs
}

// Content returns the file text as it currently stands.
func (v *ValuesFile) Content() string { return v.content }

// RepoKey identifies an image by registry and repository, ignoring its version.
func (r *ImageReference) RepoKey() string { return r.Registry + "/" + r.Repository }

// ReconcileWithRendered corrects declaration tags against the images a chart
// actually deploys, given as a map from RepoKey to the tags observed.
//
// A values file does not always determine the tag: charts commonly default an
// empty tag to their appVersion with a "v" prefix, so values say "2.10.1" while
// the chart deploys "v2.10.1". Mirroring the declared tag would copy an image
// that does not exist. Where the rendered output names exactly one tag for a
// repository and it disagrees with the declaration, the rendered tag wins.
//
// It returns a description of each correction, for logging.
func (v *ValuesFile) ReconcileWithRendered(rendered map[string][]string) []string {
	if len(rendered) == 0 {
		return nil
	}

	var corrections []string
	for _, site := range v.sites {
		tags, ok := rendered[site.Ref.RepoKey()]
		if !ok || len(tags) == 0 {
			continue
		}

		// A digest pins the content outright, so no tag correction applies.
		if site.Ref.Digest != "" {
			continue
		}
		if contains(tags, site.Ref.Tag) {
			continue
		}
		if len(tags) > 1 {
			// The same repository renders under several tags, so which one this
			// declaration produces is ambiguous; leave it as declared.
			continue
		}

		was := site.Ref.String()
		site.Ref.Tag = tags[0]
		corrections = append(corrections,
			fmt.Sprintf("%s: %s -> %s (as rendered)", site.Path, was, site.Ref.String()))
	}
	return corrections
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// newSite builds a site from the value node of an "image" key. It returns nil
// when the node is a form that carries no image (an empty or templated value).
func newSite(value, parent *yaml.Node, path, appVersion string) (*ImageSite, error) {
	switch value.Kind {
	case yaml.ScalarNode:
		raw := strings.TrimSpace(value.Value)
		// Empty values and Helm template expressions are not literal images.
		if raw == "" || strings.Contains(raw, "{{") {
			return nil, nil
		}

		site := &ImageSite{Path: path, scalar: value}

		// A scalar naming no version may have its version in a sibling key,
		// which the chart's templates join back on. A scalar that already
		// carries one is taken as complete: joining a second would produce
		// "repo:a:b", so the author cannot have meant both.
		if !hasVersion(raw) {
			site.tag = siblingScalar(parent, "tag")
			site.digest = siblingScalar(parent, "digest", "sha")
		}

		ref, err := ParseImageReference(site.assembledScalar(raw, appVersion))
		if err != nil {
			return nil, err
		}
		site.Ref = ref
		return site, nil

	case yaml.MappingNode:
		site := &ImageSite{Path: path}
		for i := 0; i+1 < len(value.Content); i += 2 {
			k, v := value.Content[i], value.Content[i+1]
			if v.Kind != yaml.ScalarNode {
				continue
			}
			switch k.Value {
			case "registry":
				site.registry = v
			case "repository", "name":
				// Some charts spell the repository key "name".
				if site.repository == nil {
					site.repository = v
				}
			case "tag":
				site.tag = v
			case "digest", "sha":
				site.digest = v
			}
		}

		if site.repository == nil || strings.TrimSpace(site.repository.Value) == "" {
			// A mapping under "image" without a repository is not a declaration
			// we can act on (e.g. only pullPolicy is set).
			return nil, nil
		}
		if strings.Contains(site.repository.Value, "{{") {
			return nil, nil
		}

		ref, err := ParseImageReference(site.assembled(appVersion))
		if err != nil {
			return nil, err
		}
		site.Ref = ref
		return site, nil
	}

	return nil, nil
}

// hasVersion reports whether a reference already names a tag or a digest.
//
// A colon before the first slash is a registry port, not a tag.
func hasVersion(ref string) bool {
	if strings.Contains(ref, "@") {
		return true
	}
	lastSlash := strings.LastIndex(ref, "/")
	return strings.LastIndex(ref, ":") > lastSlash
}

// siblingScalar returns the first of the named keys found beside a value in its
// enclosing mapping, provided it holds a plain scalar.
func siblingScalar(parent *yaml.Node, names ...string) *yaml.Node {
	if parent == nil || parent.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(parent.Content); i += 2 {
		key, value := parent.Content[i], parent.Content[i+1]
		if value.Kind != yaml.ScalarNode {
			continue
		}
		for _, name := range names {
			if key.Value == name {
				return value
			}
		}
	}
	return nil
}

// assembledScalar reconstructs the reference a scalar declaration denotes,
// joining on a version held in a sibling key when there is one.
func (s *ImageSite) assembledScalar(raw, appVersion string) string {
	ref := raw

	if s.tag != nil {
		tag := strings.TrimSpace(s.tag.Value)
		// An empty tag means the chart's appVersion, the same convention the
		// structured form follows.
		if tag == "" {
			tag = appVersion
		}
		if tag != "" && !strings.Contains(tag, "{{") {
			ref += ":" + tag
		}
	}

	if s.digest != nil {
		if d := strings.TrimSpace(s.digest.Value); d != "" && !strings.Contains(d, "{{") {
			ref += "@" + d
		}
	}
	return ref
}

// assembled reconstructs the reference a structured declaration denotes, as
// written in the file, so it can be parsed and reported in the author's terms.
func (s *ImageSite) assembled(appVersion string) string {
	ref := strings.TrimSpace(s.repository.Value)
	if s.registry != nil {
		if reg := strings.TrimSpace(s.registry.Value); reg != "" {
			ref = strings.TrimSuffix(reg, "/") + "/" + ref
		}
	}

	tag := ""
	if s.tag != nil {
		tag = strings.TrimSpace(s.tag.Value)
	}
	// `tag: ""` means "use the chart's appVersion".
	if tag == "" {
		tag = appVersion
	}
	if tag != "" {
		ref += ":" + tag
	}

	if s.digest != nil {
		if d := strings.TrimSpace(s.digest.Value); d != "" {
			ref += "@" + d
		}
	}
	return ref
}

// walk visits every key/value pair in the tree, reporting the dotted path and
// the mapping the pair belongs to, so a value's siblings can be consulted.
func walk(node *yaml.Node, path string, visit func(key string, value, parent *yaml.Node, path string)) {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			child := k.Value
			if path != "" {
				child = path + "." + k.Value
			}
			visit(k.Value, v, node, child)
			walk(v, child, visit)
		}
	case yaml.SequenceNode:
		for i, item := range node.Content {
			walk(item, fmt.Sprintf("%s[%d]", path, i), visit)
		}
	case yaml.DocumentNode:
		for _, item := range node.Content {
			walk(item, path, visit)
		}
	}
}

// Rewrite returns the file content with every image declaration repointed at
// its mirrored location. targets maps a source reference (as returned by
// ImageReference.String) to the full target reference. Declarations absent from
// the map are left untouched.
func (v *ValuesFile) Rewrite(targets map[string]string) (string, error) {
	var edits []yamledit.Edit

	for _, site := range v.sites {
		target, ok := targets[site.Ref.String()]
		if !ok {
			continue
		}
		siteEdits, err := site.editsFor(target)
		if err != nil {
			return "", fmt.Errorf("%s: %w", site.Path, err)
		}
		edits = append(edits, siteEdits...)
	}

	return yamledit.Apply(v.content, edits)
}

// editsFor computes the scalar replacements that repoint one declaration.
func (s *ImageSite) editsFor(target string) ([]yamledit.Edit, error) {
	targetRef, err := ParseImageReference(target)
	if err != nil {
		return nil, fmt.Errorf("invalid target reference %q: %w", target, err)
	}

	if s.scalar != nil {
		// The registry host is kept explicit to avoid depending on the daemon's
		// default.
		if s.tag == nil && s.digest == nil {
			// The scalar holds the whole reference, so write it whole.
			return []yamledit.Edit{{Node: s.scalar, Value: targetRef.String()}}, nil
		}

		// The version lives beside the repository, so each goes back where it
		// came from. Writing the whole reference into the scalar would leave the
		// sibling to be joined on again, giving "repo:tag:tag".
		edits := []yamledit.Edit{
			{Node: s.scalar, Value: targetRef.Registry + "/" + targetRef.Repository},
		}
		if s.tag != nil {
			edits = append(edits, yamledit.Edit{Node: s.tag, Value: targetRef.Tag, QuoteNumeric: true})
		}
		if s.digest != nil && strings.TrimSpace(s.digest.Value) != "" {
			edits = append(edits, yamledit.Edit{Node: s.digest, Value: "", ForceQuote: true})
		}
		return edits, nil
	}

	var edits []yamledit.Edit

	// With a separate registry key, the host belongs there and the repository
	// key holds only the path. Without one, the repository key carries both.
	repoValue := targetRef.Registry + "/" + targetRef.Repository
	if s.registry != nil {
		edits = append(edits, yamledit.Edit{Node: s.registry, Value: targetRef.Registry})
		repoValue = targetRef.Repository
	}
	edits = append(edits, yamledit.Edit{Node: s.repository, Value: repoValue})

	if s.tag != nil {
		// Numeric-looking tags must stay quoted or YAML will decode them as
		// numbers and "1.20" would render as 1.2.
		edits = append(edits, yamledit.Edit{Node: s.tag, Value: targetRef.Tag, QuoteNumeric: true})
	}

	// The source digest does not name the mirrored copy; blank it so chart
	// templates that guard on it treat it as unset.
	if s.digest != nil && strings.TrimSpace(s.digest.Value) != "" {
		edits = append(edits, yamledit.Edit{Node: s.digest, Value: "", ForceQuote: true})
	}

	return edits, nil
}

// DetectImageDeclarations detects image declarations in YAML content and
// returns them as written.
//
// It is a convenience wrapper over ParseValues for callers that only need the
// list of images. Prefer ParseValues when the file also has to be rewritten,
// since that retains the positions needed to edit it in place.
func DetectImageDeclarations(yamlContent string) ([]string, error) {
	vf, err := ParseValues(yamlContent, "")
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var images []string
	for _, site := range vf.Sites() {
		if original := site.Ref.Original; !seen[original] {
			seen[original] = true
			images = append(images, original)
		}
	}
	return images, nil
}
