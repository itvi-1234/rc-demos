package generate

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// A Kratix Promise with many kinds of fields.
const (
	complexPromise = "testdata/inputs/complex-promise.yaml"
)

// linked is one generated input with source links.
type linked struct {
	t      *testing.T
	input  string
	result Result
}

// generateLinked runs the generator with source links on one file: a path below the module
// folder, or an absolute path.
func generateLinked(t *testing.T, name string, options Options) linked {
	t.Helper()
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(moduleRoot, name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if options.IDPrefix == "" {
		options.IDPrefix = testPrefix
	}
	options.Links = true
	result, err := Generate([]Input{{Name: name, Data: data}}, options)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	for _, extension := range result.Extensions {
		for _, err := range extension.linkErrors {
			t.Errorf("%s: %v", name, err)
		}
	}
	return linked{t: t, input: string(data), result: result}
}

// file returns the text and the links of the file of extension index whose path ends with suffix.
func (l linked) file(index int, suffix string) (string, []sourcemap.Link) {
	l.t.Helper()
	extension := l.result.Extensions[index]
	for path, data := range extension.Files() {
		if strings.HasSuffix(path, suffix) {
			return string(data), extension.Links[path]
		}
	}
	l.t.Fatalf("no file %s", suffix)
	return "", nil
}

// lineOf returns the line (1-based) of the nth line (1-based) at or after line from that
// contains substring.
func lineOf(t *testing.T, text string, from int, substring string, nth int) int {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if i+1 >= from && strings.Contains(line, substring) {
			if nth--; nth == 0 {
				return i + 1
			}
		}
	}
	t.Fatalf("no line %d with %q after line %d", nth, substring, from)
	return 0
}

// exactLine returns the line of the nth line whose text without the spaces around it is trimmed.
func exactLine(t *testing.T, text, trimmed string, nth int) int {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == trimmed {
			if nth--; nth == 0 {
				return i + 1
			}
		}
	}
	t.Fatalf("no line %d %q", nth, trimmed)
	return 0
}

// exactFrom returns the first line at or after line from whose text without the spaces around
// it is trimmed.
func exactFrom(t *testing.T, text string, from int, trimmed string) int {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if i+1 >= from && strings.TrimSpace(line) == trimmed {
			return i + 1
		}
	}
	t.Fatalf("no line %q after line %d", trimmed, from)
	return 0
}

// linkFor returns the link that a click on line picks: the smallest one that holds it, the first
// one on a tie.
func linkFor(links []sourcemap.Link, line int) (sourcemap.Link, bool) {
	var found sourcemap.Link
	ok := false
	for _, link := range links {
		if link.From.Start <= line && line <= link.From.End && (!ok || link.From.End-link.From.Start < found.From.End-found.From.Start) {
			found, ok = link, true
		}
	}
	return found, ok
}

// linkFrom returns the largest link that starts at line.
func linkFrom(links []sourcemap.Link, line int) (sourcemap.Link, bool) {
	for _, link := range links {
		if link.From.Start == line {
			return link, true
		}
	}
	return sourcemap.Link{}, false
}

func ranges(link sourcemap.Link) []sourcemap.Range {
	var found []sourcemap.Range
	for _, target := range link.To {
		found = append(found, target.Range)
	}
	return found
}

// expect checks that the link that line picks points to exactly want, with options.
func expect(t *testing.T, links []sourcemap.Link, line int, options []string, want ...sourcemap.Range) {
	t.Helper()
	link, ok := linkFor(links, line)
	if !ok {
		t.Errorf("line %d has no link", line)
		return
	}
	got := ranges(link)
	slices.SortFunc(got, func(a, b sourcemap.Range) int { return a.Start - b.Start })
	slices.SortFunc(want, func(a, b sourcemap.Range) int { return a.Start - b.Start })
	if !slices.Equal(got, want) || !slices.Equal(link.Options, options) {
		t.Errorf("line %d: got %v %v, want %v %v", line, got, link.Options, want, options)
	}
}

// holds is true when a target of link is exactly want.
func holds(link sourcemap.Link, want sourcemap.Range) bool {
	return slices.Contains(ranges(link), want)
}

func one(line int) sourcemap.Range { return sourcemap.Range{Start: line, End: line} }

func TestSourceLinksKratixPromise(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/postgresql-promise.yaml", Options{})
	in := run.input
	out, links := run.file(0, DefinitionFile)

	// The name of an interfaceFields item points to the whole property block, as the item does.
	field := lineOf(t, out, 1, "- name: dbName", 1)
	block := sourcemap.Range{Start: lineOf(t, in, 1, "dbName:", 1), End: lineOf(t, in, 1, "description: Name of the database", 1)}
	expect(t, links, field, nil, block)
	item, ok := linkFrom(links, field)
	if !ok || item.From.End <= field || !slices.Equal(ranges(item), []sourcemap.Range{block}) {
		t.Errorf("the interfaceFields item: got %+v, want the property block %v", item, block)
	}
	described := lineOf(t, out, field, "description: Name of the database to create. If left out, the platform uses postgres.", 1)
	expect(t, links, described, nil, one(lineOf(t, in, 1, "description: Name of the database", 1)), one(lineOf(t, in, 1, "default: postgres", 1)))
	expect(t, links, lineOf(t, out, 1, "targetType: v1alpha1", 1), nil, one(exactLine(t, in, "- name: v1alpha1", 1)))
	expect(t, links, lineOf(t, out, 1, "  version: 1.0.0", 1), nil, one(lineOf(t, in, 1, "kratix.io/promise-version", 1)))
	expect(t, links, lineOf(t, out, 1, "  id: ", 1), []string{"idPrefix"},
		one(lineOf(t, in, 1, "group: marketplace.example.com", 1)), one(lineOf(t, in, 1, "kind: PostgreSQL", 1)), one(lineOf(t, in, 1, "kratix.io/promise-version", 1)))
	// A pattern points to the pattern in the input.
	pattern := lineOf(t, out, 1, "pattern: ^(dev|prod)$", 1)
	expect(t, links, pattern, nil, one(lineOf(t, in, 1, "pattern: ^(dev|prod)$", 1)))
	// A line of metadata.description.
	expect(t, links, lineOf(t, out, 1, "Generated from the Kratix Promise postgresql.", 1), nil,
		one(lineOf(t, in, 1, "  name: postgresql", 1)), one(exactLine(t, in, "kind: Promise", 1)))
	if _, ok := linkFor(links, lineOf(t, out, 1, "To fill a Condition:", 1)); ok {
		t.Error("a line that the generator writes itself has a link")
	}

	t.Run("the Version option", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/postgresql-promise.yaml", Options{Version: "2.0.0"})
		out, links := run.file(0, DefinitionFile)
		expect(t, links, lineOf(t, out, 1, "  version: 2.0.0", 1), []string{"version"})
	})

	t.Run("the Kind option", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/postgresql-promise.yaml", Options{Kind: "database"})
		out, links := run.file(0, DefinitionFile)
		expect(t, links, lineOf(t, out, 1, "  - name: database", 1), []string{"kind"})
		expect(t, links, lineOf(t, out, 1, "- Set kind to database.", 1), []string{"kind"})
	})
}

func TestSourceLinksComplexPromise(t *testing.T) {
	run := generateLinked(t, complexPromise, Options{})
	in := run.input
	out, links := run.file(0, DefinitionFile)
	// Each fieldValues item points to the enum of its field, and its field to the key.
	values := lineOf(t, out, 1, "values: [small, medium, large]", 1)
	enum := one(lineOf(t, in, 1, "enum: [small, medium, large]", 1))
	expect(t, links, values, nil, enum)
	item, ok := linkFrom(links, lineOf(t, out, values-3, "- field: ", 1))
	if !ok || !holds(item, enum) {
		t.Errorf("the fieldValues item: got %+v", item)
	}
}

// TestSourceLinksRenamedLines checks that every line that shows the new name of a renamed field
// also comes from the rename option. The inputs have no field that already has the new name.
func TestSourceLinksRenamedLines(t *testing.T) {
	cases := []struct {
		name   string
		rename Rename
	}{
		{"testdata/inputs/plain-crd.yaml", Rename{Field: "engine", To: "dbEngine"}},
		{"testdata/inputs/spec-type-xrd.yaml", Rename{Field: "type", To: "networkType"}},
		{complexPromise, Rename{Field: "engine", To: "dbEngine"}},
	}
	for _, c := range cases {
		t.Run(filepath.Base(c.name)+" "+c.rename.To, func(t *testing.T) {
			run := generateLinked(t, c.name, Options{Version: "0.1.0", Renames: []Rename{c.rename}})
			word := regexp.MustCompile(`\b` + c.rename.To + `\b`)
			for _, suffix := range []string{DefinitionFile, AdapterFile} {
				out, links := run.file(0, suffix)
				seen := 0
				for i, text := range strings.Split(out, "\n") {
					if !word.MatchString(text) {
						continue
					}
					seen++
					if link, ok := linkFor(links, i+1); !ok || !slices.Contains(link.Options, "rename") {
						t.Errorf("%s line %d %q: got %+v, want the rename option", suffix, i+1, text, link)
					}
				}
				if seen == 0 {
					t.Errorf("%s has no line with %s", suffix, c.rename.To)
				}
			}
		})
	}
}

func TestSourceLinksCrossplaneXRD(t *testing.T) {
	t.Run("nested objects and lists", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/nested-xrd.yaml", Options{Version: "0.1.0"})
		in := run.input
		out, links := run.file(0, DefinitionFile)
		schema := lineOf(t, out, 1, "    schema:", 1)
		items := lineOf(t, out, schema, "items:", 1)
		expect(t, links, items, nil, sourcemap.Range{Start: lineOf(t, in, 1, "items:", 1), End: lineOf(t, in, 1, "hosts:", 1) - 1})
		limits := lineOf(t, out, schema, "limits:", 1)
		expect(t, links, limits, nil, sourcemap.Range{Start: lineOf(t, in, 1, "limits:", 1), End: lineOf(t, in, 1, "enum: [burst, steady]", 1)})
		expect(t, links, lineOf(t, out, schema, "uniqueItems: true", 1), nil, one(lineOf(t, in, 1, "x-kubernetes-list-type: set", 1)))
		expect(t, links, lineOf(t, out, limits, "required: [cpu]", 1), nil, one(lineOf(t, in, 1, "required: [cpu]", 1)))
		// A field value inside a list points to the enum, and its field to the key.
		protocol := lineOf(t, out, 1, "field: interface.ports[].protocol", 1)
		expect(t, links, protocol, nil, one(lineOf(t, in, 1, "protocol:", 1)))
		expect(t, links, protocol+3, nil, one(lineOf(t, in, 1, "enum: [TCP, UDP]", 1)))

		adapter, adapterLinks := run.file(0, AdapterFile)
		expect(t, adapterLinks, lineOf(t, adapter, 1, "scope: Namespaced", 1), nil, one(lineOf(t, in, 1, "scope: Namespaced", 1)))
	})

	t.Run("rules in descriptions", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/kubernetes-rules-xrd.yaml", Options{Version: "0.1.0"})
		in := run.input
		out, links := run.file(0, DefinitionFile)
		region := lineOf(t, out, 1, "description: 'Region of the queue. The platform also checks this rule: region cannot change", 1)
		expect(t, links, region, nil, one(lineOf(t, in, 1, "description: Region of the queue.", 1)),
			sourcemap.Range{Start: lineOf(t, in, 1, "- rule: self == oldSelf", 1), End: lineOf(t, in, 1, "message: region cannot change.", 1)})
		// The rules of the whole object are in the description of interface.
		root := lineOf(t, out, 1, "The platform also checks this rule on the whole object", 1)
		link, ok := linkFor(links, root)
		if !ok || !holds(link, one(lineOf(t, in, 1, "- rule: self.metadata.name.size() <= 40", 1))) {
			t.Errorf("the interface description: got %+v", link)
		}
	})

	t.Run("an embedded object and an alias", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/edge-cases-xrd.yaml", Options{Version: "0.1.0"})
		in := run.input
		out, links := run.file(0, DefinitionFile)
		embedded := one(lineOf(t, in, 1, "x-kubernetes-embedded-resource: true", 1))
		expect(t, links, lineOf(t, out, 1, "required: [apiVersion, kind]", 1), nil, embedded)
		// v1 uses the schema of v1beta1 through an alias, so its fields point there.
		interfaceTypes := lineOf(t, out, 1, "interfaceTypes:", 1)
		second := lineOf(t, out, interfaceTypes, "  - name: v1", 2)
		link, ok := linkFrom(links, second)
		if !ok || link.From.End == second || ranges(link)[0].Start != exactLine(t, in, "- name: v1", 1) {
			t.Errorf("interfaceTypes v1: got %+v", link)
		}
	})

	t.Run("an XRD without scope and with spec.crossplane", func(t *testing.T) {
		run := generateLinked(t, "testdata/inputs/multi-document.yaml", Options{Version: "0.1.0"})
		in := run.input
		crossplane := lineOf(t, in, 1, "crossplane:", 1)
		for _, suffix := range []string{DefinitionFile, AdapterFile} {
			_, links := run.file(1, suffix)
			for _, link := range links {
				for _, target := range link.To {
					if target.Start == crossplane {
						t.Errorf("%s: %+v points to spec.crossplane, which is left out", suffix, link)
					}
				}
			}
		}
		adapter, links := run.file(1, AdapterFile)
		if link, ok := linkFor(links, lineOf(t, adapter, 1, "scope: Namespaced", 1)); ok {
			t.Errorf("the scope that the XRD leaves out has a link: %+v", link)
		}
	})
}

func TestSourceLinksPlainCRD(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/plain-crd.yaml", Options{Version: "0.1.0"})
	in := run.input
	adapter, links := run.file(0, AdapterFile)
	expect(t, links, lineOf(t, adapter, 1, "  group: data.example.com", 1), nil, one(lineOf(t, in, 1, "group: data.example.com", 1)))
	expect(t, links, lineOf(t, adapter, 1, "  kind: Database", 1), nil, one(lineOf(t, in, 1, "kind: Database", 1)))
	expect(t, links, lineOf(t, adapter, 1, "  scope: Namespaced", 1), nil, one(lineOf(t, in, 1, "scope: Namespaced", 1)))
	// resource.versions points to the name of each version, not to the whole versions list.
	expect(t, links, lineOf(t, adapter, 1, "  versions: [v1]", 1), nil, one(exactLine(t, in, "- name: v1", 1)))
	expect(t, links, lineOf(t, adapter, 1, "source: crd", 1), nil, one(lineOf(t, in, 1, "apiVersion: apiextensions.k8s.io/v1", 1)), one(lineOf(t, in, 1, "kind: CustomResourceDefinition", 1)))
}

func TestSourceLinksMultiDocument(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/multi-document.yaml", Options{Version: "0.1.0"})
	if len(run.result.Extensions) != 2 {
		t.Fatalf("got %d extensions", len(run.result.Extensions))
	}
	separator := exactLine(t, run.input, "---", 1)
	for index, extension := range run.result.Extensions {
		for path, links := range extension.Links {
			for _, link := range links {
				for _, target := range link.To {
					if (index == 0) != (target.End < separator) || target.Input != 0 || target.Source != "input" {
						t.Errorf("extension %d, %s: %+v is in the wrong document", index, path, link)
					}
				}
			}
		}
	}
	out, links := run.file(1, DefinitionFile)
	expect(t, links, lineOf(t, out, 1, "values: [avro, json, protobuf]", 1), nil, one(lineOf(t, run.input, 1, "enum: [avro, json, protobuf]", 1)))
}

func TestSourceLinksMultiVersion(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/multi-version-promise.yaml", Options{})
	in := run.input
	out, links := run.file(0, DefinitionFile)
	interfaceTypes := lineOf(t, out, 1, "interfaceTypes:", 1)
	for nth, version := range []string{"v1beta1", "v1"} {
		item := exactFrom(t, out, interfaceTypes, "- name: "+version)
		link, ok := linkFrom(links, item)
		if !ok || link.From.End == item || len(link.To) != 1 || link.To[0].Start != exactLine(t, in, "- name: "+version, 1) {
			t.Errorf("interfaceTypes %s: got %+v", version, link)
		}
		// Its schema points to its own openAPIV3Schema: the first one is of v1alpha1, which is not served.
		schemas := lineOf(t, out, 1, "  schemas:", 1)
		schema := lineOf(t, out, schemas, "    schema:", nth+1)
		link, ok = linkFor(links, schema)
		if !ok || len(link.To) != 1 || link.To[0].Start != lineOf(t, in, 1, "openAPIV3Schema:", nth+2) {
			t.Errorf("schema of %s: got %+v", version, link)
		}
	}
	required := lineOf(t, out, 1, "- For v1, these fields are required: size.", 1)
	expect(t, links, required, nil, one(lineOf(t, in, 1, "required: [size]", 1)))

	// The top of a schema is written by the generator; it points to the openAPIV3Schema key only.
	schemas := lineOf(t, out, 1, "  schemas:", 1)
	second := lineOf(t, out, schemas, "    schema:", 2)
	key := one(lineOf(t, in, 1, "openAPIV3Schema:", 3))
	for _, top := range []string{"$schema: ", "type: object", "required: [kind, interface]", "properties:"} {
		expect(t, links, lineOf(t, out, second, top, 1), nil, key)
	}

	// resource.versions points to the name of each served version, and not to v1alpha1.
	adapter, adapterLinks := run.file(0, AdapterFile)
	expect(t, adapterLinks, lineOf(t, adapter, 1, "versions: [v1beta1, v1]", 1), nil,
		one(exactLine(t, in, "- name: v1beta1", 1)), one(exactLine(t, in, "- name: v1", 1)))
}

func TestSourceLinksKindOption(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/plain-crd.yaml", Options{Version: "0.1.0", Kind: "acme.db"})
	out, links := run.file(0, DefinitionFile)
	link, ok := linkFor(links, lineOf(t, out, 1, "Add a Condition of kind acme.db", 1))
	if !ok || !slices.Contains(link.Options, "kind") {
		t.Errorf("the line that names the kind does not come from the Kind option: %+v", link)
	}
}

func TestSourceLinksRename(t *testing.T) {
	run := generateLinked(t, "testdata/inputs/renamed-field-crd.yaml", Options{Version: "0.1.0", Renames: []Rename{{Field: "type", To: "networkType"}}})
	in := run.input
	out, links := run.file(0, DefinitionFile)
	typeBlock := sourcemap.Range{Start: exactLine(t, in, "type:", 1), End: exactLine(t, in, "type:", 1) + 2}
	// v1 has networkType under spec; v2 has type, which the Condition calls networkType.
	schemas := lineOf(t, out, 1, "  schemas:", 1)
	v2 := lineOf(t, out, schemas, "appliesToInterfaceType: v2", 1)
	property := lineOf(t, out, v2, "networkType:", 1)
	// The key has the new name, so the property also comes from the rename option.
	expect(t, links, property, []string{"rename"}, typeBlock)
	expect(t, links, property+2, []string{"rename"}, one(typeBlock.Start+2))
	field := lineOf(t, out, 1, "- name: networkType", 2)
	expect(t, links, field, []string{"rename"}, typeBlock)
	expect(t, links, lineOf(t, out, 1, "write the field spec.type as interface.networkType", 1), []string{"rename"}, one(typeBlock.Start))

	adapter, adapterLinks := run.file(0, AdapterFile)
	item, ok := linkFrom(adapterLinks, lineOf(t, adapter, 1, "- interfaceField: networkType", 1))
	if !ok || !slices.Equal(ranges(item), []sourcemap.Range{one(typeBlock.Start)}) || !slices.Equal(item.Options, []string{"rename"}) {
		t.Errorf("the renames item: got %+v", item)
	}
	expect(t, adapterLinks, lineOf(t, adapter, 1, "specField: type", 1), []string{"rename"}, one(typeBlock.Start))
}

// linkedInputs are the inputs that the source link checks run on, with their options.
var linkedInputs = []struct {
	name    string
	options Options
}{
	{"testdata/inputs/postgresql-promise.yaml", Options{}},
	{"testdata/inputs/free-form-promise.yaml", Options{}},
	{"testdata/inputs/multi-version-promise.yaml", Options{}},
	{"testdata/inputs/multi-document.yaml", Options{Version: "0.1.0"}},
	{"testdata/inputs/nested-xrd.yaml", Options{Version: "0.1.0"}},
	{"testdata/inputs/edge-cases-xrd.yaml", Options{Version: "0.1.0"}},
	{"testdata/inputs/kubernetes-rules-xrd.yaml", Options{Version: "0.1.0"}},
	{"testdata/inputs/spec-type-xrd.yaml", Options{Version: "0.1.0", Renames: []Rename{{Field: "type", To: "networkType"}}}},
	{"testdata/inputs/plain-crd.yaml", Options{Version: "0.1.0"}},
	{"testdata/inputs/renamed-field-crd.yaml", Options{Version: "0.1.0", Renames: []Rename{{Field: "type", To: "networkType"}}}},
	{"testdata/inputs/yaml11-xrd.yaml", Options{Version: "0.1.0"}},
}

// checkLinks checks that every link of every file points inside both texts and has targets or options.
func checkLinks(t *testing.T, run linked) {
	t.Helper()
	inputLines := strings.Count(run.input, "\n") + 1
	for _, extension := range run.result.Extensions {
		files := extension.Files()
		if len(extension.Links) != len(files) {
			t.Errorf("%s: links for %d files, want %d", extension.ID, len(extension.Links), len(files))
		}
		for path, data := range files {
			outputLines := strings.Count(string(data), "\n") + 1
			links, ok := extension.Links[path]
			if !ok {
				t.Errorf("%s has no links", path)
			}
			for _, link := range links {
				if link.From.Start < 1 || link.From.Start > link.From.End || link.From.End > outputLines {
					t.Errorf("%s: %+v is not inside the output", path, link)
				}
				if len(link.To) == 0 && len(link.Options) == 0 {
					t.Errorf("%s: %+v points nowhere", path, link)
				}
				for _, target := range link.To {
					if target.Source != "input" || target.Input != 0 || target.Start < 1 || target.Start > target.End || target.End > inputLines {
						t.Errorf("%s: %+v is not inside the input", path, link)
					}
				}
			}
		}
	}
}

func TestSourceLinksAllInputs(t *testing.T) {
	for _, c := range linkedInputs {
		t.Run(filepath.Base(c.name), func(t *testing.T) {
			run := generateLinked(t, c.name, c.options)
			checkLinks(t, run)
			// Without links, the output is the same and has no links.
			plain, err := Generate(readInputs(t, c.name), Options{IDPrefix: testPrefix, Version: c.options.Version, Renames: c.options.Renames})
			if err != nil {
				t.Fatal(err)
			}
			for i, extension := range plain.Extensions {
				if extension.Links != nil {
					t.Errorf("links without Options.Links")
				}
				for path, data := range extension.Files() {
					if !bytes.Equal(data, run.result.Extensions[i].Files()[path]) {
						t.Errorf("%s differs with links", path)
					}
				}
			}
		})
	}
}

// TestSourceLinksKubernetesSchema checks that every line below openAPIV3Schema in
// kubernetes-schema.yaml has a link, and that the first line of each link has the same key or
// value as the line it points to. Values that Kubernetes reads as another word, such as yes for
// true, are written as Kubernetes reads them, so that input checks only that each line has a link.
func TestSourceLinksKubernetesSchema(t *testing.T) {
	for _, c := range linkedInputs {
		t.Run(filepath.Base(c.name), func(t *testing.T) {
			run := generateLinked(t, c.name, c.options)
			inputLines := strings.Split(run.input, "\n")
			for index := range run.result.Extensions {
				out, links := run.file(index, KubernetesSchemaFile)
				lines := strings.Split(out, "\n")
				start := lineOf(t, out, 1, "openAPIV3Schema:", 1)
				for n := start; n <= len(lines); n++ {
					text := strings.TrimSpace(lines[n-1])
					if text == "" || strings.HasPrefix(text, "- name: ") || text == "openAPIV3Schema:" {
						continue
					}
					link, ok := linkFor(links, n)
					if !ok || len(link.To) == 0 {
						t.Errorf("line %d %q has no link", n, text)
						continue
					}
					if n != link.From.Start || strings.Contains(c.name, "yaml11") {
						continue
					}
					source := inputLines[link.To[0].Start-1]
					if !strings.Contains(unquote(source), unquote(word(text))) {
						t.Errorf("line %d %q points to %q", n, text, source)
					}
				}
			}
		})
	}
}

// word returns the key of a line, or the value of a list item.
func word(line string) string {
	line = strings.TrimPrefix(line, "- ")
	if key, _, ok := strings.Cut(line, ": "); ok {
		return key
	}
	return strings.TrimSuffix(line, ":")
}

// unquote leaves out the quotes, so that "on" and on compare equal.
func unquote(text string) string {
	return strings.NewReplacer(`"`, "", "'", "").Replace(text)
}

func TestSourceLinksHashLine(t *testing.T) {
	// The last line of a description starts with "#": it is text, not a comment.
	input := strings.Join([]string{
		"apiVersion: apiextensions.k8s.io/v1",
		"kind: CustomResourceDefinition",
		"metadata:",
		"  name: paints.example.com",
		"spec:",
		"  group: example.com",
		"  scope: Namespaced",
		"  names: {kind: Paint, plural: paints}",
		"  versions:",
		"    - name: v1",
		"      served: true",
		"      storage: true",
		"      schema:",
		"        openAPIV3Schema:",
		"          type: object",
		"          properties:",
		"            spec:",
		"              type: object",
		"              properties:",
		"                color:",
		"                  type: string",
		"                  default: red",
		"                  description: |",
		"                    The color.",
		"                    # not a comment",
		"                size: {type: integer}",
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "paint.yaml")
	if err := os.WriteFile(path, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	run := generateLinked(t, path, Options{Version: "0.1.0"})
	out, links := run.file(0, DefinitionFile)
	color, hash := exactLine(t, input, "color:", 1), exactLine(t, input, "# not a comment", 1)
	description := sourcemap.Range{Start: exactLine(t, input, "description: |", 1), End: hash}
	expect(t, links, lineOf(t, out, 1, "# not a comment. If left out, the platform uses red.", 1), nil,
		description, one(exactLine(t, input, "default: red", 1)))
	schemas := lineOf(t, out, 1, "  schemas:", 1)
	expect(t, links, lineOf(t, out, schemas, "color:", 1), nil, sourcemap.Range{Start: color, End: hash})
	schema, schemaLinks := run.file(0, KubernetesSchemaFile)
	expect(t, schemaLinks, lineOf(t, schema, 1, "# not a comment", 1), nil, one(hash))
}
