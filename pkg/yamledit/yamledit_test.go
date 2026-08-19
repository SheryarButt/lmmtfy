package yamledit

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// scalarAt parses content and returns the value node at the given mapping path.
func scalarAt(t *testing.T, content string, path ...string) (*yaml.Node, *yaml.Node) {
	t.Helper()

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("failed to parse: %v", err)
	}
	node := Root(&doc)
	if node == nil {
		t.Fatal("document is empty")
	}

	root := node
	for _, key := range path {
		child := Child(node, key)
		if child == nil {
			t.Fatalf("no such key: %s", key)
		}
		node = child
	}
	return root, node
}

func TestApplyPreservesEverythingElse(t *testing.T) {
	content := `# leading comment

server:
  # nested comment
  repository: quay.io/example/app    # trailing comment
  replicas: 3

other: untouched
`

	_, node := scalarAt(t, content, "server", "repository")
	got, err := Apply(content, []Edit{{Node: node, Value: "registry.internal/mirror/app"}})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	want := `# leading comment

server:
  # nested comment
  repository: registry.internal/mirror/app    # trailing comment
  replicas: 3

other: untouched
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestApplyKeepsQuotingStyle(t *testing.T) {
	tests := []struct {
		name    string
		content string
		value   string
		want    string
	}{
		{
			name:    "double quoted stays double quoted",
			content: `tag: "v1.0"` + "\n",
			value:   "v2.0",
			want:    `tag: "v2.0"` + "\n",
		},
		{
			name:    "single quoted stays single quoted",
			content: "tag: 'v1.0'\n",
			value:   "v2.0",
			want:    "tag: 'v2.0'\n",
		},
		{
			name:    "plain stays plain when unambiguous",
			content: "tag: v1.0\n",
			value:   "v2.0",
			want:    "tag: v2.0\n",
		},
		{
			name:    "empty double quoted value is replaced",
			content: `tag: ""` + "\n",
			value:   "v2.48.0",
			want:    `tag: "v2.48.0"` + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, node := scalarAt(t, tt.content, "tag")
			got, err := Apply(tt.content, []Edit{{Node: node, Value: tt.value}})
			if err != nil {
				t.Fatalf("Apply failed: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyQuotesValuesThatWouldChangeMeaning(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		// Unquoted 1.20 decodes as the number 1.2.
		{name: "float-like", value: "1.20", want: `tag: "1.20"` + "\n"},
		{name: "integer-like", value: "8", want: `tag: "8"` + "\n"},
		{name: "boolean-like", value: "true", want: `tag: "true"` + "\n"},
		{name: "yes", value: "yes", want: `tag: "yes"` + "\n"},
		{name: "empty", value: "", want: `tag: ""` + "\n"},
		{name: "plain string is left bare", value: "v1.20", want: "tag: v1.20\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := "tag: placeholder\n"
			_, node := scalarAt(t, content, "tag")
			got, err := Apply(content, []Edit{{Node: node, Value: tt.value, QuoteNumeric: true}})
			if err != nil {
				t.Fatalf("Apply failed: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyHandlesSeveralEditsOnOneLine(t *testing.T) {
	// Flow mappings put multiple scalars on a single line; replacements must not
	// disturb one another's offsets.
	content := "image: {repository: old-repo, tag: old-tag}\n"

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("failed to parse: %v", err)
	}
	mapping := Child(Root(&doc), "image")

	edits := []Edit{
		{Node: Child(mapping, "repository"), Value: "new-repository-that-is-longer"},
		{Node: Child(mapping, "tag"), Value: "v2"},
	}

	got, err := Apply(content, edits)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	want := "image: {repository: new-repository-that-is-longer, tag: v2}\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestApplyRejectsBlockScalars(t *testing.T) {
	content := "script: |\n  line one\n  line two\n"
	_, node := scalarAt(t, content, "script")

	if _, err := Apply(content, []Edit{{Node: node, Value: "x"}}); err == nil {
		t.Error("expected an error for a block scalar")
	}
}

func TestApplyWithNoEditsReturnsInputUnchanged(t *testing.T) {
	content := "a: 1\nb: 2\n"
	got, err := Apply(content, nil)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if got != content {
		t.Errorf("got %q, want %q", got, content)
	}
}

func TestApplyRejectsNilNode(t *testing.T) {
	if _, err := Apply("a: 1\n", []Edit{{Value: "x"}}); err == nil {
		t.Error("expected an error for a nil node")
	}
}

func TestApplyReplacesAbsentValue(t *testing.T) {
	// A key with no value has an empty scalar to splice into.
	content := "digest:\nother: keep\n"
	_, node := scalarAt(t, content, "digest")

	got, err := Apply(content, []Edit{{Node: node, Value: "sha256:abc", ForceQuote: true}})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	want := "digest:\"sha256:abc\"\nother: keep\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNeedsQuoting(t *testing.T) {
	quoted := []string{"", "1.20", "8", "true", "false", "null", "~", "yes", "no", "on", "off", "*star", "&anchor", "#hash"}
	for _, v := range quoted {
		if !NeedsQuoting(v) {
			t.Errorf("NeedsQuoting(%q) = false, want true", v)
		}
	}

	bare := []string{"v1.20", "0.11.2", "latest", "1.20-debian-11-r0", "sha256-abcd"}
	for _, v := range bare {
		if NeedsQuoting(v) {
			t.Errorf("NeedsQuoting(%q) = true, want false", v)
		}
	}
}

func TestRootAndChild(t *testing.T) {
	if Root(nil) != nil {
		t.Error("Root(nil) should be nil")
	}
	var empty yaml.Node
	if Root(&empty) != nil {
		t.Error("Root of an empty document should be nil")
	}
	if Child(nil, "a") != nil {
		t.Error("Child of nil should be nil")
	}

	_, node := scalarAt(t, "a:\n  b: c\n", "a")
	if Child(node, "missing") != nil {
		t.Error("Child of a missing key should be nil")
	}
}
