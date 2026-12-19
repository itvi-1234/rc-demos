package generate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
	sigsyaml "sigs.k8s.io/yaml"
)

const testPrefix = "https://platform.example.com/extensions"

// moduleRoot is the extension-generator folder, seen from this package.
const moduleRoot = "../.."

// generateCase runs the generator on one case of outputCases, as extension-generator does.
func generateCase(t *testing.T, name string) Result {
	t.Helper()
	for _, c := range outputCases {
		if c.name == name {
			return generateOnce(t, c)
		}
	}
	t.Fatalf("no case %s", name)
	return Result{}
}

func generateOnce(t *testing.T, c outputCase) Result {
	t.Helper()
	result, err := Generate(readInputs(t, c.inputs...), Options{IDPrefix: testPrefix, Version: c.version, Renames: c.renames})
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	return result
}

func readInputs(t *testing.T, names ...string) []Input {
	t.Helper()
	var inputs []Input
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(moduleRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, Input{Name: name, Data: data})
	}
	return inputs
}

func TestRejectedInputs(t *testing.T) {
	cases := map[string]string{
		"legacy-cluster-xrd.yaml":        "scope LegacyCluster",
		"crossplane-v1-xrd.yaml":         "only apiextensions.crossplane.io/v2 XRDs are supported",
		"promise-without-api.yaml":       "Promise operators-only has no spec.api",
		"unknown-kind.yaml":              "apps/v1 Deployment is not supported",
		"spec-type-field.yaml":           "spec has a field named type, but interface.type holds the API version in a Condition; give the field another name in the Condition with --rename type=<new name>, such as --rename type=networkType",
		"ref-in-schema.yaml":             "spec.size: the schema has $ref (line 24), but Kubernetes does not allow $ref in the schema of a CustomResourceDefinition",
		"crd-without-scope.yaml":         "CustomResourceDefinition widgets.scope.example.com: spec.scope is missing; set it to Namespaced or Cluster",
		"schema-kubernetes-rejects.yaml": "Crossplane XRD gadgets.cel.example.com: Kubernetes rejects the schema: spec.validation.openAPIV3Schema.properties[spec].x-kubernetes-validations[0].rule: Invalid value: {\"Rule\":\"self.nope \\u003e 1\",\"Message\":\"\",\"MessageExpression\":\"\",\"Reason\":null,\"FieldPath\":\"\",\"OptionalOldSelf\":null}: compilation failed: ERROR: <input>:1:5: undefined field 'nope'",
		"no-served-version.yaml":         "has no served version",
		"bad-group.yaml":                 `spec.group "../../escaped" is not a DNS subdomain`,
		"quoted-served.yaml":             `served must be true or false, not "true"`,
		"version-without-schema.yaml":    "there is no schema.openAPIV3Schema",
		"promise-without-scope.yaml":     "spec.api has no spec.scope; set it to Namespaced or Cluster",
		"required-yaml11-word.yaml":      "required lists true (line 22), which is not text",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Generate(readInputs(t, "testdata/errors/"+name), Options{IDPrefix: testPrefix, Version: "0.1.0"})
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got error %v, want one with %q", err, want)
			}
		})
	}
}

func TestOptions(t *testing.T) {
	redis := "../kratix/manifests/promises/redis.yaml"
	xrd := "../crossplane/manifests/platform/xrd-redis-cache.yaml"
	network := "testdata/inputs/spec-type-xrd.yaml"
	nested := "testdata/inputs/nested-xrd.yaml"
	renameOptions := func(renames ...Rename) Options {
		return Options{IDPrefix: testPrefix, Version: "0.1.0", Renames: renames}
	}
	errorCases := []struct {
		name    string
		inputs  []string
		options Options
		want    string
	}{
		{"no prefix", []string{redis}, Options{}, "--id-prefix is required"},
		{"http prefix", []string{redis}, Options{IDPrefix: "http://example.com/x"}, "must be an https URL"},
		{"prefix with query", []string{redis}, Options{IDPrefix: "https://example.com/x?a=b"}, "must be an https URL"},
		{"bad version", []string{redis}, Options{IDPrefix: testPrefix, Version: "v1"}, "not a semantic version"},
		{"xrd without version", []string{xrd}, Options{IDPrefix: testPrefix}, "has no version for the extension; set --version"},
		{"kind with two inputs", []string{redis, xrd}, Options{IDPrefix: testPrefix, Version: "0.1.0", Kind: "acme.cache"}, "--kind needs exactly one"},
		{"same input twice", []string{redis, redis}, Options{IDPrefix: testPrefix}, "both make"},
		{"crd without version", []string{"testdata/inputs/plain-crd.yaml"}, Options{IDPrefix: testPrefix}, "Kubernetes CustomResourceDefinition databases.data.example.com has no version for the extension; set --version"},
		{"rename to type", []string{network}, renameOptions(Rename{"cidr", "type"}), "--rename cidr=type: the new name cannot be type"},
		{"rename to a bad name", []string{network}, renameOptions(Rename{"type", "network.type"}), "--rename type=network.type: the new name must start with a letter"},
		{"rename to an existing field", []string{network}, renameOptions(Rename{"type", "cidr"}), "--rename type=cidr: spec already has a field named cidr"},
		{"rename to its own name", []string{network}, renameOptions(Rename{"type", "type"}), "the new name cannot be type"},
		{"rename twice", []string{network}, renameOptions(Rename{"type", "a"}, Rename{"type", "b"}), "--rename type=b: field type is renamed twice"},
		{"two fields get one name", []string{network}, renameOptions(Rename{"type", "a"}, Rename{"cidr", "a"}), "--rename cidr=a: two fields get the name a"},
		{"rename a field that is not there", []string{network}, renameOptions(Rename{"type", "networkType"}, Rename{"size", "bigness"}), "--rename size=bigness: no input has a field size directly under spec"},
		{"rename only on spec", []string{nested}, renameOptions(Rename{"protocol", "proto"}), "--rename protocol=proto: no input has a field protocol directly under spec"},
	}
	for _, c := range errorCases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Generate(readInputs(t, c.inputs...), c.options)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got error %v, want one with %q", err, c.want)
			}
		})
	}

	t.Run("kind override and prefix slash", func(t *testing.T) {
		result, err := Generate(readInputs(t, xrd), Options{IDPrefix: testPrefix + "/", Version: "0.3.0", Kind: "acme.cache"})
		if err != nil {
			t.Fatal(err)
		}
		extension := result.Extensions[0]
		if extension.Kind != "acme.cache" {
			t.Errorf("kind %s, want acme.cache", extension.Kind)
		}
		wantID := testPrefix + "/crossplane.demoteam.io/rediscache/0.3.0/runtimeconditions.extension.yaml"
		if extension.ID != wantID || extension.Path != "crossplane.demoteam.io/rediscache/0.3.0/runtimeconditions.extension.yaml" {
			t.Errorf("id %s path %s", extension.ID, extension.Path)
		}
		if !strings.Contains(string(extension.Data), "targetKind: acme.cache") {
			t.Error("the kind override is not used in targetKind")
		}
	})

	t.Run("parse rename", func(t *testing.T) {
		if rename, err := ParseRename("type=networkType"); err != nil || rename != (Rename{"type", "networkType"}) {
			t.Errorf("got %v, %v", rename, err)
		}
		for _, value := range []string{"type", "=x", "type="} {
			if _, err := ParseRename(value); err == nil || !strings.Contains(err.Error(), "must be <field>=<new name>") {
				t.Errorf("%q: got error %v", value, err)
			}
		}
	})

	t.Run("rename", func(t *testing.T) {
		result, err := Generate(readInputs(t, network), renameOptions(Rename{"type", "networkType"}))
		if err != nil {
			t.Fatal(err)
		}
		adapter := string(result.Extensions[0].Adapter)
		if !strings.Contains(adapter, "renames:\n  - interfaceField: networkType\n    specField: type\n") {
			t.Errorf("adapter.yaml does not record the rename:\n%s", adapter)
		}
		data := string(result.Extensions[0].Data)
		for _, want := range []string{"required: [type, networkType]", "field: interface.networkType", "In the Network resource, this field is spec.type.", "Write the field spec.type as interface.networkType"} {
			if !strings.Contains(data, want) {
				t.Errorf("extension has no %q", want)
			}
		}
		// A rename that does not apply to an input is left out of its adapter.yaml.
		result, err = Generate(readInputs(t, network, redis), renameOptions(Rename{"type", "networkType"}))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(result.Extensions[1].Adapter), "renames") {
			t.Errorf("redis adapter.yaml has renames:\n%s", result.Extensions[1].Adapter)
		}
	})

	// v1 calls the field networkType and v2 calls it type, so the rename applies only to v2.
	t.Run("rename in one version", func(t *testing.T) {
		result, err := Generate(readInputs(t, "testdata/inputs/renamed-field-crd.yaml"), renameOptions(Rename{"type", "networkType"}, Rename{"cidr", "range"}))
		if err != nil {
			t.Fatal(err)
		}
		adapter := string(result.Extensions[0].Adapter)
		want := "renames:\n  - interfaceField: networkType\n    specField: type\n    versions: [v2]\n  - interfaceField: range\n    specField: cidr\n    versions: [v1, v2]\n"
		if !strings.Contains(adapter, want) {
			t.Errorf("adapter.yaml:\n%s\nwant:\n%s", adapter, want)
		}
		data := string(result.Extensions[0].Data)
		for _, want := range []string{
			"- For v2, write the field spec.type as interface.networkType, because interface.type holds the API version.",
			"- Write the field spec.cidr as interface.range.\n",
		} {
			if !strings.Contains(data, want) {
				t.Errorf("extension has no %q:\n%s", want, data)
			}
		}
	})

	t.Run("version flag wins over the Promise label", func(t *testing.T) {
		result, err := Generate(readInputs(t, redis), Options{IDPrefix: testPrefix, Version: "0.9.0"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(result.Extensions[0].Data), "\n  version: 0.9.0\n") {
			t.Error("version 0.9.0 not used")
		}
	})
}

// TestAdapterScope checks the scope in adapter.yaml: a Crossplane v2 XRD without spec.scope is Namespaced.
// TestStarterType checks which interface type a new Condition starts with: the storage version
// (referenceable in an XRD), else the newest served version that is not deprecated, else the
// first.
func TestStarterType(t *testing.T) {
	version := func(name, extra string) string {
		return "    - name: " + name + "\n      served: true\n" + extra + "      schema: {openAPIV3Schema: {type: object}}\n"
	}
	crd := "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: things.example.com}\n" +
		"spec:\n  group: example.com\n  names: {kind: Thing, plural: things}\n  scope: Namespaced\n  versions:\n"
	xrd := "apiVersion: apiextensions.crossplane.io/v2\nkind: CompositeResourceDefinition\nmetadata: {name: things.example.com}\n" +
		"spec:\n  group: example.com\n  names: {kind: Thing, plural: things}\n  versions:\n"
	for _, c := range []struct{ name, input, want string }{
		{"storage version", crd + version("v1alpha1", "      deprecated: true\n") + version("v1beta1", "      storage: true\n") + version("v1", ""), "v1beta1"},
		{"referenceable version", xrd + version("v1alpha1", "      referenceable: true\n") + version("v1beta1", "      referenceable: false\n"), "v1alpha1"},
		{"storage is ignored in an XRD", xrd + version("v1", "      storage: true\n") + version("v2", ""), "v2"},
		{"newest not deprecated", crd + version("v1alpha1", "") + version("v2beta1", "      deprecated: true\n") + version("v1beta2", "") + version("v1beta1", ""), "v1beta2"},
		{"all deprecated", crd + version("v1beta1", "      deprecated: true\n") + version("v1", "      deprecated: true\n"), "v1beta1"},
	} {
		result, err := Generate([]Input{{Name: "input.yaml", Data: []byte(c.input)}}, Options{IDPrefix: testPrefix, Version: "0.1.0"})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := result.Extensions[0].StarterType; got != c.want {
			t.Errorf("%s: starter type %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAdapterScope(t *testing.T) {
	xrd := `apiVersion: apiextensions.crossplane.io/v2
kind: CompositeResourceDefinition
metadata: {name: things.example.com}
spec:
  group: example.com
  names: {kind: Thing, plural: things}
  versions:
    - name: v1
      served: true
      schema: {openAPIV3Schema: {type: object}}
`
	for _, c := range []struct{ scope, want, wantError string }{
		{"", "Namespaced", ""},
		{"  scope: Namespaced\n", "Namespaced", ""},
		{"  scope: Cluster\n", "Cluster", ""},
		{"  scope: Global\n", "", `spec.scope "Global" must be Namespaced or Cluster`},
	} {
		result, err := Generate([]Input{{Name: "xrd.yaml", Data: []byte(xrd + c.scope)}}, Options{IDPrefix: testPrefix, Version: "0.1.0"})
		if c.wantError != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantError) {
				t.Errorf("scope %q: got error %v, want %q", c.scope, err, c.wantError)
			}
			continue
		}
		if err != nil {
			t.Errorf("scope %q: %v", c.scope, err)
			continue
		}
		if !strings.Contains(string(result.Extensions[0].Adapter), "  scope: "+c.want+"\n") {
			t.Errorf("scope %q: adapter.yaml has no scope %s:\n%s", c.scope, c.want, result.Extensions[0].Adapter)
		}
	}
}

// conditionSchema returns the compiled schema that a generated extension declares for one interface type.
func conditionSchema(t *testing.T, extension Extension, interfaceType string) *jsonschema.Schema {
	t.Helper()
	var document struct {
		Spec struct {
			Schemas []struct {
				AppliesToInterfaceType string `yaml:"appliesToInterfaceType"`
				Schema                 any    `yaml:"schema"`
			} `yaml:"schemas"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(extension.Data, &document); err != nil {
		t.Fatal(err)
	}
	for _, item := range document.Spec.Schemas {
		if item.AppliesToInterfaceType == interfaceType {
			compiler := jsonschema.NewCompiler()
			if err := compiler.AddResource("urn:test", jsonValue(t, item.Schema)); err != nil {
				t.Fatal(err)
			}
			compiled, err := compiler.Compile("urn:test")
			if err != nil {
				t.Fatal(err)
			}
			return compiled
		}
	}
	t.Fatalf("no schema for interface type %s", interfaceType)
	return nil
}

func jsonValue(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestSchemaBehaviour(t *testing.T) {
	type check struct {
		condition string
		valid     bool
	}
	cases := []struct {
		name, interfaceType, kind string
		checks                    []check
	}{
		{"postgresql-promise", "v1alpha1", "marketplace.example.com.postgresql", []check{
			{`{type: v1alpha1}`, true},
			{`{type: v1alpha1, backupEnabled: true, dbName: orders, env: prod, namespace: data, teamId: payments}`, true},
			{`{type: v1alpha1, env: staging}`, false},
			{`{type: v1alpha1, backupEnabled: "yes"}`, false},
			{`{type: v1alpha1, replicas: 2}`, false},
			{`{type: v1beta1}`, false},
		}},
		{"crossplane-application-release", "v1alpha1", "crossplane.demoteam.io.applicationrelease", []check{
			{`{type: v1alpha1, image: app:1, profileRef: {name: p}, catalog: {configMapRef: {name: c, namespace: n}}}`, true},
			{`{type: v1alpha1, profileRef: {name: p}, catalog: {configMapRef: {name: c, namespace: n}}}`, false},
			{`{type: v1alpha1, image: app:1, port: 70000, profileRef: {name: p}, catalog: {configMapRef: {name: c, namespace: n}}}`, false},
			{`{type: v1alpha1, image: app:1, profileRef: {name: p}, catalog: {configMapRef: {name: c}}}`, false},
			{`{type: v1alpha1, image: app:1, imagePullPolicy: Sometimes, profileRef: {name: p}, catalog: {configMapRef: {name: c, namespace: n}}}`, false},
		}},
		{"nested-xrd", "v1alpha1", "apps.example.com.webservice", []check{
			{`{type: v1alpha1, image: web, ports: [{name: http, port: 80, protocol: TCP}], hosts: [a.example.com], labels: {team: web}, resources: {limits: {cpu: 500m}}}`, true},
			{`{type: v1alpha1, image: web, ports: []}`, false},
			{`{type: v1alpha1, image: web, ports: [{name: http}]}`, false},
			{`{type: v1alpha1, image: web, ports: [{name: http, port: 80}], hosts: [a, a]}`, false},
			{`{type: v1alpha1, image: web, ports: [{name: http, port: 80}], labels: {team: 3}}`, false},
			{`{type: v1alpha1, image: web, ports: [{name: http, port: 80}], resources: {limits: {}}}`, false},
		}},
		{"kubernetes-rules-xrd", "v1beta1", "messaging.example.com.queue", []check{
			{`{type: v1beta1, maxSurge: 3, settings: {any: thing}, extra: [1, 2], deadLetterQueue: null, mode: fifo, minReplicas: 1, maxReplicas: 10}`, true},
			// Kubernetes rejects null for a field with an enum, even when the field is nullable.
			{`{type: v1beta1, mode: null}`, false},
			{`{type: v1beta1, maxSurge: "25%"}`, true},
			{`{type: v1beta1, maxSurge: true}`, false},
			{`{type: v1beta1, maxSurge: "25"}`, false},
			{`{type: v1beta1, mode: lifo}`, false},
			{`{type: v1beta1, minReplicas: 0}`, false},
			{`{type: v1beta1, maxReplicas: 11}`, false},
			{`{type: v1beta1, consumerTemplate: {apiVersion: v1, kind: ConfigMap, metadata: {name: x}, data: {a: b}}}`, true},
			{`{type: v1beta1, consumerTemplate: {kind: ConfigMap}}`, false},
		}},
		{"edge-cases-xrd", "v1", "batch.example.com.job", []check{
			// size is required in the XRD, but its default lets a Condition leave it out.
			{`{type: v1, image: report}`, true},
			{`{type: v1}`, false},
			{`{type: v1, image: report, size: huge}`, false},
			{`{type: v1, image: report, app.kubernetes.io/tier: web, logging: "on", note: null}`, true},
			{`{type: v1, image: report, app.kubernetes.io/tier: db}`, false},
			{`{type: v1, image: report, logging: true}`, false},
			// backupRegion takes maxLength from the merge key.
			{`{type: v1, image: report, backupRegion: a-very-long-region}`, false},
			{`{type: v1, image: report, template: {apiVersion: v1, kind: ConfigMap, metadata: {name: x}, data: {a: b}}}`, true},
			{`{type: v1, image: report, template: {apiVersion: v1, data: {a: b}}}`, false},
			{`{type: v1, image: report, template: {apiVersion: v1, kind: ConfigMap, spec: {}}}`, false},
		}},
		{"edge-cases-xrd", "v1beta1", "batch.example.com.job", []check{
			{`{type: v1beta1, image: report, region: eu-west-1}`, true},
			{`{type: v1beta1, region: eu-west-1}`, false},
		}},
		// Each check gives the answer that the Kubernetes API server gives for the same value.
		{"yaml11-xrd", "v1alpha1", "yaml11.example.org.switch", []check{
			{`{type: v1alpha1, quotedAnswer: "yes", "true": 3, size: 16, ratio: 2.5, level: 16, kubernetesVersion: "1.31", mode: fifo, note: null}`, true},
			{`{type: v1alpha1, answer: "yes"}`, false},
			{`{type: v1alpha1, answer: true}`, false},
			{`{type: v1alpha1, y: 3}`, false},
			{`{type: v1alpha1, size: 9}`, false},
			{`{type: v1alpha1, size: 1001}`, false},
			{`{type: v1alpha1, ratio: 0.3}`, false},
			{`{type: v1alpha1, level: 10}`, false},
			{`{type: v1alpha1, kubernetesVersion: "1.30"}`, false},
			{`{type: v1alpha1, mode: null}`, false},
			{`{type: v1alpha1, modeWithNull: null}`, false},
		}},
		{"plain-crd", "v1", "data.example.com.database", []check{
			{`{type: v1, engine: postgres, storageGB: 20, replicas: 3}`, true},
			{`{type: v1, engine: oracle}`, false},
			{`{type: v1, storageGB: 20}`, false},
			{`{type: v1, engine: mysql, replicas: 6}`, false},
		}},
		{"spec-type-xrd", "v1", "net.example.com.network", []check{
			{`{type: v1, networkType: private, cidr: 10.0.0.0/8}`, true},
			{`{type: v1, cidr: 10.0.0.0/8}`, false},
			{`{type: v1, networkType: hidden}`, false},
			// The name under spec is not a field of the Condition.
			{`{type: v1, networkType: public, type2: x}`, false},
		}},
		{"free-form-promise", "v1", "labs.example.com.sandbox", []check{
			{`{type: v1, anything: 1, nested: {more: true}}`, true},
			{`{type: v2}`, false},
		}},
	}
	for _, c := range cases {
		t.Run(c.name+"/"+c.interfaceType, func(t *testing.T) {
			compiled := conditionSchema(t, generateCase(t, c.name).Extensions[0], c.interfaceType)
			for _, check := range c.checks {
				var iface any
				if err := yaml.Unmarshal([]byte(check.condition), &iface); err != nil {
					t.Fatal(err)
				}
				condition := map[string]any{"name": "x", "kind": c.kind, "interface": iface}
				err := compiled.Validate(jsonValue(t, condition))
				if (err == nil) != check.valid {
					t.Errorf("interface %s: valid=%v, error: %v", check.condition, check.valid, err)
				}
			}
		})
	}
}

// TestDescriptions checks what the extensions repository asks of every extension: each interface
// field, and each property in a schema, has a description of at least 5 characters.
func TestDescriptions(t *testing.T) {
	var walk func(t *testing.T, value any, path string)
	walk = func(t *testing.T, value any, path string) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				if key == "properties" {
					if properties, ok := child.(map[string]any); ok {
						for name, property := range properties {
							description, _ := property.(map[string]any)["description"].(string)
							if len(strings.TrimSpace(description)) < 5 {
								t.Errorf("%s/properties/%s has no description", path, name)
							}
						}
					}
				}
				walk(t, child, path+"/"+key)
			}
		case []any:
			for i, child := range typed {
				walk(t, child, fmt.Sprintf("%s/%d", path, i))
			}
		}
	}
	for _, c := range outputCases {
		for _, extension := range generateOnce(t, c).Extensions {
			var document map[string]any
			if err := yaml.Unmarshal(extension.Data, &document); err != nil {
				t.Fatal(err)
			}
			spec := document["spec"].(map[string]any)
			for _, group := range []string{"kinds", "interfaceTypes", "interfaceFields"} {
				items, _ := spec[group].([]any)
				for _, item := range items {
					if description, _ := item.(map[string]any)["description"].(string); len(description) < 5 {
						t.Errorf("%s: %s entry without description: %v", extension.Path, group, item)
					}
				}
			}
			walk(t, spec["schemas"], extension.Path+":/spec/schemas")
		}
	}
}

// TestSemanticSchema validates every generated extension against the extension semantic schema of
// the extensions repository. Set RC_EXTENSIONS_DIR to a checkout of that repository to run it.
func TestSemanticSchema(t *testing.T) {
	root := os.Getenv("RC_EXTENSIONS_DIR")
	if root == "" {
		t.Skip("set RC_EXTENSIONS_DIR to a checkout of the extensions repository to run this test")
	}
	if !filepath.IsAbs(root) {
		// go test runs in the package folder, so read a relative path from the extension-generator folder.
		root = filepath.Join(moduleRoot, root)
	}
	data, err := os.ReadFile(filepath.Join(root, "tooling/extension-bindings/model/runtimeconditions.extension-semantic.schema.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var semantic any
	if err := yaml.Unmarshal(data, &semantic); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("urn:semantic", jsonValue(t, semantic)); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile("urn:semantic")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, c := range outputCases {
		for _, extension := range generateOnce(t, c).Extensions {
			var document any
			if err := yaml.Unmarshal(extension.Data, &document); err != nil {
				t.Fatal(err)
			}
			if err := compiled.Validate(jsonValue(t, document)); err != nil {
				t.Errorf("%s: %v", extension.Path, err)
			}
			count++
		}
	}
	t.Logf("%d extensions match the semantic schema", count)
}

func TestFieldValuesFollowEnums(t *testing.T) {
	for name, want := range map[string][]string{
		"nested-xrd": {"interface.ports[].protocol", "interface.resources.limits.tier"},
		// interface.app.kubernetes.io/tier would be read as a path, so it gets no entry.
		"edge-cases-xrd": {"interface.size", "interface.logging", "interface.size", "interface.logging"},
	} {
		if got := fieldValuePaths(t, generateCase(t, name)); !slices.Equal(got, want) {
			t.Errorf("%s: fieldValues fields %v, want %v", name, got, want)
		}
	}
}

// TestYAML11Words checks that strings such as on and no are quoted, so that YAML 1.1 readers
// do not take them for booleans.
func TestYAML11Words(t *testing.T) {
	data := string(generateCase(t, "edge-cases-xrd").Extensions[0].Data)
	for _, want := range []string{`values: ["on", "off"]`, `enum: ["on", "off"]`} {
		if !strings.Contains(data, want) {
			t.Errorf("output has no %s", want)
		}
	}
}

// TestReadAsKubernetes checks that the generator reads unquoted YAML 1.1 values as Kubernetes
// does, and that it writes numbers and defaults as Kubernetes stores them.
func TestReadAsKubernetes(t *testing.T) {
	result := generateCase(t, "yaml11-xrd")
	data := string(result.Extensions[0].Data)
	for _, want := range []string{
		"enum: [true, false]",
		`"true":` + "\n                type: integer",
		"minimum: 10\n",
		"maximum: 1000\n",
		"multipleOf: 0.5\n",
		"enum: [16, 32]",
		`enum: [1.3, "1.31"]`,
		"Whether to wait for the job. If left out, the platform uses true.",
		"or off. If left out, the platform uses true.",
		"Size in GiB. If left out, the platform uses 16.",
		"If left out, the platform uses 1000.",
		"If left out, the platform uses 2024-01-02.",
		"enum: [fifo, standard]\n",
		`type: [string, "null"]`,
	} {
		if !strings.Contains(data, want) {
			t.Errorf("output has no %q", want)
		}
	}
	// A list item or a map value cannot be left out on its own.
	if strings.Contains(data, "uses fast") || strings.Contains(data, "uses none") {
		t.Error("a list item or map value got a sentence about its default")
	}
	if strings.Contains(data, "null]") {
		t.Error("an enum still lists null")
	}
	warnings := strings.Join(result.Warnings, "\n")
	for _, want := range []string{
		"line 32: Kubernetes reads the key y as true",
		"spec.answer: enum value true (line 26) is not of type string",
		"spec.kubernetesVersion: enum value 1.3 (line 63) is not of type string",
		"spec.mode: nullable is not used",
		"spec.modeWithNull: null in enum is left out",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("no warning with %q in:\n%s", want, warnings)
		}
	}

	// Kubernetes keeps an unquoted date as text. The output quotes it, so that YAML 1.1 readers
	// do not take it for a date.
	if schema := string(result.Extensions[0].Schema); !strings.Contains(schema, `default: "2024-01-02"`+"\n") {
		t.Errorf("kubernetes-schema.yaml has no quoted date default:\n%s", schema)
	}
	// A date can be a key too, and it stays the same text.
	dateKey := strings.Replace(string(readInputs(t, "testdata/inputs/yaml11-xrd.yaml")[0].Data), "                y:\n", "                2024-01-02: {type: string}\n                y:\n", 1)
	if dated, err := Generate([]Input{{Name: "date-key.yaml", Data: []byte(dateKey)}}, Options{IDPrefix: testPrefix, Version: "0.1.0"}); err != nil {
		t.Errorf("a date key: %v", err)
	} else {
		if warnings := strings.Join(dated.Warnings, "\n"); len(dated.Warnings) != len(result.Warnings) || strings.Contains(warnings, "2024-01-02") {
			t.Errorf("a date key changes the warnings:\n%s", warnings)
		}
		extension := dated.Extensions[0]
		if !strings.Contains(string(extension.Data), "  - name: \"2024-01-02\"\n") || !strings.Contains(string(extension.Schema), "\"2024-01-02\":\n") {
			t.Errorf("the date key is not the quoted text 2024-01-02:\n%s\n%s", extension.Data, extension.Schema)
		}
		var got struct {
			Versions []servedVersion `json:"versions"`
		}
		if err := sigsyaml.Unmarshal(extension.Schema, &got); err != nil {
			t.Fatal(err)
		}
		if want := servedSchemas(t, []byte(dateKey))["yaml11.example.org/switch"]; !reflect.DeepEqual(got.Versions, want) {
			t.Errorf("kubernetes-schema.yaml with a date key:\n%s\nwant:\n%s", jsonText(t, got.Versions), jsonText(t, want))
		}
	}

	twice := strings.Replace(string(readInputs(t, "testdata/inputs/yaml11-xrd.yaml")[0].Data), "                y:\n", "                \"true\": {type: string}\n                y:\n", 1)
	if _, err := Generate([]Input{{Name: "twice.yaml", Data: []byte(twice)}}, Options{IDPrefix: testPrefix, Version: "0.1.0"}); err == nil || !strings.Contains(err.Error(), "the key true is in the mapping twice") {
		t.Errorf("got error %v, want one about the key true", err)
	}
}

func fieldValuePaths(t *testing.T, result Result) []string {
	t.Helper()
	var document struct {
		Spec struct {
			FieldValues []struct {
				Field  string   `yaml:"field"`
				Values []string `yaml:"values"`
			} `yaml:"fieldValues"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(result.Extensions[0].Data, &document); err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, item := range document.Spec.FieldValues {
		fields = append(fields, item.Field)
	}
	return fields
}

// TestOldSelfWarnings checks what the warning says about a rule with oldSelf: extension-adapter
// skips it, unless optionalOldSelf is true, because then Kubernetes checks it on create too.
func TestOldSelfWarnings(t *testing.T) {
	crd := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: dials.test.example.com
spec:
  group: test.example.com
  scope: Namespaced
  names: {kind: Dial, plural: dials, singular: dial, listKind: DialList}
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
                level:
                  type: integer
                  x-kubernetes-validations:
                    - rule: "oldSelf.hasValue() ? self >= oldSelf.value() : self < 10"
                      optionalOldSelf: true
                zone:
                  type: string
                  x-kubernetes-validations:
                    - rule: self == oldSelf
`
	result, err := Generate([]Input{{Name: "dial.yaml", Data: []byte(crd)}}, Options{IDPrefix: testPrefix, Version: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(result.Warnings, "\n")
	for _, want := range []string{
		"spec.level: x-kubernetes-validations rule \"oldSelf.hasValue() ? self >= oldSelf.value() : self < 10\" cannot be checked by JSON Schema, so rc does not check it; the description says it. It uses oldSelf with optionalOldSelf: true, so Kubernetes also checks it when the resource is created, and extension-adapter checks it",
		"spec.zone: x-kubernetes-validations rule \"self == oldSelf\" cannot be checked by JSON Schema, so rc does not check it; the description says it. It uses oldSelf, so Kubernetes checks it only when the resource changes, and extension-adapter does not check it",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("no warning with %q in:\n%s", want, warnings)
		}
	}
}
