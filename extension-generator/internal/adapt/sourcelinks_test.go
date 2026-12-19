package adapt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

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

// where writes targets as "profile 3-4" and "adapter 7-7", sorted, for comparing.
func where(targets []sourcemap.Target) []string {
	var found []string
	for _, target := range targets {
		found = append(found, target.Source+" "+strconv.Itoa(target.Start)+"-"+strconv.Itoa(target.End))
	}
	slices.Sort(found)
	return found
}

func at(source string, start, end int) string {
	return source + " " + strconv.Itoa(start) + "-" + strconv.Itoa(end)
}

// adapterFile returns the text of the adapter.yaml that a target points to.
func adapterFile(t *testing.T, target sourcemap.Target) string {
	t.Helper()
	data, err := os.ReadFile(target.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// expectLink checks that the link that line of the output picks points to want.
func expectLink(t *testing.T, links []sourcemap.Link, line int, options []string, want ...string) sourcemap.Link {
	t.Helper()
	link, ok := linkFor(links, line)
	if !ok {
		t.Errorf("line %d has no link", line)
		return link
	}
	slices.Sort(want)
	if got := where(link.To); !slices.Equal(got, want) || !slices.Equal(link.Options, options) {
		t.Errorf("line %d: got %v %v, want %v %v", line, got, link.Options, want, options)
	}
	return link
}

func TestAdaptLinks(t *testing.T) {
	catalog := testCatalog(t)
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(moduleRoot, "testdata/profiles", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	t.Run("two Conditions", func(t *testing.T) {
		profile := read("plain-crd-valid.yaml")
		result, err := Adapt("profile.yaml", []byte(profile), catalog, Options{Namespace: "demo", Links: true})
		if err != nil {
			t.Fatal(err)
		}
		out := string(result.Data)
		apiVersion, ok := linkFor(result.Links, lineOf(t, out, 1, "apiVersion: data.example.com/v1", 1))
		if !ok {
			t.Fatal("apiVersion has no link")
		}
		var adapterTarget sourcemap.Target
		for _, target := range apiVersion.To {
			if target.Source == "adapter" {
				adapterTarget = target
			}
		}
		if !strings.HasSuffix(adapterTarget.Path, "data.example.com/database/0.3.0/adapter.yaml") {
			t.Fatalf("apiVersion points to %+v", apiVersion.To)
		}
		adapter := adapterFile(t, adapterTarget)
		group := lineOf(t, adapter, 1, "  group: data.example.com", 1)
		kind := lineOf(t, adapter, 1, "  kind: Database", 1)
		extension := lineOf(t, adapter, 1, "extension: ", 1)
		profileName := lineOf(t, profile, 1, "  name: plain-crd-valid", 1)
		for nth, condition := range []string{"orders-db", "reports-db"} {
			name := lineOf(t, profile, 1, "- name: "+condition, 1)
			// Each resource points to its own Condition.
			start := lineOf(t, out, 1, "apiVersion: data.example.com/v1", nth+1)
			expectLink(t, result.Links, start, nil, at("adapter", group, group), at("profile", lineOf(t, profile, name, "type: v1", 1), lineOf(t, profile, name, "type: v1", 1)))
			expectLink(t, result.Links, lineOf(t, out, start, "kind: Database", 1), nil, at("adapter", kind, kind))
			expectLink(t, result.Links, lineOf(t, out, start, "name: plain-crd-valid-"+condition, 1), nil, at("profile", profileName, profileName), at("profile", name, name))
			expectLink(t, result.Links, lineOf(t, out, start, "namespace: demo", 1), []string{"namespace"})
			expectLink(t, result.Links, lineOf(t, out, start, "runtimeconditions.io/profile:", 1), nil, at("profile", profileName, profileName))
			expectLink(t, result.Links, lineOf(t, out, start, "runtimeconditions.io/condition:", 1), nil, at("profile", name, name))
			reference := lineOf(t, profile, 1, "  - https://platform.example.com/extensions/data.example.com/database:0.3.0", 1)
			expectLink(t, result.Links, lineOf(t, out, start, "runtimeconditions.io/extension:", 1), nil, at("adapter", extension, extension), at("profile", reference, reference))
			engine := lineOf(t, profile, name, "engine:", 1)
			expectLink(t, result.Links, lineOf(t, out, start, "  engine:", 1), nil, at("profile", engine, engine))
			interfaceLine := lineOf(t, profile, name, "interface:", 1)
			spec := lineOf(t, out, start, "spec:", 1)
			expectLink(t, result.Links, spec, nil, at("profile", interfaceLine, engine+boolInt(nth == 0)))
		}
		optional := lineOf(t, profile, 1, "optional: true", 1)
		expectLink(t, result.Links, lineOf(t, out, 1, "runtimeconditions.io/optional:", 1), nil, at("profile", optional, optional))
		checkAdaptLinks(t, result, profile)
	})

	t.Run("a renamed field and nested values", func(t *testing.T) {
		for _, c := range []struct {
			profile, output, field string
			renamed                bool
		}{
			{"spec-type-valid.yaml", "  type: public", "networkType: public", true},
			{"edge-cases-valid.yaml", "    format: pdf", "format: pdf", false},
			{"edge-cases-valid.yaml", "    name: report-settings", "name: report-settings", false},
		} {
			profile := read(c.profile)
			result, err := Adapt("profile.yaml", []byte(profile), catalog, Options{Links: true})
			if err != nil {
				t.Fatal(err)
			}
			line := lineOf(t, profile, 1, c.field, 1)
			link, ok := linkFor(result.Links, lineOf(t, string(result.Data), 1, c.output, 1))
			if !ok || !slices.Contains(where(link.To), at("profile", line, line)) {
				t.Errorf("%s: %s: got %+v", c.profile, c.output, link)
				continue
			}
			if c.renamed {
				var renames sourcemap.Target
				for _, target := range link.To {
					if target.Source == "adapter" {
						renames = target
					}
				}
				adapter := adapterFile(t, renames)
				if renames.Start != lineOf(t, adapter, 1, "- interfaceField: networkType", 1) {
					t.Errorf("the renamed field points to %+v, want the renames item", renames)
				}
			}
			checkAdaptLinks(t, result, profile)
		}
	})

	t.Run("a Condition without a name", func(t *testing.T) {
		data := profile("demo", redisExtension, "  - kind: platform.demoteam.io.redis\n    interface:\n      type: v1alpha1\n      size: small\n")
		result, err := Adapt("profile.yaml", data, catalog, Options{Links: true})
		if err != nil {
			t.Fatal(err)
		}
		link, ok := linkFor(result.Links, lineOf(t, string(result.Data), 1, "name: demo-redis", 1))
		got := where(link.To)
		if !ok || len(got) != 2 || !strings.HasPrefix(got[0], "adapter ") {
			t.Errorf("metadata.name: got %v", got)
		}
		item := lineOf(t, string(data), 1, "- kind: platform.demoteam.io.redis", 1)
		expectLink(t, result.Links, lineOf(t, string(result.Data), 1, "runtimeconditions.io/condition:", 1), nil, at("profile", item, item+3))
	})

	t.Run("no links unless asked", func(t *testing.T) {
		result, err := Adapt("profile.yaml", []byte(read("plain-crd-valid.yaml")), catalog, Options{})
		if err != nil || result.Links != nil {
			t.Errorf("got %v, %v", result.Links, err)
		}
	})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// checkAdaptLinks checks that every link points inside the output, the Profile and adapter.yaml.
func checkAdaptLinks(t *testing.T, result Result, profile string) {
	t.Helper()
	if result.linkError != nil {
		t.Errorf("no links: %v", result.linkError)
	}
	outputLines := strings.Count(string(result.Data), "\n") + 1
	profileLines := strings.Count(profile, "\n") + 1
	for _, link := range result.Links {
		if link.From.Start < 1 || link.From.Start > link.From.End || link.From.End > outputLines || len(link.To) == 0 && len(link.Options) == 0 {
			t.Errorf("bad link %+v", link)
		}
		for _, target := range link.To {
			limit := profileLines
			if target.Source == "adapter" {
				limit = strings.Count(adapterFile(t, target), "\n") + 1
			} else if target.Source != "profile" {
				t.Errorf("bad source in %+v", link)
			}
			if target.Start < 1 || target.Start > target.End || target.End > limit {
				t.Errorf("%+v is outside its text", link)
			}
		}
	}
}

// adaptProblems runs Adapt on a Profile that has problems, with and without links, and returns
// its problems. The message is the same both ways.
func adaptProblems(t *testing.T, catalog *Catalog, profile []byte) (string, []Problem) {
	t.Helper()
	_, err := Adapt("profile.yaml", profile, catalog, Options{Links: true})
	_, plain := Adapt("profile.yaml", profile, catalog, Options{})
	if err == nil || plain == nil {
		t.Fatalf("no error")
	}
	if err.Error() != plain.Error() {
		t.Errorf("the message changes with links:\n%s\n%s", err, plain)
	}
	var problems *Error
	if !errors.As(err, &problems) {
		t.Fatalf("%T is not an *Error: %v", err, err)
	}
	return err.Error(), problems.Problems
}

// expectProblem checks the nth problem: its Condition, field and lines.
func expectProblem(t *testing.T, problems []Problem, nth int, condition, field string, want ...string) {
	t.Helper()
	if nth >= len(problems) {
		t.Errorf("got %d problems: %+v", len(problems), problems)
		return
	}
	problem := problems[nth]
	slices.Sort(want)
	if got := where(problem.To); problem.Condition != condition || problem.Field != field || !slices.Equal(got, want) {
		t.Errorf("problem %d: got %q %q %v, want %q %q %v", nth, problem.Condition, problem.Field, got, condition, field, want)
	}
}

func TestProblemPlaces(t *testing.T) {
	catalog := testCatalog(t)

	t.Run("every invalid Profile", func(t *testing.T) {
		// The test catalog and the input of the YAML 1.1 Profiles.
		dir := t.TempDir()
		for _, run := range catalogRuns {
			writeCatalog(t, dir, run.inputs, run.version, run.renames...)
		}
		writeCatalog(t, dir, []string{"testdata/inputs/yaml11-xrd.yaml"}, "0.1.0")
		all, err := LoadCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		files, err := filepath.Glob(filepath.Join(moduleRoot, "testdata/profiles/*-invalid.yaml"))
		if err != nil || len(files) == 0 {
			t.Fatal("no invalid Profiles")
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			message, problems := adaptProblems(t, all, data)
			lines := strings.Count(string(data), "\n") + 1
			if len(problems) == 0 {
				t.Errorf("%s: no problems for %s", file, message)
			}
			for _, problem := range problems {
				if problem.Field != "" && !strings.Contains(message, strings.ReplaceAll(problem.Field, ".", "/")) && !strings.Contains(message, problem.Field) {
					t.Errorf("%s: the message does not name %s", file, problem.Field)
				}
				for _, target := range problem.To {
					if target.Source == "profile" && (target.Start < 1 || target.End > lines) {
						t.Errorf("%s: %+v is outside the Profile", file, target)
					}
				}
			}
		}
	})

	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(moduleRoot, "testdata/profiles", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	line := func(data []byte, substring string) string {
		n := lineOf(t, string(data), 1, substring, 1)
		return at("profile", n, n)
	}

	t.Run("a value that is not in the enum", func(t *testing.T) {
		data := read("crossplane-redis-cache-invalid.yaml")
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "cache", "interface.size", line(data, "size: huge"))
	})

	t.Run("a missing required field", func(t *testing.T) {
		data := read("kratix-application-release-invalid.yaml")
		_, problems := adaptProblems(t, catalog, data)
		start, end := lineOf(t, string(data), 1, "interface:", 1), lineOf(t, string(data), 1, "image: ghcr.io", 1)
		expectProblem(t, problems, 0, "app", "interface", at("profile", start, end))
	})

	t.Run("an unknown field", func(t *testing.T) {
		data := read("kratix-redis-invalid.yaml")
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "cache", "interface", line(data, "colour: red"))
	})

	t.Run("several problems in order, and a Condition without a name", func(t *testing.T) {
		data := profile("demo", redisExtension+"  - "+testPrefix+"/crossplane.demoteam.io/rediscache:0.1.0\n",
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    interface:\n      type: v1beta1\n"+
				"  - kind: crossplane.demoteam.io.rediscache\n    interface:\n      type: v1alpha1\n      size: huge\n      colour: red\n")
		message, problems := adaptProblems(t, catalog, data)
		if strings.Index(message, "condition cache") > strings.Index(message, "condition conditions[1]") {
			t.Fatalf("unexpected order: %s", message)
		}
		adapterTarget := problems[0].To[len(problems[0].To)-1]
		if adapterTarget.Source != "adapter" || !strings.Contains(adapterFile(t, adapterTarget), "versions: [v1alpha1]") {
			t.Errorf("the unknown interface type does not point to resource.versions: %+v", problems[0].To)
		}
		versions := lineOf(t, adapterFile(t, adapterTarget), 1, "versions:", 1)
		expectProblem(t, problems, 0, "cache", "", line(data, "type: v1beta1"), at("adapter", versions, versions))
		// The schema problems are sorted as the message lists them.
		expectProblem(t, problems, 1, "conditions[1]", "interface", line(data, "colour: red"))
		expectProblem(t, problems, 2, "conditions[1]", "interface.size", line(data, "size: huge"))
	})

	t.Run("two Conditions with the same resource name", func(t *testing.T) {
		data := profile("demo", redisExtension, redisCondition+"  - name: Cache\n    kind: platform.demoteam.io.redis\n    interface: {type: v1alpha1}\n")
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "", "", line(data, "- name: cache"), line(data, "- name: Cache"))
	})

	t.Run("the extension of another kind", func(t *testing.T) {
		data := profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    extension: "+testPrefix+"/crossplane.demoteam.io/rediscache:0.1.0\n    interface: {type: v1alpha1}\n")
		_, problems := adaptProblems(t, catalog, data)
		if len(problems) != 1 || len(problems[0].To) != 2 || problems[0].To[1].Source != "adapter" ||
			!strings.HasPrefix(strings.Split(adapterFile(t, problems[0].To[1]), "\n")[problems[0].To[1].Start-1], "kind: crossplane.demoteam.io.rediscache") {
			t.Fatalf("got %+v", problems)
		}
		expectProblem(t, problems, 0, "cache", "", line(data, "extension: "), where(problems[0].To[1:])[0])
	})

	t.Run("problems with the whole Profile", func(t *testing.T) {
		data := profile("null", redisExtension, redisCondition)
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "", "", line(data, "name: null"))
		broken := []byte("apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata:\n  name: demo\n  labels: [a\n")
		message, problems := adaptProblems(t, catalog, broken)
		if !strings.Contains(message, "yaml: line ") || len(problems) != 1 || len(problems[0].To) != 1 {
			t.Fatalf("got %s %+v", message, problems)
		}
	})

	t.Run("a resource name that is too long", func(t *testing.T) {
		data := profile(strings.Repeat("a", 60), redisExtension, redisCondition)
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "cache", "", line(data, "  name: aaaa"), line(data, "- name: cache"))
	})

	t.Run("a problem that Kubernetes finds", func(t *testing.T) {
		dir := t.TempDir()
		writeCatalog(t, dir, []string{"testdata/inputs/nested-xrd.yaml"}, "0.1.0")
		nested, err := LoadCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		data := profile("demo", "  - "+testPrefix+"/apps.example.com/webservice:0.1.0\n",
			"  - name: web\n    kind: apps.example.com.webservice\n    interface:\n      type: v1alpha1\n      image: nginx\n      ports:\n"+
				"        - name: http\n          port: 80\n        - name: http\n          port: 81\n")
		_, problems := adaptProblems(t, nested, data)
		second := lineOf(t, string(data), 1, "- name: http", 2)
		expectProblem(t, problems, 0, "web", "interface.ports[1]", at("profile", second, second+1))
	})

	t.Run("a CEL rule", func(t *testing.T) {
		if !kube.Runs(kube.CheckCEL) {
			t.Skip("this build does not run CEL rules")
		}
		data := profile("demo", queueExtension, "  - name: queue\n    kind: messaging.example.com.queue\n    interface:\n      type: v1beta1\n      retention: 30m\n")
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "queue", "interface.retention", line(data, "retention: 30m"))
	})
}

func TestFieldSteps(t *testing.T) {
	for path, want := range map[string][]string{
		"interface":                   {"interface"},
		"interface.ports[0].protocol": {"interface", "ports", "0", "protocol"},
		"interface.labels[a.b]":       {"interface", "labels", "a.b"},
		"interface.matrix[1][2]":      {"interface", "matrix", "1", "2"},
	} {
		if got := fieldSteps(path); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

func TestYAMLProblemPlaces(t *testing.T) {
	catalog := testCatalog(t)
	head := "apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata:\n  name: x\nconditions:\n"
	line := func(data []byte, substring string) string {
		n := lineOf(t, string(data), 1, substring, 1)
		return at("profile", n, n)
	}

	// yaml.v3 counts the line of a parser problem from 0 and the line of a scanner problem from 1.
	// The message names the line counted from 1 in both cases, the same line as the problem.
	for _, c := range []struct {
		name, profile, want string
	}{
		{"an unclosed flow list (parser)", "  - name: a\n    interface: [unclosed\n  - b: c\n", "interface: [unclosed"},
		{"an unclosed flow mapping (parser)", "  - name: a\n    kind: k\n    interface: {type: v1, size: small\n", "interface: {type"},
		{"a bad indent in a block mapping (parser)", "  - name: a\n    kind: k\n    interface:\n      type: v1\n     size: small\n", "- name: a"},
		{"a colon in a value (scanner)", "  - name: a: b\n", "- name: a: b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := []byte(head + c.profile)
			message, problems := adaptProblems(t, catalog, data)
			if !strings.Contains(message, "yaml: line ") {
				t.Fatalf("not a YAML error: %s", message)
			}
			expectProblem(t, problems, 0, "", "", line(data, c.want))
			if want := fmt.Sprintf("yaml: line %d: ", lineOf(t, string(data), 1, c.want, 1)); !strings.Contains(message, want) {
				t.Errorf("the message does not name the line of the problem (%q): %s", want, message)
			}
		})
	}

	t.Run("a document that is not a Profile", func(t *testing.T) {
		data := []byte("apiVersion: runtimeconditions.io/v1alpha1\nkind: Something\nmetadata:\n  name: x\n")
		_, problems := adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "", "", line(data, "kind: Something"))
		data = []byte("apiVersion: v1\nkind: ConfigMap\n")
		_, problems = adaptProblems(t, catalog, data)
		expectProblem(t, problems, 0, "", "", line(data, "apiVersion: v1"), line(data, "kind: ConfigMap"))
	})

	t.Run("Conditions that share an interface through an alias", func(t *testing.T) {
		kind := "    kind: crossplane.demoteam.io.rediscache\n"
		data := profile("demo", "  - "+testPrefix+"/crossplane.demoteam.io/rediscache:0.1.0\n",
			"  - name: a\n"+kind+"    interface: &base\n      type: v1alpha1\n      size: huge\n"+
				"  - name: b\n"+kind+"    interface: *base\n"+
				"  - name: c\n"+kind+"    interface:\n      <<: *base\n      type: v1alpha1\n")
		_, problems := adaptProblems(t, catalog, data)
		size := line(data, "size: huge")
		expectProblem(t, problems, 0, "a", "interface.size", size)
		expectProblem(t, problems, 1, "b", "interface.size", size, line(data, "interface: *base"))
		c := lineOf(t, string(data), 1, "- name: c", 1)
		expectProblem(t, problems, 2, "c", "interface.size", size, at("profile", c+2, c+4))
	})
}

func TestBlockScalarLinks(t *testing.T) {
	catalog := testCatalog(t)
	data := profile("demo", "  - https://platform.example.com/extensions/labs.example.com/sandbox:0.4.0\n",
		"  - name: lab\n    kind: labs.example.com.sandbox\n    interface:\n      type: v1\n      init: |\n        line one\n        # line two\n")
	result, err := Adapt("profile.yaml", data, catalog, Options{Links: true})
	if err != nil {
		t.Fatal(err)
	}
	out, text := string(result.Data), string(data)
	// Each line of the block maps to its own line; the key line maps to the whole block, also its
	// last line, which starts with "#".
	key, first, second := lineOf(t, text, 1, "init: |", 1), lineOf(t, text, 1, "line one", 1), lineOf(t, text, 1, "# line two", 1)
	expectLink(t, result.Links, lineOf(t, out, 1, "init: |", 1), nil, at("profile", key, second))
	expectLink(t, result.Links, lineOf(t, out, 1, "line one", 1), nil, at("profile", first, first))
	expectLink(t, result.Links, lineOf(t, out, 1, "# line two", 1), nil, at("profile", second, second))
}
