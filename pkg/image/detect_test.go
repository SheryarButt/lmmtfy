package image

import (
	"strings"
	"testing"
)

func TestParseValuesDetectsAllDeclarationForms(t *testing.T) {
	values := `# a scalar declaration
image: nginx:1.20

sidecar:
  image: busybox:latest

server:
  # repository and tag as separate keys
  image:
    repository: quay.io/prometheus/prometheus
    tag: v2.48.0

exporter:
  # registry, repository and tag as separate keys
  image:
    registry: docker.io
    repository: bitnami/memcached-exporter
    tag: 0.11.2-debian-11-r0

pinned:
  image:
    repository: quay.io/example/pinned
    tag: v1
    digest: sha256:abcd1234
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}

	want := map[string]string{
		"image":          "docker.io/library/nginx:1.20",
		"sidecar.image":  "docker.io/library/busybox:latest",
		"server.image":   "quay.io/prometheus/prometheus:v2.48.0",
		"exporter.image": "docker.io/bitnami/memcached-exporter:0.11.2-debian-11-r0",
		"pinned.image":   "quay.io/example/pinned:v1@sha256:abcd1234",
	}

	got := make(map[string]string)
	for _, site := range vf.Sites() {
		got[site.Path] = site.Ref.String()
	}

	if len(got) != len(want) {
		t.Errorf("found %d declarations, want %d: %v", len(got), len(want), got)
	}
	for path, expected := range want {
		if got[path] != expected {
			t.Errorf("%s = %q, want %q", path, got[path], expected)
		}
	}
}

func TestParseValuesEmptyTagUsesAppVersion(t *testing.T) {
	values := `server:
  image:
    repository: quay.io/prometheus/prometheus
    # if not set the appVersion from Chart.yaml is used
    tag: ""
`

	vf, err := ParseValues(values, "v2.48.0")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if len(vf.Sites()) != 1 {
		t.Fatalf("expected 1 declaration, got %d", len(vf.Sites()))
	}
	if got, want := vf.Sites()[0].Ref.Tag, "v2.48.0"; got != want {
		t.Errorf("Tag = %q, want %q", got, want)
	}
}

func TestParseValuesEmptyTagWithoutAppVersionFallsBackToLatest(t *testing.T) {
	vf, err := ParseValues("image:\n  repository: example/app\n  tag: \"\"\n", "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if len(vf.Sites()) != 1 {
		t.Fatalf("expected 1 declaration, got %d", len(vf.Sites()))
	}
	if got, want := vf.Sites()[0].Ref.Tag, "latest"; got != want {
		t.Errorf("Tag = %q, want %q", got, want)
	}
}

func TestParseValuesIgnoresNonDeclarations(t *testing.T) {
	// A structured image mapping spanning lines must not swallow the following
	// key, and templated or absent values are not literal images.
	values := `image:
  pullPolicy: IfNotPresent

templated:
  image: "{{ .Values.global.registry }}/app:v1"

templatedRepo:
  image:
    repository: "{{ .Values.repo }}"
    tag: v1

empty:
  image: ""
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if len(vf.Sites()) != 0 {
		var paths []string
		for _, s := range vf.Sites() {
			paths = append(paths, s.Path+"="+s.Ref.String())
		}
		t.Errorf("expected no declarations, got: %s", strings.Join(paths, ", "))
	}
}

func TestRewritePreservesFormattingAndComments(t *testing.T) {
	values := `## Server settings
##
server:
  image:
    repository: quay.io/prometheus/prometheus   # upstream
    tag: ""
    digest: ""
    pullPolicy: IfNotPresent

  # unrelated setting that must not move
  replicas: 2

sidecar:
  image: busybox:1.36
`

	vf, err := ParseValues(values, "v2.48.0")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}

	targets := make(map[string]string)
	for _, site := range vf.Sites() {
		targets[site.Ref.String()] = site.Ref.ToTarget("registry.internal/mirror")
	}

	got, err := vf.Rewrite(targets)
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}

	want := `## Server settings
##
server:
  image:
    repository: registry.internal/mirror/prometheus   # upstream
    tag: "v2.48.0"
    digest: ""
    pullPolicy: IfNotPresent

  # unrelated setting that must not move
  replicas: 2

sidecar:
  image: registry.internal/mirror/busybox:1.36
`

	if got != want {
		t.Errorf("Rewrite produced unexpected output:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRewriteSplitsRegistryWhenDeclared(t *testing.T) {
	// With a registry key present, the host belongs there rather than being
	// folded into the repository.
	values := `image:
  registry: docker.io
  repository: bitnami/memcached-exporter
  tag: 0.11.2
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}

	site := vf.Sites()[0]
	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): site.Ref.ToTarget("registry.internal/mirror"),
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}

	// 0.11.2 is not a valid YAML number, so it already reads as a string and is
	// left exactly as the author wrote it.
	want := `image:
  registry: registry.internal
  repository: mirror/memcached-exporter
  tag: 0.11.2
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewriteQuotesNumericTags(t *testing.T) {
	// An unquoted 1.20 would decode as the number 1.2 and render as "1.2".
	vf, err := ParseValues("image:\n  repository: example/app\n  tag: 9.9\n", "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]

	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): "registry.internal/mirror/app:1.20",
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}
	if !strings.Contains(got, `tag: "1.20"`) {
		t.Errorf("expected the numeric tag to be quoted, got:\n%s", got)
	}
}

func TestRewriteClearsDigest(t *testing.T) {
	// The source digest does not name the mirrored copy, so it is cleared rather
	// than carried over where it would no longer resolve.
	values := `image:
  repository: quay.io/example/app
  tag: v1
  digest: sha256:abcd1234
`
	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]

	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): site.Ref.ToTarget("registry.internal/mirror"),
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}
	if !strings.Contains(got, `digest: ""`) {
		t.Errorf("expected the digest to be cleared, got:\n%s", got)
	}
}

func TestRewriteLeavesUnmappedDeclarationsAlone(t *testing.T) {
	values := "image: nginx:1.20\nother:\n  image: busybox:latest\n"
	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}

	// Only the first declaration has a target.
	got, err := vf.Rewrite(map[string]string{
		"docker.io/library/nginx:1.20": "registry.internal/mirror/nginx:1.20",
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}
	if !strings.Contains(got, "image: registry.internal/mirror/nginx:1.20") {
		t.Errorf("mapped declaration was not rewritten:\n%s", got)
	}
	if !strings.Contains(got, "image: busybox:latest") {
		t.Errorf("unmapped declaration should have been left alone:\n%s", got)
	}
}

func TestReconcileWithRenderedCorrectsTemplatedTags(t *testing.T) {
	// A chart defaulting an empty tag to "v" + appVersion deploys v2.10.1 while
	// values.yaml alone only shows 2.10.1.
	values := `image:
  registry: registry.k8s.io
  repository: kube-state-metrics/kube-state-metrics
  tag: ""
`
	vf, err := ParseValues(values, "2.10.1")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if got := vf.Sites()[0].Ref.Tag; got != "2.10.1" {
		t.Fatalf("precondition: Tag = %q, want 2.10.1", got)
	}

	corrections := vf.ReconcileWithRendered(map[string][]string{
		"registry.k8s.io/kube-state-metrics/kube-state-metrics": {"v2.10.1"},
	})

	if len(corrections) != 1 {
		t.Errorf("expected 1 correction, got %v", corrections)
	}
	if got, want := vf.Sites()[0].Ref.Tag, "v2.10.1"; got != want {
		t.Errorf("Tag = %q, want %q", got, want)
	}
}

func TestReconcileWithRenderedLeavesAmbiguousAndMatchingTagsAlone(t *testing.T) {
	values := `a:
  image: example/one:v1
b:
  image: example/two:v1
`
	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}

	corrections := vf.ReconcileWithRendered(map[string][]string{
		// Already agrees, so nothing to do.
		"docker.io/example/one": {"v1"},
		// Renders under several tags, so which one this declaration produces is
		// not determined.
		"docker.io/example/two": {"v2", "v3"},
	})

	if len(corrections) != 0 {
		t.Errorf("expected no corrections, got %v", corrections)
	}
	for _, site := range vf.Sites() {
		if site.Ref.Tag != "v1" {
			t.Errorf("%s tag = %q, want v1", site.Path, site.Ref.Tag)
		}
	}
}

func TestParseValuesRejectsMalformedDeclaration(t *testing.T) {
	if _, err := ParseValues("image: \"repo@\"\n", ""); err == nil {
		t.Error("expected an error for a malformed image reference")
	}
}

func TestDetectImageDeclarationsReportsReferencesAsWritten(t *testing.T) {
	values := `image: nginx:1.20
server:
  image:
    repository: quay.io/prometheus/prometheus
    tag: v2.48.0
`
	images, err := DetectImageDeclarations(values)
	if err != nil {
		t.Fatalf("DetectImageDeclarations failed: %v", err)
	}

	want := []string{"nginx:1.20", "quay.io/prometheus/prometheus:v2.48.0"}
	if len(images) != len(want) {
		t.Fatalf("got %v, want %v", images, want)
	}
	for i := range want {
		if images[i] != want[i] {
			t.Errorf("images[%d] = %q, want %q", i, images[i], want[i])
		}
	}
}

func TestParseValuesSplitImageAndTag(t *testing.T) {
	// Some charts hold the repository in the image value and the tag beside it,
	// joining them in the template as {{ .Values.etcd.image }}:{{ .Values.etcd.tag }}.
	values := `etcd:
  enabled: true
  image: quay.io/coreos/etcd
  tag: v3.5.28
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if len(vf.Sites()) != 1 {
		t.Fatalf("expected 1 declaration, got %d", len(vf.Sites()))
	}
	if got, want := vf.Sites()[0].Ref.String(), "quay.io/coreos/etcd:v3.5.28"; got != want {
		t.Errorf("Ref = %q, want %q", got, want)
	}
}

func TestParseValuesSplitEmptyTagUsesAppVersion(t *testing.T) {
	values := `kcp:
  image: ghcr.io/kcp-dev/kcp
  # determined by the chart appVersion by default
  tag: ""
`

	vf, err := ParseValues(values, "0.32.3")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if got, want := vf.Sites()[0].Ref.Tag, "0.32.3"; got != want {
		t.Errorf("Tag = %q, want %q", got, want)
	}
}

func TestParseValuesSplitDigestSibling(t *testing.T) {
	values := `app:
  image: quay.io/example/app
  digest: sha256:abcd1234
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if got := vf.Sites()[0].Ref.Digest; got != "sha256:abcd1234" {
		t.Errorf("Digest = %q, want sha256:abcd1234", got)
	}
}

func TestParseValuesIgnoresASiblingTagWhenTheScalarHasOne(t *testing.T) {
	// Joining a second version would give "repo:a:b", so a scalar that already
	// names one is taken as complete.
	values := `app:
  image: quay.io/example/app:v1
  tag: v2
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if got, want := vf.Sites()[0].Ref.String(), "quay.io/example/app:v1"; got != want {
		t.Errorf("Ref = %q, want %q", got, want)
	}
}

func TestParseValuesRegistryPortIsNotASiblingCandidate(t *testing.T) {
	// A colon before the last slash is a port, so the sibling tag still applies.
	values := `app:
  image: localhost:5000/example/app
  tag: v9
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]
	if site.Ref.Registry != "localhost:5000" {
		t.Errorf("Registry = %q, want localhost:5000", site.Ref.Registry)
	}
	if site.Ref.Tag != "v9" {
		t.Errorf("Tag = %q, want v9", site.Ref.Tag)
	}
}

func TestRewriteSplitFormWritesEachPartBack(t *testing.T) {
	// Writing the whole reference into the scalar would leave the sibling to be
	// joined on again, producing "repo:tag:tag" and a chart that cannot pull.
	values := `etcd:
  enabled: true
  image: quay.io/coreos/etcd    # upstream
  tag: v3.5.28
`

	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]

	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): site.Ref.ToTarget("registry.internal/mirror"),
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}

	want := `etcd:
  enabled: true
  image: registry.internal/mirror/etcd    # upstream
  tag: v3.5.28
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewriteSplitFormFillsAnEmptyTag(t *testing.T) {
	values := `kcp:
  image: ghcr.io/kcp-dev/kcp
  tag: ""
`
	vf, err := ParseValues(values, "0.32.3")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]

	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): site.Ref.ToTarget("registry.internal/mirror"),
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}

	want := `kcp:
  image: registry.internal/mirror/kcp
  tag: "0.32.3"
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewriteSplitFormClearsTheDigest(t *testing.T) {
	values := `app:
  image: quay.io/example/app
  tag: v1
  digest: sha256:abcd1234
`
	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	site := vf.Sites()[0]

	got, err := vf.Rewrite(map[string]string{
		site.Ref.String(): site.Ref.ToTarget("registry.internal/mirror"),
	})
	if err != nil {
		t.Fatalf("Rewrite failed: %v", err)
	}
	if !strings.Contains(got, `digest: ""`) {
		t.Errorf("expected the digest to be cleared:\n%s", got)
	}
	if !strings.Contains(got, "image: registry.internal/mirror/app\n") {
		t.Errorf("the scalar should hold the repository alone:\n%s", got)
	}
}

func TestParseValuesIgnoresTemplatedSiblingTag(t *testing.T) {
	// A templated tag is not known until install time, so the reference falls
	// back to what the scalar alone says.
	values := `app:
  image: quay.io/example/app
  tag: "{{ .Values.global.tag }}"
`
	vf, err := ParseValues(values, "")
	if err != nil {
		t.Fatalf("ParseValues failed: %v", err)
	}
	if got, want := vf.Sites()[0].Ref.Tag, "latest"; got != want {
		t.Errorf("Tag = %q, want %q", got, want)
	}
}
