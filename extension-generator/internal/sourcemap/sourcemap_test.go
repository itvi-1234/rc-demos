package sourcemap

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// documents reads every YAML document of text.
func documents(t *testing.T, text string) []*yaml.Node {
	t.Helper()
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var found []*yaml.Node
	for {
		var document yaml.Node
		if err := decoder.Decode(&document); err != nil {
			break
		}
		found = append(found, document.Content[0])
	}
	return found
}

// lookup follows keys and list indexes ("0", "1") from node and returns the last key and value.
func lookup(t *testing.T, node *yaml.Node, path ...string) (key, value *yaml.Node) {
	t.Helper()
	value = node
	for _, step := range path {
		switch value.Kind {
		case yaml.MappingNode:
			found := false
			for i := 0; i+1 < len(value.Content); i += 2 {
				if value.Content[i].Value == step {
					key, value, found = value.Content[i], value.Content[i+1], true
					break
				}
			}
			if !found {
				t.Fatalf("no key %s", step)
			}
		case yaml.SequenceNode:
			index := int(step[0] - '0')
			key, value = nil, value.Content[index]
		default:
			t.Fatalf("cannot follow %s", step)
		}
	}
	return key, value
}

func TestSpan(t *testing.T) {
	text := strings.Join([]string{
		"name: one", // 1
		"spec:",     // 2
		"  size: 3", // 3
		"  # a comment",
		"  tags:", // 5
		"    - a", // 6
		"    - b", // 7
		"",        // 8
		"  # trailing comment",
		"required:", // 10
		"- x",       // 11
		"- y",       // 12
		"text: |",   // 13
		"  first",   // 14
		"",          // 15
		"  second",  // 16
		"folded: >", // 17
		"  one",     // 18
		"  two",     // 19
		"plain: a",  // 20
		"  b",       // 21
		"flow: [p,", // 22
		"  q]",      // 23
		"items:",    // 24
		"  - name: x",
		"    v: 1", // 26
		"  - name: y",
		"last: 1", // 28
		"",
		"# end",
		"---",       // 31
		"other: 2",  // 32
		"more:",     // 33
		"  deep: 3", // 34
	}, "\n") + "\n"
	all := documents(t, text)
	source := NewText("input", 0, "", []byte(text))
	first, second := all[0], all[1]
	pair := func(root *yaml.Node, path ...string) Place {
		key, value := lookup(t, root, path...)
		return Place{Key: key, Value: value}
	}
	item := func(root *yaml.Node, path ...string) Place {
		_, value := lookup(t, root, path...)
		return Place{Value: value, Item: true}
	}
	keyAlone := func(root *yaml.Node, path ...string) Place {
		key, _ := lookup(t, root, path...)
		return Place{Value: key}
	}
	for _, c := range []struct {
		name  string
		place Place
		want  Range
	}{
		{"key with a scalar", pair(first, "name"), Range{1, 1}},
		{"key with a block mapping, comments inside, trailing comment left out", pair(first, "spec"), Range{2, 7}},
		{"scalar in a mapping", pair(first, "spec", "size"), Range{3, 3}},
		{"indented list", pair(first, "spec", "tags"), Range{5, 7}},
		{"list item", item(first, "spec", "tags", "1"), Range{7, 7}},
		{"compact list", pair(first, "required"), Range{10, 12}},
		{"compact list item", item(first, "required", "0"), Range{11, 11}},
		{"literal block", pair(first, "text"), Range{13, 16}},
		{"folded block", pair(first, "folded"), Range{17, 19}},
		{"multi-line plain scalar", pair(first, "plain"), Range{20, 21}},
		{"flow list over two lines", pair(first, "flow"), Range{22, 23}},
		{"flow list item stands alone", item(first, "flow", "1"), Range{23, 23}},
		{"list item with a mapping", item(first, "items", "0"), Range{25, 26}},
		{"key alone", keyAlone(first, "items"), Range{24, 24}},
		{"only the first line", Place{Value: pair(first, "spec").Key, Line: true}, Range{2, 2}},
		{"last key: trailing blank and comment lines left out, --- stops", pair(first, "last"), Range{28, 28}},
		{"document root stops at ---", Place{Value: first}, Range{1, 28}},
		{"second document: absolute lines", pair(second, "more"), Range{33, 34}},
		{"second document root", Place{Value: second}, Range{32, 34}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := source.Span(c.place)
			if !ok || got != c.want {
				t.Errorf("got %v (%v), want %v", got, ok, c.want)
			}
		})
	}
	t.Run("no place", func(t *testing.T) {
		if _, ok := source.Span(Place{}); ok {
			t.Error("a place without a node has a span")
		}
		if _, ok := source.Span(Place{Value: &yaml.Node{Kind: yaml.ScalarNode, Value: "made"}}); ok {
			t.Error("a node with line 0 has a span")
		}
		var none *Text
		if targets := none.Targets(pair(first, "name")); targets != nil {
			t.Errorf("a nil Text gave %v", targets)
		}
	})
	t.Run("lines with a carriage return", func(t *testing.T) {
		data := "a:\r\n  b: 1\r\nc: 2\r\n"
		root := documents(t, data)[0]
		got, ok := NewText("input", 0, "", []byte(data)).Span(pair(root, "a"))
		if !ok || got != (Range{1, 2}) {
			t.Errorf("got %v", got)
		}
	})
}

func encode(t *testing.T, document *yaml.Node) []byte {
	t.Helper()
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func scalar(value string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
	if strings.Contains(value, "\n") {
		node.Style = yaml.LiteralStyle
	}
	return node
}

func TestLinks(t *testing.T) {
	sourceText := "group: example.com\nkind: Widget\nspec:\n  size: 3\n  deep:\n    a: 1\n"
	source := NewText("input", 0, "", []byte(sourceText))
	root := documents(t, sourceText)[0]
	pairOf := func(path ...string) Place {
		key, value := lookup(t, root, path...)
		return Place{Key: key, Value: value}
	}
	groupTarget, _ := source.Target(pairOf("group"))
	kindTarget, _ := source.Target(pairOf("kind"))
	specTarget, _ := source.Target(pairOf("spec"))

	// A copied subtree keeps its lines, so it maps with no recorded origin.
	_, spec := lookup(t, root, "spec")
	id := scalar("example.com/widget")
	description := scalar("first\nsecond\nthird")
	written := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		scalar("id"), id,
		scalar("description"), description,
		scalar("spec"), spec,
		scalar("version"), scalar("1.0.0"),
	}}
	recorder := NewRecorder()
	recorder.Add(id, groupTarget, kindTarget)
	recorder.Add(id, groupTarget) // the same target twice
	recorder.AddOptions(id, "idPrefix")
	recorder.AddLine(description, 2, kindTarget)
	recorder.AddLineOptions(description, 3, "version")
	recorder.Add(written.Content[7], specTarget) // a target that holds another of the same link
	sizeTarget, _ := source.Target(pairOf("spec", "size"))
	recorder.Add(written.Content[7], sizeTarget)
	copied := scalar("x")
	recorder.Copy(copied, id)
	if !recorder.Has(copied) || recorder.Has(scalar("y")) {
		t.Error("Copy did not copy the origins")
	}

	output := encode(t, written)
	links, err := recorder.Links([]*yaml.Node{written}, output, source)
	if err != nil {
		t.Fatal(err)
	}
	// The output is:
	//  1 id: example.com/widget
	//  2 description: |-
	//  3   first
	//  4   second
	//  5   third
	//  6 spec:
	//  7   size: 3
	//  8   deep:
	//  9     a: 1
	// 10 version: 1.0.0
	want := []Link{
		{From: Range{1, 1}, To: []Target{groupTarget, kindTarget}, Options: []string{"idPrefix"}},
		{From: Range{4, 4}, To: []Target{kindTarget}},
		{From: Range{5, 5}, Options: []string{"version"}},
		// spec was copied from the input, so it maps to the input with no recorded origin.
		{From: Range{6, 9}, To: []Target{{Source: "input", Range: Range{4, 6}}}},
		{From: Range{7, 7}, To: []Target{{Source: "input", Range: Range{4, 4}}}},
		{From: Range{8, 9}, To: []Target{{Source: "input", Range: Range{5, 6}}}},
		{From: Range{9, 9}, To: []Target{{Source: "input", Range: Range{6, 6}}}},
		{From: Range{10, 10}, To: []Target{specTarget}},
	}
	if len(links) != len(want) {
		t.Fatalf("got %d links, want %d:\n%v\n%s", len(links), len(want), links, output)
	}
	for i := range want {
		got := links[i]
		if got.From != want[i].From || !equalTargets(got.To, want[i].To) || strings.Join(got.Options, ",") != strings.Join(want[i].Options, ",") {
			t.Errorf("link %d: got %+v, want %+v", i, got, want[i])
		}
	}

	t.Run("a nil Recorder does nothing", func(t *testing.T) {
		var none *Recorder
		none.Add(id, groupTarget)
		none.AddOptions(id, "x")
		none.AddLine(id, 1, groupTarget)
		none.AddLineOptions(id, 1, "x")
		none.Copy(id, copied)
		if none.Has(id) {
			t.Error("a nil Recorder has an origin")
		}
		if links, err := none.Links([]*yaml.Node{written}, output, source); links != nil || err != nil {
			t.Errorf("got %v, %v", links, err)
		}
	})
	t.Run("an output with another shape is an error", func(t *testing.T) {
		other := encode(t, &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("id"), scalar("x")}})
		if _, err := recorder.Links([]*yaml.Node{written}, other, source); err == nil {
			t.Error("no error")
		}
		if _, err := recorder.Links([]*yaml.Node{written, written}, output, source); err == nil {
			t.Error("no error for a missing document")
		}
	})
}

func equalTargets(a, b []Target) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMerge(t *testing.T) {
	at := func(start, end int) Target { return Target{Source: "profile", Range: Range{start, end}} }
	adapter := Target{Source: "adapter", Path: "a/adapter.yaml", Range: Range{3, 3}}
	got := Merge([]Link{
		{From: Range{5, 5}, To: []Target{at(2, 2)}},
		{From: Range{1, 9}, To: []Target{at(1, 1)}},
		{From: Range{1, 3}, To: []Target{at(4, 6)}, Options: []string{"kind"}},
		{From: Range{5, 5}, To: []Target{at(1, 4), adapter}, Options: []string{"kind"}},
		{From: Range{5, 5}, Options: []string{"kind", "version"}},
		{From: Range{7, 7}},
	})
	want := []Link{
		{From: Range{1, 9}, To: []Target{at(1, 1)}},
		{From: Range{1, 3}, To: []Target{at(4, 6)}, Options: []string{"kind"}},
		// at(2, 2) lies inside at(1, 4); the adapter target is in another text.
		{From: Range{5, 5}, To: []Target{at(1, 4), adapter}, Options: []string{"kind", "version"}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].From != want[i].From || !equalTargets(got[i].To, want[i].To) || strings.Join(got[i].Options, ",") != strings.Join(want[i].Options, ",") {
			t.Errorf("link %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSpanEnds(t *testing.T) {
	text := strings.Join([]string{
		"color:", // 1
		"  description: |",
		"    The color.",
		"    # not a comment", // 4
		"  default: red",
		"quoted: \"one", // 6
		"  # two\"",
		"flow: {size: {type: integer}, color: {type: string,", // 8
		"  default: red}}",
		"anchored: &a |", // 10
		"  x",
		"  # y", // 12
		"after: 1",
		"# a real comment", // 14
	}, "\n") + "\n"
	root := documents(t, text)[0]
	source := NewText("input", 0, "", []byte(text))
	pair := func(path ...string) Place {
		key, value := lookup(t, root, path...)
		return Place{Key: key, Value: value}
	}
	for _, c := range []struct {
		name  string
		place Place
		want  Range
	}{
		{"a block scalar whose last line starts with #", pair("color", "description"), Range{2, 4}},
		{"its value alone", Place{Value: pair("color", "description").Value}, Range{2, 4}},
		{"a mapping that ends with such a block", pair("color"), Range{1, 5}},
		{"a quoted scalar whose last line starts with #", pair("quoted"), Range{6, 7}},
		{"a key in the middle of a flow mapping over two lines", pair("flow", "color"), Range{8, 9}},
		{"a key before it stays on its line", pair("flow", "size"), Range{8, 8}},
		{"a block scalar with an anchor", pair("anchored"), Range{10, 12}},
		{"a real comment is left out", pair("after"), Range{13, 13}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := source.Span(c.place)
			if !ok || got != c.want {
				t.Errorf("got %v (%v), want %v", got, ok, c.want)
			}
		})
	}
}

func TestLineBreaksOfYAML(t *testing.T) {
	// yaml.v3 starts a new line at U+2028, but the page does not: lines of targets are lines of the page.
	text := "a: \"one\u2028two\"\nb:\n  c: 1\n"
	root := documents(t, text)[0]
	source := NewText("input", 0, "", []byte(text))
	key, value := lookup(t, root, "b", "c")
	if key.Line != 4 {
		t.Fatalf("yaml.v3 puts c on line %d", key.Line)
	}
	if got, ok := source.Span(Place{Key: key, Value: value}); !ok || got != (Range{3, 3}) {
		t.Errorf("got %v (%v)", got, ok)
	}
	key, value = lookup(t, root, "b")
	if got, ok := source.Span(Place{Key: key, Value: value}); !ok || got != (Range{2, 3}) {
		t.Errorf("got %v (%v)", got, ok)
	}
	if got, ok := source.LineTarget(4); !ok || got.Range != (Range{3, 3}) {
		t.Errorf("got %v (%v)", got, ok)
	}
}

func TestLiteralLines(t *testing.T) {
	sourceText := "spec:\n  init: |\n    one\n    # two\n  size: 3\n"
	source := NewText("input", 0, "", []byte(sourceText))
	root := documents(t, sourceText)[0]
	_, spec := lookup(t, root, "spec")
	written := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("spec"), spec}}
	output := encode(t, written)
	links, err := NewRecorder().Links([]*yaml.Node{written}, output, source)
	if err != nil {
		t.Fatal(err)
	}
	// The output is the same text, so each line maps to itself.
	for _, want := range []Link{
		{From: Range{2, 4}, To: []Target{{Source: "input", Range: Range{2, 4}}}},
		{From: Range{3, 3}, To: []Target{{Source: "input", Range: Range{3, 3}}}},
		{From: Range{4, 4}, To: []Target{{Source: "input", Range: Range{4, 4}}}},
	} {
		found := false
		for _, link := range links {
			if link.From == want.From {
				found = true
				if !equalTargets(link.To, want.To) {
					t.Errorf("got %+v, want %+v", link, want)
				}
			}
		}
		if !found {
			t.Errorf("no link from %v in %+v\n%s", want.From, links, output)
		}
	}
}
