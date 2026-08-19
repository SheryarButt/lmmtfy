package image

import (
	"fmt"
	"strings"
)

// defaultRegistry is assumed when an image reference carries no registry host.
const defaultRegistry = "docker.io"

// officialNamespace is the implicit namespace Docker Hub gives to official
// single-segment images, e.g. "nginx" is really "library/nginx".
const officialNamespace = "library"

// ImageReference represents a container image reference.
//
// Repository is always the fully normalized path within Registry, so
// "nginx" parses to Registry "docker.io" and Repository "library/nginx".
type ImageReference struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
	Original   string
}

// ParseImageReference parses an image reference string into components.
func ParseImageReference(imageRef string) (*ImageReference, error) {
	original := strings.TrimSpace(imageRef)
	if original == "" {
		return nil, fmt.Errorf("empty image reference")
	}

	ref := &ImageReference{Original: original}
	rest := original

	// A digest, if present, always terminates the reference.
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		ref.Digest = rest[at+1:]
		rest = rest[:at]
		if ref.Digest == "" {
			return nil, fmt.Errorf("invalid image reference with empty digest: %s", original)
		}
	}

	// Split the registry off first so a registry port (localhost:5000/nginx)
	// is never mistaken for a tag.
	var host string
	if slash := strings.Index(rest, "/"); slash >= 0 {
		candidate := rest[:slash]
		if isRegistryHost(candidate) {
			host = candidate
			rest = rest[slash+1:]
		}
	}

	// Whatever colon remains now belongs to the tag.
	if colon := strings.LastIndex(rest, ":"); colon >= 0 {
		ref.Tag = rest[colon+1:]
		rest = rest[:colon]
		if ref.Tag == "" {
			return nil, fmt.Errorf("invalid image reference with empty tag: %s", original)
		}
	}

	if rest == "" {
		return nil, fmt.Errorf("invalid image reference, no repository: %s", original)
	}

	if host == "" {
		host = defaultRegistry
	}
	ref.Registry = host

	// Docker Hub official images live under an implicit "library" namespace.
	if ref.Registry == defaultRegistry && !strings.Contains(rest, "/") {
		rest = officialNamespace + "/" + rest
	}
	ref.Repository = rest

	if ref.Tag == "" && ref.Digest == "" {
		ref.Tag = "latest"
	}

	return ref, nil
}

// isRegistryHost reports whether a leading path segment is a registry host
// rather than a Docker Hub namespace. Hosts are distinguished by a dot
// (a domain), a colon (a port), or being exactly "localhost".
func isRegistryHost(segment string) bool {
	return strings.Contains(segment, ".") ||
		strings.Contains(segment, ":") ||
		segment == "localhost"
}

// String returns the full image reference, preserving both tag and digest.
func (r *ImageReference) String() string {
	result := r.Registry + "/" + r.Repository
	if r.Tag != "" {
		result += ":" + r.Tag
	}
	if r.Digest != "" {
		result += "@" + r.Digest
	}
	return result
}

// PullRef returns the canonical reference to fetch this image by. A digest, when
// present, identifies the content exactly and takes precedence over the tag.
func (r *ImageReference) PullRef() string {
	if r.Digest != "" {
		return r.Registry + "/" + r.Repository + "@" + r.Digest
	}
	return r.Registry + "/" + r.Repository + ":" + r.Tag
}

// TargetRepository returns the repository path this image mirrors to, relative
// to the target registry.
//
// The source path is flattened to its last segment so the result fits registries
// that permit only a single level of nesting below the namespace (Docker Hub's
// "user/repo"). Flattening can collide — quay.io/prometheus/prometheus and
// docker.io/library/prometheus both yield "prometheus" — so callers mirroring a
// set of images should check for collisions with DetectTargetCollisions.
func (r *ImageReference) TargetRepository() string {
	path := r.Repository
	if slash := strings.LastIndex(path, "/"); slash >= 0 {
		path = path[slash+1:]
	}
	return path
}

// TargetTag returns the tag this image is published under in the target
// registry. Digest-only sources have no tag to reuse, so the digest is
// rendered into a valid tag ("sha256:abc" becomes "sha256-abc").
func (r *ImageReference) TargetTag() string {
	if r.Tag != "" {
		return r.Tag
	}
	return strings.ReplaceAll(r.Digest, ":", "-")
}

// ToTarget converts the image reference to its mirrored location under
// targetRegistry.
//
// The source digest is deliberately not carried over: a digest names specific
// manifest bytes, and the mirrored copy is addressed by tag in the target
// registry. Where the copy preserves the manifest byte-for-byte (skopeo) the
// digest is unchanged anyway and needs no restating.
func (r *ImageReference) ToTarget(targetRegistry string) string {
	return strings.TrimSuffix(targetRegistry, "/") + "/" + r.TargetRepository() + ":" + r.TargetTag()
}

// DetectTargetCollisions reports source images that would flatten onto the same
// target repository and tag, which would silently overwrite one another.
// The returned map is keyed by the colliding target, listing every source
// that maps to it; it is empty when all targets are distinct.
func DetectTargetCollisions(refs []*ImageReference, targetRegistry string) map[string][]string {
	byTarget := make(map[string][]string)
	for _, ref := range refs {
		target := ref.ToTarget(targetRegistry)
		byTarget[target] = append(byTarget[target], ref.String())
	}

	collisions := make(map[string][]string)
	for target, sources := range byTarget {
		if len(unique(sources)) > 1 {
			collisions[target] = unique(sources)
		}
	}
	return collisions
}

func unique(values []string) []string {
	seen := make(map[string]bool, len(values))
	var out []string
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
