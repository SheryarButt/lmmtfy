// Package tree models what a mirroring run touched — charts, the charts they
// depend on, and the images each references — and renders it as an indented
// tree, so a whole run can be taken in at a glance.
package tree

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Kind distinguishes the sorts of thing a tree holds.
type Kind string

const (
	// KindChart is a Helm chart, either a requested one or a dependency.
	KindChart Kind = "chart"
	// KindImage is a container image a chart references.
	KindImage Kind = "image"
	// KindGroup is a heading that gathers nodes belonging to no chart, such as
	// the images requested on their own. It is not a thing that was mirrored.
	KindGroup Kind = "group"
)

// Status is what became of a node.
type Status string

const (
	// StatusMirrored means the image was copied, or the chart published.
	StatusMirrored Status = "mirrored"
	// StatusPlanned means a dry run resolved it without copying anything.
	StatusPlanned Status = "would mirror"
	// StatusFailed means it could not be mirrored.
	StatusFailed Status = "failed"
	// StatusBundled means a dependency travels inside its parent rather than
	// being published in its own right.
	StatusBundled Status = "bundled into parent"
	// StatusRevisited means the node was reached again through another path and
	// is not expanded a second time.
	StatusRevisited Status = "already mirrored"
	// StatusUnknown is the zero value, for nodes whose outcome is not recorded,
	// as when a tree is built only to be inspected.
	StatusUnknown Status = ""
)

// Node is one chart or image in the tree.
type Node struct {
	Kind Kind
	// Name is the chart name, or the source reference of an image.
	Name string
	// Version is the chart version. Images carry their tag in Name.
	Version string
	// Target is where an image or chart was mirrored to, when it was.
	Target string
	// Status is what became of this node.
	Status Status
	// Note adds context, such as why a node failed.
	Note string

	Children []*Node
}

// Chart builds a chart node.
func Chart(name, version string) *Node {
	return &Node{Kind: KindChart, Name: name, Version: version}
}

// Image builds an image node.
func Image(source string) *Node {
	return &Node{Kind: KindImage, Name: source}
}

// Group builds a heading node, which gathers children without itself being
// something that was mirrored.
func Group(title string) *Node {
	return &Node{Kind: KindGroup, Name: title}
}

// Add appends a child and returns it, so a tree can be built inline.
func (n *Node) Add(child *Node) *Node {
	n.Children = append(n.Children, child)
	return child
}

// With records an outcome and returns the node.
func (n *Node) With(status Status, target string) *Node {
	n.Status = status
	n.Target = target
	return n
}

// Failed records a failure and its reason.
func (n *Node) Failed(reason string) *Node {
	n.Status = StatusFailed
	n.Note = reason
	return n
}

// SortChildren orders children so a tree is stable between runs: charts before
// images, then by name. Images are mirrored concurrently, so the order they
// complete in is not reproducible.
func (n *Node) SortChildren() {
	sort.SliceStable(n.Children, func(i, j int) bool {
		a, b := n.Children[i], n.Children[j]
		if a.Kind != b.Kind {
			return a.Kind == KindChart
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Version < b.Version
	})
	for _, child := range n.Children {
		child.SortChildren()
	}
}

// Counts tallies a subtree.
type Counts struct {
	// Charts is how many charts appear, at any depth.
	Charts int
	// Images is how many image references appear, counting repeats.
	Images int
	// Distinct is how many different images appear.
	Distinct int
	// FailedCharts and FailedImages count what could not be mirrored.
	FailedCharts int
	FailedImages int
}

// Failed is how many nodes could not be mirrored.
func (c Counts) Failed() int { return c.FailedCharts + c.FailedImages }

// Tally counts the nodes beneath and including n, counting each distinct image
// once however many charts reference it.
func Tally(roots []*Node) Counts {
	var counts Counts
	seen := make(map[string]bool)

	var walk func(*Node)
	walk = func(n *Node) {
		failed := n.Status == StatusFailed
		switch n.Kind {
		case KindChart:
			counts.Charts++
			if failed {
				counts.FailedCharts++
			}
		case KindImage:
			counts.Images++
			if !seen[n.Name] {
				seen[n.Name] = true
				counts.Distinct++
			}
			if failed {
				counts.FailedImages++
			}
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	for _, root := range roots {
		walk(root)
	}
	return counts
}

// Options controls rendering.
type Options struct {
	// HideImages leaves image nodes out, showing only the chart structure.
	HideImages bool
	// HideTargets omits where each image was mirrored to, which is noise when
	// nothing was mirrored.
	HideTargets bool
	// HideStatus omits outcomes, for inspecting a chart rather than reporting a
	// run.
	HideStatus bool
}

// Connectors are the box-drawing pieces the tree is assembled from, matching
// what tree(1) produces: a child is introduced by a tee, or an elbow when it is
// the last of its parent, and the space beneath it is bridged by a pipe for as
// long as further siblings are still to come.
const (
	tee        = "├── "
	elbow      = "└── "
	pipe       = "│   "
	blankSpace = "    "
)

// Render writes the tree. Roots are printed flush left, with their descendants
// connected beneath them.
func Render(w io.Writer, roots []*Node, opts Options) error {
	roots = visible(roots, opts)

	for i, root := range roots {
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if err := render(w, root, "", true, true, opts); err != nil {
			return err
		}
	}
	return nil
}

// render prints one node and everything beneath it.
//
// prefix is the indentation inherited from the ancestors, last says whether this
// node is the final child of its parent, and root suppresses the connector for a
// node that has no parent to connect to.
func render(w io.Writer, n *Node, prefix string, last, root bool, opts Options) error {
	line := prefix
	if !root {
		if last {
			line += elbow
		} else {
			line += tee
		}
	}
	if _, err := fmt.Fprintln(w, line+n.label(opts)); err != nil {
		return err
	}

	// The indentation for this node's own children continues the trunk only
	// while it still has siblings below it.
	childPrefix := prefix
	if !root {
		if last {
			childPrefix += blankSpace
		} else {
			childPrefix += pipe
		}
	}

	children := visible(n.Children, opts)
	for i, child := range children {
		if err := render(w, child, childPrefix, i == len(children)-1, false, opts); err != nil {
			return err
		}
	}
	return nil
}

// visible drops the nodes the options exclude.
//
// The set has to be settled before anything is drawn: which connector a node
// gets depends on whether it is the last of its siblings, and a hidden sibling
// would otherwise leave an elbow pointing at nothing.
func visible(nodes []*Node, opts Options) []*Node {
	if !opts.HideImages {
		return nodes
	}

	kept := make([]*Node, 0, len(nodes))
	for _, n := range nodes {
		if n.Kind != KindImage {
			kept = append(kept, n)
		}
	}
	return kept
}

// label renders one node: what it is, what it is called, and what became of it.
func (n *Node) label(opts Options) string {
	var b strings.Builder

	// A heading is not one of the things being reported on, so it carries no
	// kind tag and no outcome.
	if n.Kind == KindGroup {
		return n.Name + ":"
	}

	fmt.Fprintf(&b, "[%s] %s", n.Kind, n.Name)
	if n.Version != "" {
		b.WriteString(" " + n.Version)
	}

	if n.Target != "" && !opts.HideTargets {
		b.WriteString(" → " + n.Target)
	}

	if !opts.HideStatus {
		if annotation := n.annotation(); annotation != "" {
			b.WriteString(" (" + annotation + ")")
		}
	}
	return b.String()
}

// annotation is the parenthesised suffix describing the outcome. A plain
// success on an image is left unsaid: the arrow to its target already shows it,
// and repeating it on every line buries the exceptions.
func (n *Node) annotation() string {
	switch n.Status {
	case StatusUnknown:
		return n.Note
	case StatusMirrored, StatusPlanned:
		// The arrow to the target already shows that it was mirrored, and the
		// heading above says whether the run was real; repeating it on every
		// line only buries the exceptions.
		if n.Kind == KindImage && n.Target != "" {
			return n.Note
		}
	case StatusFailed:
		if n.Note != "" {
			return string(StatusFailed) + ": " + n.Note
		}
	}

	if n.Note != "" {
		return string(n.Status) + ": " + n.Note
	}
	return string(n.Status)
}
