package playground

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
)

const (
	moduleRoot = "../.."
	testPrefix = "https://platform.example.com/extensions"
)

// inputCases are the Kratix and Crossplane inputs of this repository and every file in
// testdata/inputs, with the options that each one needs. Inputs are relative to moduleRoot.
var inputCases = []struct {
	input   string
	version string
	renames []string
}{
	{"../kratix/manifests/promises/redis.yaml", "", nil},
	{"../kratix/manifests/promises/application-release.yaml", "", nil},
	{"../crossplane/manifests/platform/xrd-redis-cache.yaml", "0.1.0", nil},
	{"../crossplane/manifests/platform/xrd-application-release.yaml", "0.1.0", nil},
	{"testdata/inputs/complex-promise.yaml", "", nil},
	{"testdata/inputs/edge-cases-xrd.yaml", "0.1.0", nil},
	{"testdata/inputs/free-form-promise.yaml", "", nil},
	{"testdata/inputs/kubernetes-rules-xrd.yaml", "1.2.3", nil},
	{"testdata/inputs/multi-document.yaml", "0.2.0", nil},
	{"testdata/inputs/multi-version-promise.yaml", "", nil},
	{"testdata/inputs/nested-xrd.yaml", "0.1.0", nil},
	{"testdata/inputs/plain-crd.yaml", "0.3.0", nil},
	{"testdata/inputs/postgresql-promise.yaml", "", nil},
	{"testdata/inputs/renamed-field-crd.yaml", "0.1.0", []string{"type=networkType"}},
	{"testdata/inputs/spec-type-xrd.yaml", "0.1.0", []string{"type=networkType"}},
	{"testdata/inputs/yaml11-xrd.yaml", "0.1.0", nil},
}

func readInput(t *testing.T, name string) Input {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(moduleRoot, name))
	if err != nil {
		t.Fatal(err)
	}
	return Input{Name: name, Data: string(data)}
}

// TestEveryInputIsCovered keeps inputCases complete when a file is added to testdata/inputs.
func TestEveryInputIsCovered(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(moduleRoot, "testdata/inputs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := "testdata/inputs/" + entry.Name()
		if !slices.ContainsFunc(inputCases, func(c struct {
			input   string
			version string
			renames []string
		}) bool {
			return c.input == name
		}) {
			t.Errorf("%s is not in inputCases", name)
		}
	}
}

// TestStarterProfile checks that Adapt accepts the starter Profile of every generated extension
// unchanged, and that it becomes one resource of the extension's platform kind and starter
// interface type.
func TestStarterProfile(t *testing.T) {
	count := 0
	for _, c := range inputCases {
		t.Run(filepath.Base(c.input), func(t *testing.T) {
			result, err := Generate([]Input{readInput(t, c.input)}, GenerateOptions{IDPrefix: testPrefix, Version: c.version, Renames: c.renames})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Extensions) == 0 {
				t.Fatal("no extension")
			}
			for _, extension := range result.Extensions {
				count++
				var adapter struct {
					Resource struct {
						Group    string   `yaml:"group"`
						Kind     string   `yaml:"kind"`
						Versions []string `yaml:"versions"`
					} `yaml:"resource"`
				}
				for name, data := range extension.Files {
					if result.Files[name] != data {
						t.Errorf("%s: the files of the extension and of the result differ", name)
					}
					if strings.HasSuffix(name, "/adapter.yaml") {
						if err := yaml.Unmarshal([]byte(data), &adapter); err != nil {
							t.Fatal(err)
						}
					}
				}
				if len(extension.Files) != 3 || !slices.Equal(extension.InterfaceTypes, adapter.Resource.Versions) {
					t.Errorf("%s: %d files, interface types %v, adapter versions %v", extension.ID, len(extension.Files), extension.InterfaceTypes, adapter.Resource.Versions)
				}
				if extension.Version == "" || !strings.Contains(extension.ID, "/"+extension.Version+"/") {
					t.Errorf("%s: version %q", extension.ID, extension.Version)
				}
				if !slices.Contains(extension.InterfaceTypes, extension.StarterType) {
					t.Errorf("%s: starter type %q is not one of %v", extension.ID, extension.StarterType, extension.InterfaceTypes)
				}
				// The starter Profile names the other interface types, if there are any.
				others := strings.Contains(extension.StarterProfile, "# Other interface types of this kind: ")
				if others != (len(extension.InterfaceTypes) > 1) {
					t.Errorf("%s: interface types %v, but the starter Profile:\n%s", extension.ID, extension.InterfaceTypes, extension.StarterProfile)
				}
				adapted, err := Adapt(extension.StarterProfile, result.Files, AdaptOptions{})
				if err != nil {
					t.Fatalf("%s: %v\nstarter Profile:\n%s", extension.ID, err, extension.StarterProfile)
				}
				want := Written{
					Condition:  strings.ToLower(adapter.Resource.Kind),
					APIVersion: adapter.Resource.Group + "/" + extension.StarterType,
					Kind:       adapter.Resource.Kind,
					Name:       starterProfileName + "-" + strings.ToLower(adapter.Resource.Kind),
				}
				if len(adapted.Written) != 1 || adapted.Written[0] != want || len(adapted.Skipped) != 0 || adapted.Resources == "" {
					t.Errorf("%s: written %v, want %v; skipped %v", extension.ID, adapted.Written, want, adapted.Skipped)
				}
				// The files of the extension alone are a catalog too.
				if _, err := Adapt(extension.StarterProfile, extension.Files, AdaptOptions{Namespace: "demo"}); err != nil {
					t.Errorf("%s: %v", extension.ID, err)
				}
			}
		})
	}
	if count < len(inputCases) {
		t.Errorf("%d extensions for %d inputs", count, len(inputCases))
	}
}

func TestGenerateErrors(t *testing.T) {
	redis := readInput(t, "../kratix/manifests/promises/redis.yaml")
	for _, c := range []struct {
		name    string
		inputs  []Input
		options GenerateOptions
		want    string
	}{
		{"invalid YAML", []Input{{Name: "bad.yaml", Data: "kind: [unclosed"}}, GenerateOptions{IDPrefix: testPrefix}, "bad.yaml"},
		{"no prefix", []Input{redis}, GenerateOptions{}, "Extension ID prefix is required"},
		{"http prefix", []Input{redis}, GenerateOptions{IDPrefix: "http://platform.example.com"}, `Extension ID prefix "http://platform.example.com" must be an https URL`},
		{"bad version", []Input{redis}, GenerateOptions{IDPrefix: testPrefix, Version: "one"}, `Version "one" is not a semantic version`},
		{"bad rename", []Input{redis}, GenerateOptions{IDPrefix: testPrefix, Renames: []string{"size"}}, `rename "size" must be <field>=<new name>`},
		{"XRD without version", []Input{readInput(t, "../crossplane/manifests/platform/xrd-redis-cache.yaml")}, GenerateOptions{IDPrefix: testPrefix}, "set Version"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Generate(c.inputs, c.options)
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "--") {
				t.Errorf("got %v, want %q and no flag name", err, c.want)
			}
		})
	}
}

func TestAdaptErrors(t *testing.T) {
	result, err := Generate([]Input{readInput(t, "../crossplane/manifests/platform/xrd-redis-cache.yaml")}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	starter := result.Extensions[0].StarterProfile
	for _, c := range []struct {
		name    string
		profile string
		files   map[string]string
		options AdaptOptions
		want    string
	}{
		{"wrong enum value", strings.Replace(starter, "type: v1alpha1", "type: v1alpha1\n      size: huge", 1), result.Files, AdaptOptions{}, "interface does not match the schema"},
		{"unknown field", strings.Replace(starter, "type: v1alpha1", "type: v1alpha1\n      colour: red", 1), result.Files, AdaptOptions{}, "colour"},
		{"not a Profile", "kind: Other", result.Files, AdaptOptions{}, "expected a RuntimeConditionsProfile"},
		{"no catalog", starter, map[string]string{}, AdaptOptions{}, "no adapter.yaml found in the catalog"},
		{"bad path", starter, map[string]string{"../adapter.yaml": ""}, AdaptOptions{}, "is not a relative path"},
		{"bad namespace", starter, result.Files, AdaptOptions{Namespace: "Bad_NS"}, `Namespace "Bad_NS" is not a valid namespace name`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.profile == starter && c.name != "no catalog" && c.name != "bad path" && c.name != "bad namespace" {
				t.Fatalf("the test did not change the starter Profile:\n%s", starter)
			}
			if _, err := Adapt(c.profile, c.files, c.options); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// TestSample checks the placeholder values for the keywords that the demo inputs do not use.
func TestSample(t *testing.T) {
	for _, c := range []struct {
		schema, want string
	}{
		{"{type: string, pattern: '^[0-9]+m?$'}", `"0"`},
		{"{type: string, pattern: '^(dev|prod)$'}", "dev"},
		{"{type: string, pattern: '^[a-z]{3,5}-[0-9]{2}$'}", "aaa-00"},
		{"{type: string, format: date-time}", `"2026-01-01T00:00:00Z"`},
		{"{type: string, minLength: 10}", "examplexxx"},
		{"{type: string, maxLength: 3}", "exa"},
		{"{type: [string, 'null']}", "example"},
		{"{type: integer, minimum: 5}", "5"},
		{"{type: integer, exclusiveMinimum: 5}", "6"},
		{"{type: integer, maximum: 0}", "0"},
		{"{type: integer, minimum: 3, multipleOf: 2}", "4"},
		{"{type: number, exclusiveMaximum: 1}", "0.5"},
		{"{type: boolean}", "true"},
		{"{enum: [null, b, c]}", "b"},
		{"{type: string, default: x}", "x"},
		{"{anyOf: [{type: integer}, {type: string}]}", "1"},
		{"{type: array, minItems: 2, items: {type: string}}", "[example, example2]"},
		{"{type: array, minItems: 2, items: {enum: [a, b]}}", "[a, b]"},
		{"{type: array, minItems: 3, items: {type: string, enum: [a, b]}}", "[a, b, a]"},
		{"{type: array, minItems: 2, items: {type: string, pattern: '^[a-z]+$'}}", "[example, exampleb]"},
		{"{type: array, minItems: 2, items: {type: string, maxLength: 7}}", "[example, exampl2]"},
		{"{type: array, minItems: 2, items: {type: string, format: date}}", `["2026-01-01", "2026-01-01"]`},
		{"{type: array, minItems: 2, items: {type: string, default: x}}", "[x, x]"},
		{"{type: array, minItems: 2, x-kubernetes-list-type: set, items: {type: integer}}", "[1, 2]"},
		{"{type: array, minItems: 2, items: {type: string, pattern: '^(dev|prod)$'}}", "[dev, prod]"},
		{"{type: array, minItems: 2, items: {type: object, required: [name], properties: {name: {type: string}}}}", "- name: example\n- name: example2"},
		{"{type: string, pattern: '^[0-9]+$', minLength: 3}", `"000"`},
		{"{type: number}", "1"},
		{"{type: number, multipleOf: 0.25, minimum: 0.1}", "1.25"},
		{"{type: object, minProperties: 2, additionalProperties: {type: string}}", "key1: example\nkey2: example"},
		{"{type: object, minProperties: 1, properties: {a: {type: string}, b: {type: integer}}}", "a: example"},
		{"{type: object, required: [apiVersion, kind], properties: {kind: {type: string}, apiVersion: {type: string}}}", "kind: ConfigMap\napiVersion: v1"},
	} {
		var schema yaml.Node
		if err := yaml.Unmarshal([]byte(c.schema), &schema); err != nil {
			t.Fatal(err)
		}
		value := sample(schema.Content[0], "", 0)
		out, err := yaml.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.schema, got, c.want)
		}
	}
}

func TestSkippedChecks(t *testing.T) {
	// The normal build runs every check; the slim build lists at least the CEL rules.
	skipped := SkippedChecks()
	if (len(skipped) == 0) == slices.Contains(skipped, "CEL rules (x-kubernetes-validations)") {
		t.Errorf("skipped %q", skipped)
	}
}

// starterCRD is a CustomResourceDefinition whose spec has one required field, from a flow-style
// schema.
func starterCRD(field, schema string) string {
	return `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.starter.example.com
spec:
  group: starter.example.com
  scope: Namespaced
  names: {kind: Widget, plural: widgets, singular: widget, listKind: WidgetList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              required: [` + field + `]
              properties:
                ` + field + `: ` + schema + `
`
}

// TestStarterProfileVersion checks that the starter Profile of a Promise with several versions
// uses the storage version, which is not the first one, and names the other interface type.
func TestStarterProfileVersion(t *testing.T) {
	result, err := Generate([]Input{readInput(t, "testdata/inputs/multi-version-promise.yaml")}, GenerateOptions{IDPrefix: testPrefix})
	if err != nil {
		t.Fatal(err)
	}
	extension := result.Extensions[0]
	starter := extension.StarterProfile
	if !slices.Equal(extension.InterfaceTypes, []string{"v1beta1", "v1"}) || extension.StarterType != "v1" ||
		!strings.Contains(starter, ", interface type v1.\n") || !strings.Contains(starter, "\n      type: v1\n") ||
		!strings.Contains(starter, "# Other interface types of this kind: v1beta1. ") {
		t.Errorf("interface types %v, starter type %s, starter Profile:\n%s", extension.InterfaceTypes, extension.StarterType, starter)
	}
}

// TestStarterProfileSchemas checks that Adapt accepts the starter Profile unchanged for schemas
// where a placeholder could break a pattern, a length, an enum or unique items, and for a schema
// that nests deeply.
func TestStarterProfileSchemas(t *testing.T) {
	deep := "{type: string}"
	for range 40 {
		deep = "{type: object, required: [f], properties: {f: " + deep + "}}"
	}
	for _, schema := range []string{
		deep,
		"{type: array, minItems: 2, items: {type: string, pattern: '^[a-z]+$'}}",
		"{type: array, minItems: 2, items: {type: string, maxLength: 7}}",
		"{type: array, minItems: 3, items: {type: string, enum: [a, b]}}",
		"{type: array, minItems: 2, items: {type: string, format: date}}",
		"{type: array, minItems: 2, x-kubernetes-list-type: set, items: {type: integer, maximum: 5}}",
		"{type: array, minItems: 2, x-kubernetes-list-type: set, items: {type: string}}",
		"{type: array, minItems: 2, x-kubernetes-list-type: map, x-kubernetes-list-map-keys: [name], items: {type: object, required: [name], properties: {name: {type: string}}}}",
		"{type: array, minItems: 2, x-kubernetes-list-type: map, x-kubernetes-list-map-keys: [port], items: {type: object, required: [port], properties: {port: {type: integer}}}}",
		"{type: string, pattern: '^[0-9]+$', minLength: 3}",
		"{type: string, pattern: '^[a-z]+-[0-9]+$', maxLength: 3}",
		"{type: object, minProperties: 2, additionalProperties: {type: string}}",
		"{type: number}",
		"{type: number, multipleOf: 0.25, minimum: 0.1}",
		"{type: string, format: mac}",
		"{type: string, format: bsonobjectid}",
		"{type: string, format: k8s-long-name}",
		"{type: array, minItems: 2, x-kubernetes-list-type: set, items: {type: string, pattern: '^(dev|prod)$'}}",
	} {
		t.Run(schema, func(t *testing.T) {
			result, err := Generate([]Input{{Name: "widget.yaml", Data: starterCRD("field", schema)}}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
			if err != nil {
				t.Fatal(err)
			}
			starter := result.Extensions[0].StarterProfile
			if _, err := Adapt(starter, result.Files, AdaptOptions{}); err != nil {
				t.Errorf("%v\nstarter Profile:\n%s", err, starter)
			}
			if strings.Contains(starter, "!!") {
				t.Errorf("the starter Profile has a YAML tag:\n%s", starter)
			}
		})
	}
}

// hintLines returns the commented-out lines of optional fields in a starter Profile, and whether
// it ends them with the line that counts the fields left out.
func hintLines(t *testing.T, starter string) ([]string, bool) {
	t.Helper()
	var hints []string
	more := false
	inHints := false
	for _, line := range strings.Split(starter, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == hintsHeader:
			inHints = true
		case inHints && strings.HasPrefix(trimmed, "# ... and "):
			more = true
		case inHints && strings.HasPrefix(line, "      # "):
			hints = append(hints, line)
		default:
			inHints = false
		}
	}
	return hints, more
}

// TestStarterProfileHints checks, for every input, that Adapt accepts the starter Profile with
// any one optional field uncommented, that the field then is in the Condition, and that no
// optional field is left out while there is room for it.
func TestStarterProfileHints(t *testing.T) {
	total := 0
	for _, c := range inputCases {
		t.Run(filepath.Base(c.input), func(t *testing.T) {
			result, err := Generate([]Input{readInput(t, c.input)}, GenerateOptions{IDPrefix: testPrefix, Version: c.version, Renames: c.renames})
			if err != nil {
				t.Fatal(err)
			}
			for _, extension := range result.Extensions {
				starter := extension.StarterProfile
				hints, more := hintLines(t, starter)
				total += len(hints)
				optional := optionalCount(t, extension)
				if len(hints) > maxHints || (optional <= maxHints && (len(hints) != optional || more)) || (optional > maxHints && !more) {
					t.Errorf("%s: %d hints for %d optional fields, more %v:\n%s", extension.ID, len(hints), optional, more, starter)
				}
				for _, hint := range hints {
					uncommented := strings.Replace(starter, hint, strings.Replace(hint, "# ", "", 1), 1)
					if _, err := Adapt(uncommented, result.Files, AdaptOptions{}); err != nil {
						t.Errorf("%s: with %q uncommented: %v", extension.ID, strings.TrimSpace(hint), err)
						continue
					}
					var profile struct {
						Conditions []struct {
							Interface map[string]any `yaml:"interface"`
						} `yaml:"conditions"`
					}
					if err := yaml.Unmarshal([]byte(uncommented), &profile); err != nil {
						t.Fatal(err)
					}
					name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(hint), "# "), ":")
					var key string
					if err := yaml.Unmarshal([]byte(name), &key); err != nil {
						t.Fatal(err)
					}
					if _, ok := profile.Conditions[0].Interface[key]; !ok {
						t.Errorf("%s: with %q uncommented, interface has no %s", extension.ID, strings.TrimSpace(hint), key)
					}
				}
			}
		})
	}
	if total == 0 {
		t.Error("no input has optional fields")
	}
}

// optionalCount counts the optional fields under interface of the starter interface type.
func optionalCount(t *testing.T, extension Extension) int {
	t.Helper()
	read, err := readDefinition(extension.Files, extensionPath(extension))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range read.Spec.Schemas {
		if item.AppliesToKind != extension.Kind || item.AppliesToInterfaceType != extension.StarterType {
			continue
		}
		iface := get(get(&item.Schema, "properties"), "interface")
		required := map[string]bool{"type": true}
		if list := get(iface, "required"); list != nil {
			for _, name := range list.Content {
				required[name.Value] = true
			}
		}
		count := 0
		if properties := get(iface, "properties"); properties != nil {
			for i := 0; i+1 < len(properties.Content); i += 2 {
				if !required[properties.Content[i].Value] {
					count++
				}
			}
		}
		return count
	}
	t.Fatalf("%s: no schema", extension.ID)
	return 0
}

func extensionPath(extension Extension) string {
	for name := range extension.Files {
		if strings.HasSuffix(name, "/runtimeconditions.extension.yaml") {
			return name
		}
	}
	return ""
}

// TestRedisCacheHints checks the hints of the Crossplane demo: each value differs from the
// platform's default.
func TestRedisCacheHints(t *testing.T) {
	result, err := Generate([]Input{readInput(t, "../crossplane/manifests/platform/xrd-redis-cache.yaml")}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	hints, more := hintLines(t, result.Extensions[0].StarterProfile)
	want := []string{
		"      # size: medium  # one of small, medium, large; the platform's default is small",
		"      # imagePullPolicy: IfNotPresent  # one of Always, IfNotPresent, Never; the platform's default is Always",
	}
	if !slices.Equal(hints, want) || more {
		t.Errorf("got %q, more %v", hints, more)
	}
}

// TestRuleHints runs in both builds. A value for retention breaks its CEL rule, so neither build
// shows it. The slim build runs no CEL rules, so it also leaves out region, whose rule it cannot
// check. maxSurge takes a number or a percent as text.
func TestRuleHints(t *testing.T) {
	result, err := Generate([]Input{readInput(t, "testdata/inputs/kubernetes-rules-xrd.yaml")}, GenerateOptions{IDPrefix: testPrefix, Version: "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	hints, _ := hintLines(t, result.Extensions[0].StarterProfile)
	has := func(prefix string) bool {
		return slices.ContainsFunc(hints, func(hint string) bool { return strings.HasPrefix(strings.TrimSpace(hint), prefix) })
	}
	slim := len(SkippedChecks()) > 0
	if has("# retention:") || has("# region:") != !slim {
		t.Errorf("slim %v: got %q", slim, hints)
	}
	if !slices.Contains(hints, "      # maxSurge: 1  # a whole number or text") {
		t.Errorf("no maxSurge hint for a number or text: %q", hints)
	}
}

// formatsCRD has a field with a format and a list of type map. Both builds check them.
const formatsCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.checks.example.com
spec:
  group: checks.example.com
  scope: Namespaced
  names: {kind: Widget, plural: widgets, singular: widget, listKind: WidgetList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                start: {type: string, format: date-time}
                ports:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys: [port]
                  items:
                    type: object
                    required: [port]
                    properties:
                      port: {type: integer}
                      name: {type: string}
`

// TestAdaptChecksFormatsAndListMaps runs in both builds: each rejects a bad date-time, with the
// schema check of the interface, and two items of a list of type map with the same key, with the
// message of Kubernetes and the field of the interface.
func TestAdaptChecksFormatsAndListMaps(t *testing.T) {
	result, err := Generate([]Input{{Name: "widget.yaml", Data: formatsCRD}}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	starter := result.Extensions[0].StarterProfile
	for _, c := range []struct{ fields, want string }{
		{"start: '2026-01-01T10:00:00Z'", ""},
		{"ports: [{port: 80}, {port: 443}]", ""},
		{"start: tomorrow", `at '/interface/start': 'tomorrow' is not valid date-time: the Kubernetes API server would reject it`},
		{"ports: [{port: 80, name: a}, {port: 80, name: b}]", `interface.ports[1]: Duplicate value: {"port":80}`},
	} {
		profile := strings.Replace(starter, "      type: v1\n", "      type: v1\n      "+c.fields+"\n", 1)
		_, err := Adapt(profile, result.Files, AdaptOptions{})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.fields, err, c.want)
		}
	}
}

// TestFormatSamples checks that every format that Kubernetes checks has a sample value that
// Kubernetes accepts. The format registry has no list method, so the test reads its unexported
// list.
func TestFormatSamples(t *testing.T) {
	data := reflect.ValueOf(strfmt.Default).Elem().FieldByName("data")
	if !data.IsValid() || data.Len() == 0 {
		t.Fatal("cannot read the formats of strfmt.Default")
	}
	for i := range data.Len() {
		name := data.Index(i).FieldByName("OrigName").String()
		value, ok := formatSamples[strings.ReplaceAll(name, "-", "")]
		if !ok || !strfmt.Default.Validates(name, value) {
			t.Errorf("format %s: sample %q", name, value)
		}
	}
	for name, value := range formatSamples {
		if strfmt.Default.ContainsName(name) && !strfmt.Default.Validates(name, value) {
			t.Errorf("format %s: Kubernetes rejects %q", name, value)
		}
	}
}

// TestEveryProblemInOneRun checks that one Adapt reports the problems of every Condition, and a
// wrong format together with the other schema problems of a Condition.
func TestEveryProblemInOneRun(t *testing.T) {
	result, err := Generate([]Input{{Name: "widget.yaml", Data: formatsCRD}}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	starter := result.Extensions[0].StarterProfile
	condition := starter[strings.Index(starter, "  - name: "):]
	second := strings.Replace(strings.Replace(condition, "name: widget", "name: other", 1), "      type: v1\n", "      type: v1\n      ports: [{port: 80}, {port: 80}]\n", 1)
	first := strings.Replace(starter, "      type: v1\n", "      type: v1\n      start: tomorrow\n      bogus: 1\n", 1)
	_, err = Adapt(first+second, result.Files, AdaptOptions{})
	for _, want := range []string{
		"condition widget: interface does not match the schema",
		"'tomorrow' is not valid date-time",
		"additional properties 'bogus' not allowed",
		"condition other: the Kubernetes API server would reject the Widget resource: interface.ports[1]: Duplicate value",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

// TestFormatInAnyOf checks a format inside anyOf, which the slim build does not check on the
// resource: in both builds the schema check of the interface rejects a value that matches no
// format, with the field of the interface, and there is no note about it.
func TestFormatInAnyOf(t *testing.T) {
	crd := strings.Replace(formatsCRD, "start: {type: string, format: date-time}", "start: {type: string, anyOf: [{format: ipv4}, {format: ipv6}]}", 1)
	result, err := Generate([]Input{{Name: "widget.yaml", Data: crd}}, GenerateOptions{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ start, want string }{
		{"192.0.2.1", ""},
		{"example", "at '/interface/start': 'example' is not valid ipv4: the Kubernetes API server would reject it"},
	} {
		profile := strings.Replace(result.Extensions[0].StarterProfile, "      type: v1\n", "      type: v1\n      start: "+c.start+"\n", 1)
		adapted, err := Adapt(profile, result.Files, AdaptOptions{})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("start %s: got %v, want %q", c.start, err, c.want)
		}
		if err == nil && strings.Contains(strings.Join(adapted.Notes, "\n"), "format") {
			t.Errorf("start %s: notes %q", c.start, adapted.Notes)
		}
	}
}
