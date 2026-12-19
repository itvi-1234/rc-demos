// Package sourcemap links lines of a written YAML file to the lines of the YAML text they came
// from, such as a line of a generated extension to the lines of the Promise it was made from.
//
// Lines are 1-based and inclusive, over the whole text, also when the text holds several YAML
// documents. The links are made from the line and column of yaml.v3 nodes, by the code that
// builds each written node, so they follow the same rules as that code.
package sourcemap

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Range is a block of lines, 1-based and inclusive.
type Range struct{ Start, End int }

// contains is true when other lies fully inside r.
func (r Range) contains(other Range) bool {
	return r.Start <= other.Start && other.End <= r.End
}

// Target is a block of lines in one text.
type Target struct {
	Source string // "input", "profile" or "adapter"
	Input  int    // for "input": the index of the input
	Path   string // for "adapter": the path of the adapter.yaml
	Range
}

// sameText is true when both targets point into the same text.
func (t Target) sameText(other Target) bool {
	return t.Source == other.Source && t.Input == other.Input && t.Path == other.Path
}

// Link says that some lines of a written file came from some lines of other texts, or from
// options, such as the Version option of the generator.
type Link struct {
	From    Range
	To      []Target
	Options []string
}

// Place is a part of a YAML text: a key and its value, a list item, or a value alone.
type Place struct {
	Key   *yaml.Node // the mapping key, or nil
	Value *yaml.Node // the value, or a key alone
	Item  bool       // Value is a list item: the place starts at its "- "
	// Line is true for only the first line of Value, such as the line of a mapping key without
	// the value below it.
	Line bool
}

// Text is a YAML text whose lines targets point to.
//
// yaml.v3 starts a new line at "\n", "\r", U+0085, U+2028 and U+2029, but a page shows a new line
// only at "\n". So the lines of a Text are the lines as yaml.v3 counts them, which match the line
// and column of its nodes, and page has the line of the page where each of them is. Targets and
// links use the lines of the page.
type Text struct {
	Source string
	Input  int
	Path   string
	lines  [][]rune
	page   []int
}

// NewText splits data into lines. "\r\n" is one line break.
func NewText(source string, input int, path string, data []byte) *Text {
	text := &Text{Source: source, Input: input, Path: path}
	runes := []rune(string(data))
	start, page := 0, 1
	add := func(end int) {
		text.lines = append(text.lines, runes[start:end])
		text.page = append(text.page, page)
	}
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '\r':
			add(i)
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
				page++
			}
		case '\n':
			add(i)
			page++
		case '\u0085', '\u2028', '\u2029':
			add(i)
		default:
			continue
		}
		start = i + 1
	}
	add(len(runes))
	return text
}

// LineTarget returns the target of line n (1-based) as yaml.v3 counts lines, such as the line that
// a YAML syntax error names. ok is false when the text has no such line.
func (t *Text) LineTarget(n int) (Target, bool) {
	if t == nil || n < 1 || n > len(t.lines) {
		return Target{}, false
	}
	return Target{Source: t.Source, Input: t.Input, Path: t.Path, Range: t.onPage(Range{n, n})}, true
}

// onPage turns lines as yaml.v3 counts them into lines of the page.
func (t *Text) onPage(lines Range) Range {
	return Range{t.page[lines.Start-1], t.page[lines.End-1]}
}

// line returns line n (1-based), or nil.
func (t *Text) line(n int) []rune {
	if n < 1 || n > len(t.lines) {
		return nil
	}
	return t.lines[n-1]
}

// indent counts the spaces at the start of a line. blank is true for an empty line or a line
// with only a comment.
func indent(line []rune) (count int, blank bool) {
	for count < len(line) && line[count] == ' ' {
		count++
	}
	rest := strings.TrimSpace(string(line[count:]))
	return count, rest == "" || strings.HasPrefix(rest, "#")
}

// documentMarker is true for a line that starts or ends a YAML document.
func documentMarker(line []rune) bool {
	text := string(line)
	for _, marker := range []string{"---", "..."} {
		if rest, ok := strings.CutPrefix(text, marker); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			return true
		}
	}
	return false
}

// Span returns the lines of a place: from the line where it starts to the last line that is
// indented more than it. A list written at the column of its key belongs to the key too. Blank
// and comment lines at the end do not belong to the place, but a line of a block or quoted
// scalar that starts with "#" does, and so does the end of a flow collection over several lines.
// ok is false for a place without a node, or with a node that was not read from a text (line 0).
func (t *Text) Span(place Place) (Range, bool) {
	lines, ok := t.span(place)
	if !ok {
		return Range{}, false
	}
	return t.onPage(lines), true
}

// span is Span with the lines as yaml.v3 counts them.
func (t *Text) span(place Place) (Range, bool) {
	if t == nil || place.Value == nil || place.Value.Line < 1 || place.Key != nil && place.Key.Line < 1 {
		return Range{}, false
	}
	start, column := place.Value.Line, place.Value.Column-2
	alone := place.Key == nil
	switch {
	case place.Key != nil:
		start, column = place.Key.Line, place.Key.Column-1
	case place.Item:
		// yaml.v3 puts a block list item after its "- ". An item of a flow list has no "-", so
		// it stands alone.
		line := t.line(start)
		dash := place.Value.Column - 2
		for dash >= 0 && dash < len(line) && line[dash] == ' ' {
			dash--
		}
		if dash >= 0 && dash < len(line) && line[dash] == '-' {
			column, alone = dash, false
		}
	}
	if start > len(t.lines) {
		return Range{}, false
	}
	if place.Line {
		return Range{start, start}, true
	}
	if alone && place.Value.Kind == yaml.ScalarNode && !t.blockScalar(place.Value) {
		// A scalar alone: only its line, so that a key alone does not take its value.
		return Range{start, start}, true
	}
	if alone && place.Value.Kind == yaml.ScalarNode {
		// A block scalar alone: the lines below that are indented more than its line.
		column, _ = indent(t.line(start))
	}
	compactList := place.Key != nil && place.Value.Kind == yaml.SequenceNode && place.Value.Line > place.Key.Line && place.Value.Column-1 == column
	end := start
	for n := start + 1; n <= len(t.lines); n++ {
		line := t.line(n)
		if documentMarker(line) {
			break
		}
		spaces, blank := indent(line)
		switch {
		case blank:
			continue
		case spaces > column:
			end = n
			continue
		case spaces == column && compactList && (len(line) == spaces+1 && line[spaces] == '-' || len(line) > spaces+1 && line[spaces] == '-' && line[spaces+1] == ' '):
			end = n
			continue
		}
		break
	}
	// A line of a scalar that starts with "#" looks like a comment, and the lines of a flow
	// collection may be indented less than its key, so the end of the value counts too.
	if last := t.end(place.Value); last > end {
		end = min(last, len(t.lines))
	}
	return Range{start, end}, true
}

// start returns the line of a node and the column where its value starts, after its anchor and
// tag, such as the column of "|" in "text: &a !!str |". at is -1 when the line has no value there.
func (t *Text) start(node *yaml.Node) (line []rune, at int) {
	line = t.line(node.Line)
	at = node.Column - 1
	for at >= 0 && at < len(line) && (line[at] == '&' || line[at] == '!') {
		for at < len(line) && line[at] != ' ' && line[at] != '\t' {
			at++
		}
		for at < len(line) && (line[at] == ' ' || line[at] == '\t') {
			at++
		}
	}
	if at < 0 || at >= len(line) {
		return line, -1
	}
	return line, at
}

// blockScalar is true when a scalar is written as a literal (|) or folded (>) block.
func (t *Text) blockScalar(node *yaml.Node) bool {
	line, at := t.start(node)
	return node.Kind == yaml.ScalarNode && at >= 0 && (line[at] == '|' || line[at] == '>')
}

// literalScalar is true when a scalar is written as a literal (|) block, whose lines are the lines
// of its value.
func (t *Text) literalScalar(node *yaml.Node) bool {
	line, at := t.start(node)
	return node.Kind == yaml.ScalarNode && at >= 0 && line[at] == '|'
}

// end returns the last line of a node as the text writes it, or 0 when it is not known. Nodes
// that are copies of an alias point at their anchor, which comes earlier in the text, so a
// caller takes the larger of this and the line it found.
func (t *Text) end(node *yaml.Node) int {
	if node == nil || node.Line < 1 || node.Line > len(t.lines) {
		return 0
	}
	last := node.Line
	line, at := t.start(node)
	switch {
	case at < 0:
	case line[at] == '{' || line[at] == '[':
		return t.closing(node.Line, at)
	case node.Kind != yaml.ScalarNode:
	case line[at] == '"' || line[at] == '\'':
		return t.closing(node.Line, at)
	case line[at] == '|' || line[at] == '>':
		return t.blockEnd(node.Line)
	}
	for _, child := range node.Content {
		last = max(last, t.end(child))
	}
	return last
}

// blockEnd returns the last line of a block scalar whose indicator is on line n: the last line
// that is not blank and is indented at least as much as its first line, and more than line n.
func (t *Text) blockEnd(n int) int {
	outer, _ := indent(t.line(n))
	last, content := n, -1
	for next := n + 1; next <= len(t.lines); next++ {
		line := t.line(next)
		if strings.TrimSpace(string(line)) == "" {
			continue
		}
		spaces := 0
		for spaces < len(line) && line[spaces] == ' ' {
			spaces++
		}
		if content < 0 {
			if spaces <= outer {
				break
			}
			content = spaces
		}
		if spaces < content {
			break
		}
		last = next
	}
	return last
}

// closing returns the line where the flow collection or quoted scalar that starts at column at of
// line n ends, or n when it does not end.
func (t *Text) closing(n, at int) int {
	depth := 0
	var quote rune
	for number := n; number <= len(t.lines); number++ {
		line := t.line(number)
		from := 0
		if number == n {
			from = at
		}
		for i := from; i < len(line); i++ {
			c := line[i]
			switch {
			case quote == '"' && c == '\\':
				i++
			case quote == '\'' && c == '\'' && i+1 < len(line) && line[i+1] == '\'':
				i++
			case quote != 0 && c == quote:
				quote = 0
				if depth == 0 {
					return number
				}
			case quote != 0:
			case c == '"' || c == '\'':
				// A quote starts a quoted scalar only at the start of a value, not inside a word such as it's.
				if i == from || strings.ContainsRune(" \t{[,:", line[i-1]) {
					quote = c
				}
			case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
				i = len(line)
			case c == '{' || c == '[':
				depth++
			case c == '}' || c == ']':
				if depth--; depth == 0 {
					return number
				}
			}
		}
	}
	return n
}

// Target returns the lines of a place in this text. ok is false as for Span.
func (t *Text) Target(place Place) (Target, bool) {
	span, ok := t.Span(place)
	if !ok {
		return Target{}, false
	}
	return Target{Source: t.Source, Input: t.Input, Path: t.Path, Range: span}, true
}

// Targets returns the lines of each place in this text, leaving out the places that have none.
func (t *Text) Targets(places ...Place) []Target {
	var targets []Target
	for _, place := range places {
		if target, ok := t.Target(place); ok {
			targets = append(targets, target)
		}
	}
	return targets
}

// origin is where a written node came from. line is 0 for the whole node, or a line of a
// literal block scalar.
type origin struct {
	line    int
	targets []Target
	options []string
}

// Recorder remembers where written nodes came from. Every method may be called on a nil
// *Recorder and then does nothing, so code that needs no links passes nil.
type Recorder struct {
	origins map[*yaml.Node][]origin
}

// NewRecorder returns an empty Recorder.
func NewRecorder() *Recorder {
	return &Recorder{origins: map[*yaml.Node][]origin{}}
}

func (r *Recorder) add(out *yaml.Node, found origin) {
	if r == nil || out == nil || len(found.targets) == 0 && len(found.options) == 0 {
		return
	}
	r.origins[out] = append(r.origins[out], found)
}

// Add records that the written node out came from targets.
func (r *Recorder) Add(out *yaml.Node, targets ...Target) {
	r.add(out, origin{targets: targets})
}

// AddOptions records that the written node out came from options.
func (r *Recorder) AddOptions(out *yaml.Node, options ...string) {
	r.add(out, origin{options: options})
}

// AddLine records that line n (1-based) of the literal block scalar out came from targets.
func (r *Recorder) AddLine(out *yaml.Node, line int, targets ...Target) {
	r.add(out, origin{line: line, targets: targets})
}

// AddLineOptions records that line n (1-based) of the literal block scalar out came from options.
func (r *Recorder) AddLineOptions(out *yaml.Node, line int, options ...string) {
	r.add(out, origin{line: line, options: options})
}

// Copy records that out came from everything that from came from, for a node that replaces another.
func (r *Recorder) Copy(out, from *yaml.Node) {
	if r == nil || out == nil || from == nil || out == from {
		return
	}
	for _, found := range r.origins[from] {
		if found.line == 0 {
			r.origins[out] = append(r.origins[out], found)
		}
	}
}

// Has is true when out has a recorded origin.
func (r *Recorder) Has(out *yaml.Node) bool {
	return r != nil && len(r.origins[out]) > 0
}

// Links reads output, the text that the encoder wrote for documents, and returns a link for each
// written value with a recorded origin. documents are the nodes that were encoded, in order.
//
// implicit, when not nil, is the text that a written value with no recorded origin and a line
// (Line > 0) came from: such a node was copied from that text with its line and column. Nodes
// that the code makes itself have line 0, so they get no link unless one is recorded.
//
// The written output must have the shape of documents; a difference is an error.
func (r *Recorder) Links(documents []*yaml.Node, output []byte, implicit *Text) ([]Link, error) {
	if r == nil {
		return nil, nil
	}
	written := NewText("", 0, "", output)
	decoder := yaml.NewDecoder(bytes.NewReader(output))
	var links []Link
	add := func(from Range, found origin) {
		links = append(links, Link{From: from, To: slices.Clone(found.targets), Options: slices.Clone(found.options)})
	}
	var walk func(emittedKey, emitted, parsedKey, parsed *yaml.Node, item bool) error
	walk = func(emittedKey, emitted, parsedKey, parsed *yaml.Node, item bool) error {
		if emitted.Kind != parsed.Kind || len(emitted.Content) != len(parsed.Content) {
			return fmt.Errorf("line %d of the output does not have the shape of the written node", parsed.Line)
		}
		origins := r.origins[emitted]
		if len(origins) == 0 && implicit != nil && emitted.Line > 0 {
			place := Place{Value: emitted, Item: item}
			if emittedKey != nil && emittedKey.Line > 0 {
				place.Key = emittedKey
			}
			if target, ok := implicit.Target(place); ok {
				origins = []origin{{targets: []Target{target}}}
			}
		}
		if implicit != nil && emitted.Line > 0 {
			origins = append(slices.Clone(origins), implicitLines(implicit, emitted, written, parsed)...)
		}
		if len(origins) > 0 {
			whole, ok := written.span(Place{Key: parsedKey, Value: parsed, Item: item})
			if !ok {
				return fmt.Errorf("line %d of the output has no place", parsed.Line)
			}
			for _, found := range origins {
				if found.line == 0 {
					add(written.onPage(whole), found)
					continue
				}
				// The value of a literal block scalar starts on the line after its | indicator. The
				// encoder writes a text in quotes instead when it cannot write it as a block; then
				// its lines are not the lines of the output, so they get no link.
				if !written.blockScalar(parsed) {
					continue
				}
				if line := parsed.Line + found.line; line <= whole.End {
					add(written.onPage(Range{line, line}), found)
				}
			}
		}
		switch emitted.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(emitted.Content); i += 2 {
				if err := walk(emitted.Content[i], emitted.Content[i+1], parsed.Content[i], parsed.Content[i+1], false); err != nil {
					return err
				}
			}
		case yaml.SequenceNode:
			for i := range emitted.Content {
				if err := walk(nil, emitted.Content[i], nil, parsed.Content[i], true); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for index, document := range documents {
		var parsed yaml.Node
		if err := decoder.Decode(&parsed); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("the output has %d documents, expected %d", index, len(documents))
			}
			return nil, err
		}
		if len(parsed.Content) != 1 {
			return nil, fmt.Errorf("document %d of the output is empty", index+1)
		}
		if err := walk(nil, document, nil, parsed.Content[0], false); err != nil {
			return nil, err
		}
	}
	return Merge(links), nil
}

// implicitLines links each line of a literal block scalar that was copied from the source text
// to the same line of the source, when both texts write it as a literal block. Then each line of
// the value is one line in both texts.
func implicitLines(source *Text, emitted *yaml.Node, written *Text, parsed *yaml.Node) []origin {
	if !source.literalScalar(emitted) || !written.literalScalar(parsed) || emitted.Value != parsed.Value {
		return nil
	}
	whole, ok := source.span(Place{Value: emitted})
	if !ok {
		return nil
	}
	var found []origin
	count := strings.Count(strings.TrimRight(emitted.Value, "\n"), "\n") + 1
	for n := 1; n <= count && emitted.Line+n <= whole.End; n++ {
		line := source.onPage(Range{emitted.Line + n, emitted.Line + n})
		found = append(found, origin{line: n, targets: []Target{{Source: source.Source, Input: source.Input, Path: source.Path, Range: line}}})
	}
	return found
}

// Merge joins links with the same lines, drops a target that lies inside another target of the
// same link, and sorts the links by their first line, the larger one first. A link without
// targets and options is left out.
func Merge(links []Link) []Link {
	var merged []Link
	index := map[Range]int{}
	for _, link := range links {
		if len(link.To) == 0 && len(link.Options) == 0 {
			continue
		}
		at, ok := index[link.From]
		if !ok {
			index[link.From] = len(merged)
			merged = append(merged, Link{From: link.From})
			at = len(merged) - 1
		}
		merged[at].To = append(merged[at].To, link.To...)
		for _, option := range link.Options {
			if !slices.Contains(merged[at].Options, option) {
				merged[at].Options = append(merged[at].Options, option)
			}
		}
	}
	for i := range merged {
		merged[i].To = Tidy(merged[i].To)
	}
	slices.SortStableFunc(merged, func(a, b Link) int {
		if a.From.Start != b.From.Start {
			return a.From.Start - b.From.Start
		}
		return b.From.End - a.From.End
	})
	return merged
}

// Tidy drops repeated targets and targets that lie inside another target of the same text,
// and keeps the order of the rest.
func Tidy(targets []Target) []Target {
	var kept []Target
	for i, target := range targets {
		inside := false
		for j, other := range targets {
			if i == j || !target.sameText(other) || !other.contains(target.Range) {
				continue
			}
			// Of two equal targets, keep the first.
			if other.Range != target.Range || j < i {
				inside = true
				break
			}
		}
		if !inside {
			kept = append(kept, target)
		}
	}
	return kept
}
