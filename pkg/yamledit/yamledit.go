// Package yamledit rewrites individual scalar values in a YAML document while
// leaving the rest of the file byte-for-byte intact.
//
// Re-marshalling a yaml.Node tree would be simpler, but yaml.v3 reindents the
// document and discards blank lines, which mangles hand-maintained files such as
// Helm values.yaml and Chart.yaml. Instead, the node tree is used only to locate
// the scalars to change, and their source text is spliced in place.
package yamledit

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Edit replaces the source text of one scalar node.
type Edit struct {
	// Node is the scalar to replace. Its Line and Column locate the token.
	Node *yaml.Node
	// Value is the new value, unquoted.
	Value string
	// QuoteNumeric quotes the replacement when a bare value would decode as
	// something other than a string, e.g. the tag "1.20" as the number 1.2.
	QuoteNumeric bool
	// ForceQuote always quotes the replacement.
	ForceQuote bool
}

// Apply splices the edits into content. Only the targeted scalars change, so
// comments, indentation and blank lines are preserved.
func Apply(content string, edits []Edit) (string, error) {
	if len(edits) == 0 {
		return content, nil
	}

	lines := strings.Split(content, "\n")

	// Group by line so several replacements on one line stay coherent.
	byLine := make(map[int][]Edit)
	for _, e := range edits {
		if e.Node == nil {
			return "", fmt.Errorf("edit with nil node")
		}
		if e.Node.Style == yaml.LiteralStyle || e.Node.Style == yaml.FoldedStyle {
			// Block scalars span multiple lines; the values we rewrite never are.
			return "", fmt.Errorf("cannot rewrite block scalar at line %d", e.Node.Line)
		}
		idx := e.Node.Line - 1
		if idx < 0 || idx >= len(lines) {
			return "", fmt.Errorf("node line %d out of range", e.Node.Line)
		}
		byLine[idx] = append(byLine[idx], e)
	}

	for idx, lineEdits := range byLine {
		// Apply right to left so earlier columns keep their offsets.
		sortByColumnDesc(lineEdits)

		line := lines[idx]
		for _, e := range lineEdits {
			start, length, err := scalarExtent(line, e.Node)
			if err != nil {
				return "", fmt.Errorf("line %d: %w", e.Node.Line, err)
			}
			line = line[:start] + render(e, e.Node.Style) + line[start+length:]
		}
		lines[idx] = line
	}

	return strings.Join(lines, "\n"), nil
}

func sortByColumnDesc(edits []Edit) {
	for i := 1; i < len(edits); i++ {
		for j := i; j > 0 && edits[j].Node.Column > edits[j-1].Node.Column; j-- {
			edits[j], edits[j-1] = edits[j-1], edits[j]
		}
	}
}

// scalarExtent locates a scalar's token within its source line, returning the
// byte offset it starts at and how many bytes it spans. Surrounding quotes are
// part of the span so they are replaced along with the value.
func scalarExtent(line string, node *yaml.Node) (start, length int, err error) {
	// yaml.v3 reports 1-indexed rune columns.
	runes := []rune(line)
	col := node.Column - 1
	if col < 0 || col > len(runes) {
		return 0, 0, fmt.Errorf("column %d out of range", node.Column)
	}
	start = len(string(runes[:col]))

	rest := line[start:]
	if rest == "" {
		// An absent value (`digest:`) occupies no source text; splice at point.
		return start, 0, nil
	}

	switch rest[0] {
	case '"':
		end := indexClosingDouble(rest)
		if end < 0 {
			return 0, 0, fmt.Errorf("unterminated double-quoted scalar")
		}
		return start, end + 1, nil
	case '\'':
		end := indexClosingSingle(rest)
		if end < 0 {
			return 0, 0, fmt.Errorf("unterminated single-quoted scalar")
		}
		return start, end + 1, nil
	}

	// A plain scalar carries no escapes, so its source text is exactly its
	// value. Using that length is precise wherever the scalar appears, and in
	// particular does not run to the end of the line and swallow the rest of a
	// flow mapping such as {repository: r, tag: t}.
	if !strings.HasPrefix(rest, node.Value) {
		// The only plain scalars that do not appear verbatim are those folded
		// across lines, which none of the values rewritten here ever are.
		return 0, 0, fmt.Errorf("plain scalar does not appear verbatim at line %d, "+
			"it may span multiple lines", node.Line)
	}
	return start, len(node.Value), nil
}

// indexClosingDouble returns the offset of the closing quote of a
// double-quoted scalar starting at offset 0, honouring backslash escapes.
func indexClosingDouble(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// indexClosingSingle returns the offset of the closing quote of a
// single-quoted scalar starting at offset 0. YAML escapes a quote by doubling it.
func indexClosingSingle(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

// render formats a replacement, keeping the original quoting style where there
// was one and adding quotes where a bare value would change meaning.
func render(e Edit, style yaml.Style) string {
	switch style {
	case yaml.DoubleQuotedStyle:
		return strconv.Quote(e.Value)
	case yaml.SingleQuotedStyle:
		return "'" + strings.ReplaceAll(e.Value, "'", "''") + "'"
	}

	if e.ForceQuote || e.Value == "" {
		return strconv.Quote(e.Value)
	}
	if e.QuoteNumeric && NeedsQuoting(e.Value) {
		return strconv.Quote(e.Value)
	}
	return e.Value
}

// NeedsQuoting reports whether a plain scalar would decode as something other
// than the intended string.
func NeedsQuoting(v string) bool {
	if v == "" {
		return true
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseBool(v); err == nil {
		return true
	}
	switch strings.ToLower(v) {
	case "null", "~", "yes", "no", "on", "off":
		return true
	}
	// A leading indicator character would be read as YAML syntax.
	return strings.ContainsAny(v[:1], "!&*?|>%@`{}[],#\"'")
}

// Child returns the value node for key in a mapping node, or nil when the
// mapping has no such key.
func Child(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// Root returns the top-level content node of a parsed document, or nil when the
// document is empty.
func Root(node *yaml.Node) *yaml.Node {
	if node == nil || node.Kind == 0 {
		return nil
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return node.Content[0]
	}
	return node
}
