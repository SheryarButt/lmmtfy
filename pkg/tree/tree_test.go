package tree

import (
	"strings"
	"testing"
)

// renderString is a test helper returning the rendered tree as a string.
func renderString(t *testing.T, roots []*Node, opts Options) string {
	t.Helper()
	var b strings.Builder
	if err := Render(&b, roots, opts); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	return b.String()
}

func TestRenderDrawsConnectors(t *testing.T) {
	root := Chart("cortex", "2.1.0").With(StatusMirrored, "oci://registry.internal/charts")
	root.Add(Image("quay.io/example/app:v1")).With(StatusMirrored, "registry.internal/mirror/app:v1")
	sub := root.Add(Chart("memcached", "6.3.12").With(StatusBundled, ""))
	deep := sub.Add(Chart("common", "2.2.4").With(StatusBundled, ""))
	deep.Add(Image("docker.io/library/busybox:latest")).With(StatusMirrored, "registry.internal/mirror/busybox:latest")

	// A child gets a tee unless it is the last, which gets an elbow; the trunk
	// continues beneath a node only while it still has siblings to come.
	want := strings.Join([]string{
		"[chart] cortex 2.1.0 → oci://registry.internal/charts (mirrored)",
		"├── [image] quay.io/example/app:v1 → registry.internal/mirror/app:v1",
		"└── [chart] memcached 6.3.12 (bundled into parent)",
		"    └── [chart] common 2.2.4 (bundled into parent)",
		"        └── [image] docker.io/library/busybox:latest → registry.internal/mirror/busybox:latest",
		"",
	}, "\n")

	if got := renderString(t, []*Node{root}, Options{}); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderShowsFailuresAndTheirReason(t *testing.T) {
	root := Chart("cortex", "2.1.0").Failed("1 of 3 images could not be copied")
	root.Add(Image("docker.io/bitnami/bitnami-shell:11-debian-11-r95")).Failed("access was denied")
	root.Add(Image("quay.io/example/ok:v1")).With(StatusMirrored, "registry.internal/mirror/ok:v1")

	got := renderString(t, []*Node{root}, Options{})

	if !strings.Contains(got, "(failed: 1 of 3 images could not be copied)") {
		t.Errorf("the chart's failure should be shown:\n%s", got)
	}
	if !strings.Contains(got, "bitnami-shell:11-debian-11-r95 (failed: access was denied)") {
		t.Errorf("the image's reason should be shown:\n%s", got)
	}
	// A success needs no annotation; the arrow already says it.
	if strings.Contains(got, "ok:v1 → registry.internal/mirror/ok:v1 (") {
		t.Errorf("a successful image should carry no annotation:\n%s", got)
	}
}

func TestRenderOmitsRedundantStatusInDryRun(t *testing.T) {
	// The heading above the tree says the run was a dry one, so repeating it on
	// every line only buries the exceptions.
	root := Chart("app", "1.0.0").With(StatusPlanned, "oci://registry.internal/charts")
	root.Add(Image("nginx:1.20")).With(StatusPlanned, "registry.internal/mirror/nginx:1.20")

	got := renderString(t, []*Node{root}, Options{})
	if strings.Contains(got, "nginx:1.20 (would mirror)") {
		t.Errorf("image lines should not repeat the status:\n%s", got)
	}
	// A chart is different: whether it was published is worth stating.
	if !strings.Contains(got, "(would mirror)") {
		t.Errorf("the chart should still report its status:\n%s", got)
	}
}

func TestRenderGroupIsAPlainHeading(t *testing.T) {
	group := Group("Images requested on their own")
	group.Add(Image("nginx:1.20")).With(StatusMirrored, "registry.internal/mirror/nginx:1.20")

	got := renderString(t, []*Node{group}, Options{})
	if !strings.HasPrefix(got, "Images requested on their own:\n") {
		t.Errorf("a group should render as a heading, got:\n%s", got)
	}
	if strings.Contains(got, "[group]") {
		t.Errorf("a group should carry no kind tag:\n%s", got)
	}
}

func TestRenderHideOptions(t *testing.T) {
	root := Chart("app", "1.0.0").With(StatusMirrored, "oci://registry.internal/charts")
	root.Add(Image("nginx:1.20")).With(StatusMirrored, "registry.internal/mirror/nginx:1.20")
	root.Add(Chart("sub", "2.0.0").With(StatusBundled, ""))

	withoutImages := renderString(t, []*Node{root}, Options{HideImages: true})
	if strings.Contains(withoutImages, "nginx") {
		t.Errorf("HideImages should drop image nodes:\n%s", withoutImages)
	}
	if !strings.Contains(withoutImages, "sub 2.0.0") {
		t.Errorf("HideImages should keep charts:\n%s", withoutImages)
	}
	// With the images gone, the remaining chart is the last child and must be
	// drawn as one, rather than pointing at a sibling that is not there.
	if !strings.Contains(withoutImages, "└── [chart] sub 2.0.0") {
		t.Errorf("the last visible child should get an elbow:\n%s", withoutImages)
	}

	withoutTargets := renderString(t, []*Node{root}, Options{HideTargets: true})
	if strings.Contains(withoutTargets, "→") {
		t.Errorf("HideTargets should drop the arrow:\n%s", withoutTargets)
	}

	withoutStatus := renderString(t, []*Node{root}, Options{HideStatus: true})
	if strings.Contains(withoutStatus, "bundled into parent") {
		t.Errorf("HideStatus should drop annotations:\n%s", withoutStatus)
	}
}

func TestRenderSeparatesRootsByABlankLine(t *testing.T) {
	a := Chart("a", "1.0.0").With(StatusMirrored, "")
	b := Chart("b", "1.0.0").With(StatusMirrored, "")

	got := renderString(t, []*Node{a, b}, Options{})
	if !strings.Contains(got, "\n\n[chart] b") {
		t.Errorf("roots should be separated by a blank line:\n%s", got)
	}
}

func TestSortChildrenIsStableAndPutsChartsFirst(t *testing.T) {
	// Images are copied concurrently, so the order they finish in is not
	// reproducible; the tree has to impose one.
	root := Chart("root", "1.0.0")
	root.Add(Image("z/image:v1"))
	root.Add(Chart("b-chart", "1.0.0"))
	root.Add(Image("a/image:v1"))
	root.Add(Chart("a-chart", "1.0.0"))

	root.SortChildren()

	var order []string
	for _, child := range root.Children {
		order = append(order, string(child.Kind)+":"+child.Name)
	}
	want := []string{"chart:a-chart", "chart:b-chart", "image:a/image:v1", "image:z/image:v1"}
	for i := range want {
		if order[i] != want[i] {
			t.Errorf("order = %v, want %v", order, want)
			break
		}
	}
}

func TestTallyCountsDistinctImagesOnce(t *testing.T) {
	// One image referenced by several charts is copied once, so it counts once.
	root := Chart("parent", "1.0.0")
	root.Add(Image("shared:v1")).With(StatusMirrored, "t/shared:v1")
	sub := root.Add(Chart("sub", "1.0.0"))
	sub.Add(Image("shared:v1")).With(StatusMirrored, "t/shared:v1")
	sub.Add(Image("other:v1")).Failed("access was denied")

	counts := Tally([]*Node{root})

	if counts.Charts != 2 {
		t.Errorf("Charts = %d, want 2", counts.Charts)
	}
	if counts.Images != 3 {
		t.Errorf("Images = %d, want 3 references", counts.Images)
	}
	if counts.Distinct != 2 {
		t.Errorf("Distinct = %d, want 2", counts.Distinct)
	}
	if counts.Failed() != 1 || counts.FailedImages != 1 {
		t.Errorf("Failed = %d (%d images), want 1 image", counts.Failed(), counts.FailedImages)
	}
}

func TestTallyIgnoresGroupHeadings(t *testing.T) {
	// A heading is not a chart, and counting it would overstate the run.
	group := Group("Images requested on their own")
	group.Add(Image("nginx:1.20")).With(StatusMirrored, "t/nginx:1.20")

	if counts := Tally([]*Node{group}); counts.Charts != 0 {
		t.Errorf("Charts = %d, want 0", counts.Charts)
	}
}

func TestRenderEmptyForestWritesNothing(t *testing.T) {
	if got := renderString(t, nil, Options{}); got != "" {
		t.Errorf("expected no output, got %q", got)
	}
}
