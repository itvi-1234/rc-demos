package adapt

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
	kubeyaml "k8s.io/apimachinery/pkg/util/yaml"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
)

const (
	moduleRoot = "../.."
	testPrefix = "https://platform.example.com/extensions"
)

// catalogRuns are the extension-generator runs that make the test catalog. Inputs are relative to
// moduleRoot.
var catalogRuns = []struct {
	inputs  []string
	version string
	renames []generate.Rename
}{
	{[]string{
		"../kratix/manifests/promises/redis.yaml",
		"../kratix/manifests/promises/application-release.yaml",
		"testdata/inputs/postgresql-promise.yaml",
		"testdata/inputs/free-form-promise.yaml",
	}, "", nil},
	{[]string{
		"../crossplane/manifests/platform/xrd-redis-cache.yaml",
		"../crossplane/manifests/platform/xrd-application-release.yaml",
		"testdata/inputs/edge-cases-xrd.yaml",
	}, "0.1.0", nil},
	{[]string{"testdata/inputs/kubernetes-rules-xrd.yaml"}, "1.2.3", nil},
	{[]string{"testdata/inputs/plain-crd.yaml"}, "0.3.0", nil},
	{[]string{"testdata/inputs/spec-type-xrd.yaml"}, "0.1.0", []generate.Rename{{Field: "type", To: "networkType"}}},
}

// wantResource is a resource that extension-adapter must write, as Kubernetes reads it.
type wantResource struct {
	apiVersion, kind, name string
	condition              string // the Condition, as the annotation names it
	extension              string // the extension, below testPrefix
	optional               bool
	spec                   string // YAML
}

// profileCases are the valid profiles of testdata/profiles that use generated kinds, the Promise
// or XRD that each one asks for, and the resources that extension-adapter writes for them.
var profileCases = []struct {
	name      string
	input     string
	resources []wantResource
}{
	{"kratix-redis", "../kratix/manifests/promises/redis.yaml", []wantResource{{
		"platform.demoteam.io/v1alpha1", "Redis", "kratix-redis-valid-cache", "cache", "platform.demoteam.io/redis/0.1.0", false,
		"{size: small}"}}},
	{"kratix-application-release", "../kratix/manifests/promises/application-release.yaml", []wantResource{{
		"platform.demoteam.io/v1alpha1", "ApplicationRelease", "kratix-application-release-valid-app", "app", "platform.demoteam.io/applicationrelease/0.1.0", false,
		`{image: "ghcr.io/example/request-logger:1.0.0", profile: request-logger}`}}},
	{"crossplane-redis-cache", "../crossplane/manifests/platform/xrd-redis-cache.yaml", []wantResource{{
		"crossplane.demoteam.io/v1alpha1", "RedisCache", "crossplane-redis-cache-valid-cache", "cache", "crossplane.demoteam.io/rediscache/0.1.0", false,
		"{size: medium}"}}},
	{"crossplane-application-release", "../crossplane/manifests/platform/xrd-application-release.yaml", []wantResource{{
		"crossplane.demoteam.io/v1alpha1", "ApplicationRelease", "crossplane-application-release-valid-app", "app", "crossplane.demoteam.io/applicationrelease/0.1.0", false,
		`{image: "ghcr.io/example/request-logger:1.0.0", profileRef: {name: request-logger},
		  catalog: {configMapRef: {name: platform-api-catalog, namespace: platform-demo-system}}}`}}},
	{"postgresql", "testdata/inputs/postgresql-promise.yaml", []wantResource{{
		"marketplace.example.com/v1alpha1", "PostgreSQL", "postgresql-valid-orders-db", "orders-db", "marketplace.example.com/postgresql/1.0.0", false,
		"{env: prod, backupEnabled: true}"}}},
	// size is required in the XRD but has a default, so the Condition leaves it out, and so does
	// the resource. "on" stays text and note stays null.
	{"edge-cases", "testdata/inputs/edge-cases-xrd.yaml", []wantResource{{
		"batch.example.com/v1", "Job", "edge-cases-valid-nightly", "nightly", "batch.example.com/job/0.1.0", false,
		`{image: "report:1", app.kubernetes.io/tier: worker, logging: "on", note: null, backupRegion: eu-west-1,
		  template: {apiVersion: v1, kind: ConfigMap, metadata: {name: report-settings}, data: {format: pdf}}}`}}},
	{"free-form", "testdata/inputs/free-form-promise.yaml", []wantResource{{
		"labs.example.com/v1", "Sandbox", "free-form-valid-lab", "lab", "labs.example.com/sandbox/0.4.0", false,
		"{anything: 1, nested: {more: true}}"}}},
	{"plain-crd", "testdata/inputs/plain-crd.yaml", []wantResource{
		{"data.example.com/v1", "Database", "plain-crd-valid-orders-db", "orders-db", "data.example.com/database/0.3.0", false,
			"{engine: postgres, replicas: 3}"},
		{"data.example.com/v1", "Database", "plain-crd-valid-reports-db", "reports-db", "data.example.com/database/0.3.0", true,
			"{engine: sqlite}"},
	}},
	// interface.networkType is spec.type.
	{"spec-type", "testdata/inputs/spec-type-xrd.yaml", []wantResource{{
		"net.example.com/v1", "Network", "spec-type-valid-edge", "edge", "net.example.com/network/0.1.0", false,
		"{type: public, cidr: 10.0.0.0/16}"}}},
}

// writeCatalog runs the generator as extension-generator does and writes its files to dir.
func writeCatalog(t *testing.T, dir string, inputs []string, version string, renames ...generate.Rename) {
	t.Helper()
	var read []generate.Input
	for _, name := range inputs {
		data, err := os.ReadFile(filepath.Join(moduleRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, generate.Input{Name: name, Data: data})
	}
	result, err := generate.Generate(read, generate.Options{IDPrefix: testPrefix, Version: version, Renames: renames})
	if err != nil {
		t.Fatal(err)
	}
	for _, extension := range result.Extensions {
		for name, data := range extension.Files() {
			target := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	dir := t.TempDir()
	for _, run := range catalogRuns {
		writeCatalog(t, dir, run.inputs, run.version, run.renames...)
	}
	catalog, err := LoadCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func adaptFile(t *testing.T, catalog *Catalog, path string, options Options) Result {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Adapt(filepath.Base(path), data, catalog, options)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// TestOutput checks each resource that extension-adapter writes for the valid profiles, as
// Kubernetes reads the written YAML.
func TestOutput(t *testing.T) {
	catalog := testCatalog(t)
	for _, c := range profileCases {
		t.Run(c.name, func(t *testing.T) {
			result := adaptFile(t, catalog, filepath.Join(moduleRoot, "testdata/profiles", c.name+"-valid.yaml"), Options{})
			if len(result.Skipped) > 0 || len(result.Notes) > 0 {
				t.Errorf("skipped %v, notes %v", result.Skipped, result.Notes)
			}
			profileName := c.name + "-valid"
			if result.Profile != profileName {
				t.Errorf("profile %s, want %s", result.Profile, profileName)
			}
			documents := kubernetesDocuments(t, result.Data)
			if len(documents) != len(c.resources) || len(result.Resources) != len(c.resources) {
				t.Fatalf("%d documents and %d resources, want %d:\n%s", len(documents), len(result.Resources), len(c.resources), result.Data)
			}
			for i, want := range c.resources {
				extension := testPrefix + "/" + want.extension + "/runtimeconditions.extension.yaml"
				// The keys are written out, so that a wrong key in the package constants shows up.
				annotations := map[string]any{
					"runtimeconditions.io/profile":   profileName,
					"runtimeconditions.io/condition": want.condition,
					"runtimeconditions.io/extension": extension,
				}
				if want.optional {
					annotations["runtimeconditions.io/optional"] = "true"
				}
				var spec any
				if err := sigsyaml.Unmarshal([]byte(want.spec), &spec); err != nil {
					t.Fatal(err)
				}
				wantDocument := map[string]any{
					"apiVersion": want.apiVersion,
					"kind":       want.kind,
					// There is no namespace, so that "kubectl apply -n" decides.
					"metadata": map[string]any{"name": want.name, "annotations": annotations},
					"spec":     spec,
				}
				if !reflect.DeepEqual(documents[i], wantDocument) {
					t.Errorf("resource %d:\n%v\nwant:\n%v", i, documents[i], wantDocument)
				}
				written := result.Resources[i]
				if written.Condition != want.condition || written.ConditionName != want.condition || written.APIVersion != want.apiVersion ||
					written.Kind != want.kind || written.Name != want.name || written.Extension != extension || written.Optional != want.optional ||
					written.Namespace != "" {
					t.Errorf("resource %d: %+v", i, written)
				}
			}
		})
	}
}

// kubernetesDocuments reads every document of a YAML stream with the YAML library of Kubernetes,
// so a value that YAML 1.1 reads in another way, such as an unquoted on, shows up.
func kubernetesDocuments(t *testing.T, data []byte) []any {
	t.Helper()
	reader := kubeyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	var documents []any
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return documents
		}
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := sigsyaml.Unmarshal(document, &value); err != nil {
			t.Fatal(err)
		}
		documents = append(documents, value)
	}
}

// TestRoundTrip checks every written resource against the Promise or XRD itself: apiVersion and
// kind name the platform API, and spec is valid for the spec schema of that version.
func TestRoundTrip(t *testing.T) {
	catalog := testCatalog(t)
	for _, c := range profileCases {
		t.Run(c.name, func(t *testing.T) {
			profilePath := filepath.Join(moduleRoot, "testdata/profiles", c.name+"-valid.yaml")
			result := adaptFile(t, catalog, profilePath, Options{Namespace: "demo"})
			data, err := os.ReadFile(filepath.Join(moduleRoot, c.input))
			if err != nil {
				t.Fatal(err)
			}
			specs, err := generate.SpecSchemas(generate.Input{Name: c.input, Data: data})
			if err != nil {
				t.Fatal(err)
			}
			interfaces := profileInterfaces(t, profilePath)
			documents := decodeAll(t, result.Data)
			if len(documents) != len(result.Resources) || len(documents) == 0 {
				t.Fatalf("%d documents for %d resources", len(documents), len(result.Resources))
			}
			for i, document := range documents {
				var api *generate.APISpec
				for j := range specs {
					if document["apiVersion"] == specs[j].Group+"/"+specs[j].Version && document["kind"] == specs[j].Kind {
						api = &specs[j]
					}
				}
				if api == nil {
					t.Fatalf("%v %v is not an API of %s", document["apiVersion"], document["kind"], c.input)
				}
				var schema any
				if err := api.Schema.Decode(&schema); err != nil {
					t.Fatal(err)
				}
				schema.(map[string]any)["$schema"] = "https://json-schema.org/draft/2020-12/schema"
				compiler := jsonschema.NewCompiler()
				if err := compiler.AddResource("urn:spec", mustJSON(t, schema)); err != nil {
					t.Fatal(err)
				}
				compiled, err := compiler.Compile("urn:spec")
				if err != nil {
					t.Fatal(err)
				}
				if err := compiled.Validate(mustJSON(t, document["spec"])); err != nil {
					t.Errorf("spec of %s is not valid for %s %s: %v", result.Resources[i].Name, api.Kind, api.Version, err)
				}
				// spec holds exactly the interface fields other than type, with the names under
				// spec. The schema check above already needs the name under spec.
				iface := interfaces[result.Resources[i].Condition]
				delete(iface, "type")
				for interfaceField, specField := range map[string]string{"networkType": "type"} {
					if value, ok := iface[interfaceField]; ok {
						delete(iface, interfaceField)
						iface[specField] = value
					}
				}
				if !reflect.DeepEqual(document["spec"], iface) {
					t.Errorf("spec %v, want %v", document["spec"], iface)
				}
				metadata := document["metadata"].(map[string]any)
				if metadata["namespace"] != "demo" || !isDNS1123Label(metadata["name"].(string)) {
					t.Errorf("metadata %v", metadata)
				}
			}
		})
	}
}

func profileInterfaces(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var profile struct {
		Conditions []struct {
			Name      string         `yaml:"name"`
			Interface map[string]any `yaml:"interface"`
		} `yaml:"conditions"`
	}
	if err := yaml.Unmarshal(data, &profile); err != nil {
		t.Fatal(err)
	}
	interfaces := map[string]map[string]any{}
	for _, condition := range profile.Conditions {
		interfaces[condition.Name] = condition.Interface
	}
	return interfaces
}

func decodeAll(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var documents []map[string]any
	for {
		var document map[string]any
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return documents
		}
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, document)
	}
}

func mustJSON(t *testing.T, value any) any {
	t.Helper()
	converted, err := jsonValue(value)
	if err != nil {
		t.Fatal(err)
	}
	return converted
}

// profile makes a Profile with the given extensions and conditions, written in YAML.
func profile(name, extensions, conditions string) []byte {
	return []byte("apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata:\n  name: " + name +
		"\nworkload:\n  uri: https://example.com/workloads/demo\nextensions:\n" + extensions + "conditions:\n" + conditions)
}

const (
	queueExtension = "  - " + testPrefix + "/messaging.example.com/queue:1.2.3\n"
	redisExtension = "  - " + testPrefix + "/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml\n"
	redisCondition = "  - name: cache\n    kind: platform.demoteam.io.redis\n    interface:\n      type: v1alpha1\n      size: small\n"
)

func TestErrors(t *testing.T) {
	catalog := testCatalog(t)
	cases := []struct {
		name    string
		profile []byte
		options Options
		want    string
	}{
		{"unknown interface type", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    interface:\n      type: v1beta1\n"),
			Options{}, `condition cache: interface.type "v1beta1" is not a version of Redis (platform.demoteam.io); use v1alpha1`},
		{"missing interface type", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    interface:\n      size: small\n"),
			Options{}, "interface.type is missing; use v1alpha1"},
		{"schema violation", profile("demo", "  - "+testPrefix+"/crossplane.demoteam.io/rediscache:0.1.0\n",
			"  - name: cache\n    kind: crossplane.demoteam.io.rediscache\n    interface:\n      type: v1alpha1\n      size: huge\n"),
			Options{}, "condition cache: interface does not match the schema of kind crossplane.demoteam.io.rediscache, interface type v1alpha1: at '/interface/size': value must be one of 'small', 'medium', 'large'"},
		{"name too long", profile(strings.Repeat("a", 60), redisExtension, redisCondition),
			Options{}, "the resource name " + strings.Repeat("a", 40) + "… has 66 characters, but at most 63 are allowed, because the name is used in label values; use a shorter Profile or Condition name"},
		{"no name left", profile(`"!!"`, redisExtension,
			"  - name: '??'\n    kind: platform.demoteam.io.redis\n    interface: {type: v1alpha1}\n"),
			Options{}, "give no resource name"},
		{"duplicate names", profile("demo", redisExtension, redisCondition+
			"  - name: Cache\n    kind: platform.demoteam.io.redis\n    interface: {type: v1alpha1}\n"),
			Options{}, "conditions cache and Cache both become a resource named demo-cache"},
		{"extension not in catalog", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    extension: "+testPrefix+"/platform.demoteam.io/redis:9.9.9\n    interface: {type: v1alpha1}\n"),
			Options{}, "condition cache: extension " + testPrefix + "/platform.demoteam.io/redis:9.9.9 is not in the catalog"},
		{"extension for another kind", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    extension: "+testPrefix+"/crossplane.demoteam.io/rediscache:0.1.0\n    interface: {type: v1alpha1}\n"),
			Options{}, "is for kind crossplane.demoteam.io.rediscache, not platform.demoteam.io.redis"},
		{"bad namespace", profile("demo", redisExtension, redisCondition),
			Options{Namespace: "Demo_NS"}, `--namespace "Demo_NS" is not a valid namespace name`},
		{"profile lists another version", profile("demo", "  - "+testPrefix+"/platform.demoteam.io/redis:0.2.0\n", redisCondition),
			Options{}, "condition cache: the Profile lists no extension of kind platform.demoteam.io.redis that is in the catalog " + catalog.dir + "; the catalog has " + testPrefix + "/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml"},
		{"profile does not list the extension", profile("demo", "  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n", redisCondition),
			Options{}, "the Profile lists no extension of kind platform.demoteam.io.redis"},
		{"condition names an extension the profile does not list", profile("demo", "  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n",
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    extension: "+testPrefix+"/platform.demoteam.io/redis:0.1.0\n    interface: {type: v1alpha1}\n"),
			Options{}, "condition cache: extension " + testPrefix + "/platform.demoteam.io/redis:0.1.0 is not listed under extensions in the Profile"},
		{"profile name is null", profile("null", redisExtension, redisCondition),
			Options{}, "profile.yaml: metadata.name must be a string, not null"},
		{"condition name is a number", profile("demo", redisExtension,
			"  - name: 42\n    kind: platform.demoteam.io.redis\n    interface: {type: v1alpha1}\n"),
			Options{}, "condition conditions[0]: name must be a string, not 42; put it in quotes to use it as text"},
		{"kind is a list", profile("demo", redisExtension,
			"  - name: cache\n    kind: [platform.demoteam.io.redis]\n    interface: {type: v1alpha1}\n"),
			Options{}, "condition cache: kind must be a string, not a list"},
		{"interface type is a list", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    interface: {type: [v1alpha1]}\n"),
			Options{}, "condition cache: interface.type must be a string, not a list"},
		{"duplicate key", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    interface:\n      type: v1alpha1\n      size: small\n      size: large\n"),
			Options{}, `line 15: mapping key "size" already defined at line 14`},
		{"not a profile", []byte("apiVersion: v1\nkind: ConfigMap\n"),
			Options{}, "expected a RuntimeConditionsProfile"},
		{"profile without name", []byte("apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata: {}\n"),
			Options{}, "the Profile has no metadata.name"},
		{"optional is not a boolean", profile("demo", redisExtension,
			"  - name: cache\n    kind: platform.demoteam.io.redis\n    optional: \"yes\"\n    interface: {type: v1alpha1}\n"),
			Options{}, `condition cache: optional must be true or false, not the text "yes"`},
		// Each of these Conditions passes the JSON Schema of the extension, as rc checks it, but
		// breaks a CEL rule of the XRD or CRD. A Kubernetes API server (v1.35) gave the same
		// messages for the same resources in a server-side dry run.
		{"CEL rule on spec", profile("demo", queueExtension,
			"  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1, minReplicas: 5, maxReplicas: 3}\n"),
			Options{}, `condition queue: the Kubernetes API server would reject the Queue resource: interface: Invalid value: minReplicas must not be more than maxReplicas.`},
		{"CEL rule on a field", profile("demo", queueExtension,
			"  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1, retention: 30m}\n"),
			Options{}, `condition queue: the Kubernetes API server would reject the Queue resource: interface.retention: Invalid value: "30m": failed rule: self.endsWith('h') || self.endsWith('d')`},
		{"CEL rule on the resource name", profile("a-profile-with-a-rather-long-name", queueExtension,
			"  - name: messages\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1}\n"),
			Options{}, `condition messages: the Kubernetes API server would reject the Queue resource: <nil>: Invalid value: failed rule: self.metadata.name.size() <= 40`},
		{"CEL rule of a plain CRD", profile("demo", "  - "+testPrefix+"/data.example.com/database:0.3.0\n",
			"  - name: db\n    kind: data.example.com.database\n    interface: {type: v1, engine: sqlite, replicas: 2}\n"),
			Options{}, `condition db: the Kubernetes API server would reject the Database resource: interface: Invalid value: An sqlite database has only one replica.`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			result, err := Adapt("profile.yaml", c.profile, catalog, c.options)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got error %v, want one with %q", err, c.want)
			}
			if result.Data != nil {
				t.Errorf("an error still returned output")
			}
		})
	}
}

func TestVersionChoice(t *testing.T) {
	dir := t.TempDir()
	redis := []string{"../kratix/manifests/promises/redis.yaml"}
	writeCatalog(t, dir, redis, "0.1.0")
	writeCatalog(t, dir, redis, "0.2.0")
	catalog, err := LoadCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := func(version string) string {
		return testPrefix + "/platform.demoteam.io/redis/" + version + "/runtimeconditions.extension.yaml"
	}
	cases := []struct {
		name, extensions, extension, want string
	}{
		{"profile lists the full id", "  - " + id("0.2.0") + "\n", "", id("0.2.0")},
		{"profile lists the short form", "  - " + testPrefix + "/platform.demoteam.io/redis:0.1.0\n", "", id("0.1.0")},
		{"condition names the extension", "  - " + id("0.1.0") + "\n  - " + id("0.2.0") + "\n", testPrefix + "/platform.demoteam.io/redis:0.2.0", id("0.2.0")},
		{"condition names the full id", "  - " + id("0.1.0") + "\n  - " + id("0.2.0") + "\n", id("0.1.0"), id("0.1.0")},
		{"nothing picks one", "", "", "the Profile lists no extension of kind platform.demoteam.io.redis that is in the catalog " + dir + "; the catalog has " + id("0.1.0") + ", " + id("0.2.0")},
		{"profile lists another version", "  - " + testPrefix + "/platform.demoteam.io/redis:0.3.0\n", "", "the Profile lists no extension of kind platform.demoteam.io.redis"},
		{"profile lists both", "  - " + id("0.1.0") + "\n  - " + id("0.2.0") + "\n", "", "the Profile lists more than one extension of kind platform.demoteam.io.redis: " + id("0.1.0") + ", " + id("0.2.0") + "; list only one of them under extensions in the Profile, or set extension in the Condition"},
		{"condition names a version the profile does not list", "  - " + id("0.2.0") + "\n", id("0.1.0"), "extension " + id("0.1.0") + " is not listed under extensions in the Profile"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			condition := "  - name: cache\n    kind: platform.demoteam.io.redis\n"
			if c.extension != "" {
				condition += "    extension: " + c.extension + "\n"
			}
			condition += "    interface: {type: v1alpha1}\n"
			extensions := c.extensions
			if extensions == "" {
				extensions = "  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n"
			}
			result, err := Adapt("profile.yaml", profile("demo", extensions, condition), catalog, Options{})
			if strings.HasPrefix(c.want, "https://") {
				if err != nil {
					t.Fatal(err)
				}
				if result.Resources[0].Extension != c.want {
					t.Errorf("picked %s, want %s", result.Resources[0].Extension, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got error %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestMixedProfile(t *testing.T) {
	catalog := testCatalog(t)
	data := profile("demo",
		"  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n"+redisExtension,
		"  - name: queue\n    kind: cache\n    interface: {type: redis}\n"+
			"  - name: api\n    kind: api\n    extension: https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n    interface: {type: http}\n"+
			redisCondition)
	result, err := Adapt("profile.yaml", data, catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skipped) != 2 || !strings.Contains(result.Skipped[0], "condition queue: kind cache has no adapter in") || !strings.Contains(result.Skipped[1], "condition api: kind api") {
		t.Errorf("skipped: %v", result.Skipped)
	}
	if len(result.Resources) != 1 || result.Resources[0].Name != "demo-cache" {
		t.Errorf("resources: %v", result.Resources)
	}
}

// TestNoConditionFromCatalog checks that a Profile without a kind from the catalog is not an error.
func TestNoConditionFromCatalog(t *testing.T) {
	catalog := testCatalog(t)
	for _, c := range []struct{ name, conditions string }{
		{"other kinds", "  - name: api\n    kind: cache\n    interface: {type: redis}\n"},
		{"no conditions", "  []\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			result, err := Adapt("profile.yaml", profile("demo", "  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2\n", c.conditions), catalog, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Resources) != 0 || result.Data == nil || len(result.Data) != 0 {
				t.Errorf("resources %v, data %q", result.Resources, result.Data)
			}
			if c.name == "other kinds" && (len(result.Skipped) != 1 || !strings.Contains(result.Skipped[0], "condition api: kind cache has no adapter in")) {
				t.Errorf("skipped: %v", result.Skipped)
			}
		})
	}
}

func TestNamespaceAndScope(t *testing.T) {
	catalog := testCatalog(t)
	data := profile("Shop.Front", redisExtension+"  - "+testPrefix+"/messaging.example.com/queue:1.2.3\n",
		redisCondition+
			// A Condition without a name uses the resource kind.
			"  - kind: messaging.example.com.queue\n    interface:\n      type: v1beta1\n      mode: &mode fifo\n      settings: {<<: {a: 1}, b: *mode}\n")
	result, err := Adapt("profile.yaml", data, catalog, Options{Namespace: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	want := `apiVersion: platform.demoteam.io/v1alpha1
kind: Redis
metadata:
  name: shop-front-cache
  namespace: shop
  annotations:
    runtimeconditions.io/profile: Shop.Front
    runtimeconditions.io/condition: cache
    runtimeconditions.io/extension: https://platform.example.com/extensions/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml
spec:
  size: small
---
apiVersion: messaging.example.com/v1beta1
kind: Queue
metadata:
  name: shop-front-queue
  annotations:
    runtimeconditions.io/profile: Shop.Front
    runtimeconditions.io/condition: conditions[1]
    runtimeconditions.io/extension: https://platform.example.com/extensions/messaging.example.com/queue/1.2.3/runtimeconditions.extension.yaml
spec:
  mode: fifo
  settings:
    a: 1
    b: fifo
`
	if string(result.Data) != want {
		t.Errorf("got:\n%s\nwant:\n%s", result.Data, want)
	}
}

// TestRenameInOneVersion checks that a rename applies only in the versions that have the field:
// interface.networkType is spec.networkType in v1 and spec.type in v2.
func TestRenameInOneVersion(t *testing.T) {
	dir := t.TempDir()
	writeCatalog(t, dir, []string{"testdata/inputs/renamed-field-crd.yaml"}, "0.1.0", generate.Rename{Field: "type", To: "networkType"})
	catalog, err := LoadCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	extension := "  - " + testPrefix + "/net.example.com/link:0.1.0\n"
	for _, c := range []struct{ version, want string }{
		{"v1", "spec:\n  networkType: public\n"},
		{"v2", "spec:\n  type: public\n"},
	} {
		t.Run(c.version, func(t *testing.T) {
			condition := "  - name: link\n    kind: net.example.com.link\n    interface: {type: " + c.version + ", networkType: public}\n"
			result, err := Adapt("profile.yaml", profile("demo", extension, condition), catalog, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(string(result.Data), c.want) {
				t.Errorf("got:\n%s\nwant it to end with:\n%s", result.Data, c.want)
			}
		})
	}

	// An adapter.yaml from before renames had versions is rejected, so it cannot rename a field
	// in the wrong version.
	adapter := filepath.Join(dir, "net.example.com/link/0.1.0", generate.AdapterFile)
	data, _ := os.ReadFile(adapter)
	if err := os.WriteFile(adapter, []byte(strings.Replace(string(data), "    versions: [v2]\n", "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), "each item of renames needs interfaceField, specField and versions") {
		t.Fatalf("got %v", err)
	}
}

func TestCatalogProblems(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if _, err := LoadCatalog(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no adapter.yaml found") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("adapter without extension", func(t *testing.T) {
		dir := t.TempDir()
		writeCatalog(t, dir, []string{"../kratix/manifests/promises/redis.yaml"}, "")
		if err := os.Remove(filepath.Join(dir, "platform.demoteam.io/redis/0.1.0", generate.DefinitionFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), "needs the extension definition next to it") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("empty adapter", func(t *testing.T) {
		dir := t.TempDir()
		writeCatalog(t, dir, []string{"../kratix/manifests/promises/redis.yaml"}, "")
		adapter := filepath.Join(dir, "platform.demoteam.io/redis/0.1.0", generate.AdapterFile)
		if err := os.WriteFile(adapter, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), "adapter.yaml: the file is empty") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("second document", func(t *testing.T) {
		dir := t.TempDir()
		writeCatalog(t, dir, []string{"../kratix/manifests/promises/redis.yaml"}, "")
		adapter := filepath.Join(dir, "platform.demoteam.io/redis/0.1.0", generate.AdapterFile)
		data, _ := os.ReadFile(adapter)
		if err := os.WriteFile(adapter, append(data, "---\nfoo: bar\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), "expected one YAML document, found more than one") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("unknown field", func(t *testing.T) {
		dir := t.TempDir()
		writeCatalog(t, dir, []string{"../kratix/manifests/promises/redis.yaml"}, "")
		adapter := filepath.Join(dir, "platform.demoteam.io/redis/0.1.0", generate.AdapterFile)
		data, _ := os.ReadFile(adapter)
		if err := os.WriteFile(adapter, append(data, "colour: red\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), "field colour not found") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestResourceName(t *testing.T) {
	for _, c := range []struct{ profile, condition, want string }{
		{"demo", "cache", "demo-cache"},
		{"My_App", "orders.db", "my-app-orders-db"},
		{"--a--", "--b--", "a-b"},
		{"app", "Cache 2", "app-cache-2"},
		{strings.Repeat("a", 30), strings.Repeat("b", 32), strings.Repeat("a", 30) + "-" + strings.Repeat("b", 32)},
	} {
		got, err := resourceName(c.profile, c.condition)
		if err != nil || got != c.want {
			t.Errorf("resourceName(%q, %q) = %q, %v; want %q", c.profile, c.condition, got, err, c.want)
		}
	}
}

// TestYAML11Quoting checks that text which YAML 1.1 readers would take for a boolean or a base 60
// number, such as on or 1:20, stays quoted in the written resource.
func TestYAML11Quoting(t *testing.T) {
	catalog := testCatalog(t)
	conditions := "  - name: lab\n    kind: labs.example.com.sandbox\n    interface:\n      type: v1\n      sexa: \"1:20\"\n      word: \"on\"\n      list: [\"1:30.5\", \"-2:05\"]\n"
	result, err := Adapt("profile.yaml", profile("demo", "  - "+testPrefix+"/labs.example.com/sandbox:0.4.0\n", conditions), catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`sexa: "1:20"`, `word: "on"`, `- "1:30.5"`, `- "-2:05"`} {
		if !strings.Contains(string(result.Data), want) {
			t.Errorf("output has no %s:\n%s", want, result.Data)
		}
	}
}

// TestRuleText checks that a note shows the message of a rule first, short, and the rule after it.
func TestRuleText(t *testing.T) {
	long := strings.Repeat("x", maxMessage+20)
	for _, c := range []struct {
		rule kube.TransitionRule
		want string
	}{
		{kube.TransitionRule{Rule: "self > 0"}, `"self > 0"`},
		{kube.TransitionRule{Rule: "self > 0", Message: " must be more than 0. "}, `"must be more than 0" (self > 0)`},
		{kube.TransitionRule{Rule: "self > 0", Message: long}, `"` + long[:maxMessage] + `…" (self > 0)`},
		{kube.TransitionRule{Rule: "self > 0 &&\n  self < 9\n"}, `"self > 0 && self < 9"`},
		{kube.TransitionRule{Rule: "self > 0 &&\n  self < 9\n", Message: "from 1 to 8"}, `"from 1 to 8" (self > 0 && self < 9)`},
	} {
		if got := ruleText(c.rule); got != c.want {
			t.Errorf("ruleText(%+v) = %s, want %s", c.rule, got, c.want)
		}
	}
}

// TestInterfacePath checks that a field under spec in a Kubernetes message becomes the field of
// the interface, with renames undone in the versions that have them.
func TestInterfacePath(t *testing.T) {
	adapter := &Adapter{Renames: []Rename{{InterfaceField: "networkType", SpecField: "type", Versions: []string{"v1"}}}}
	for _, c := range []struct{ version, problem, want string }{
		{"v1", "spec: Invalid value: too big", "interface: Invalid value: too big"},
		{"v1", `spec.type[0].name: Invalid value: "x": spec.type[0].name in body must be of type email: "x"`, `interface.networkType[0].name: Invalid value: "x": interface.networkType[0].name in body must be of type email: "x"`},
		{"v2", "spec.type: Required value", "interface.type: Required value"},
		{"v1", "metadata.name: Invalid value: x", "metadata.name: Invalid value: x"},
		{"v1", `unknown field "spec.x"`, `unknown field "spec.x"`},
	} {
		if got := adapter.interfacePath(c.version, c.problem); got != c.want {
			t.Errorf("interfacePath(%s, %q) = %q, want %q", c.version, c.problem, got, c.want)
		}
	}
}

// TestEveryCondition checks that the error names the problems of every Condition, not only the first.
func TestEveryCondition(t *testing.T) {
	conditions := "  - name: one\n    kind: platform.demoteam.io.redis\n    interface: {type: v1beta1}\n" +
		"  - name: two\n    kind: platform.demoteam.io.redis\n    interface: {size: small}\n"
	_, err := Adapt("profile.yaml", profile("demo", redisExtension, conditions), testCatalog(t), Options{})
	for _, want := range []string{`profile.yaml: condition one: interface.type "v1beta1" is not a version`, "; profile.yaml: condition two: interface.type is missing"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

// TestTransitionRule checks that a CEL rule with oldSelf is not checked, as Kubernetes checks it
// only when a resource changes, and that the adapter says so.
func TestTransitionRule(t *testing.T) {
	catalog := testCatalog(t)
	conditions := "  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1, region: eu}\n" +
		"  - name: queue-2\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1}\n"
	result, err := Adapt("profile.yaml", profile("demo", queueExtension, conditions), catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`condition queue: did not check the rule "region cannot change" (self == oldSelf) on spec.region of Queue v1beta1: it uses oldSelf, so Kubernetes checks it only when the resource changes, not when it is created`,
		`condition queue-2: did not check the rule "region cannot change" (self == oldSelf) on spec.region of Queue v1beta1: it uses oldSelf, so Kubernetes checks it only when the resource changes, not when it is created`,
	}
	if !reflect.DeepEqual(result.Notes, want) {
		t.Errorf("notes %q, want %q", result.Notes, want)
	}
	if len(result.Resources) != 2 {
		t.Errorf("resources: %v", result.Resources)
	}
}

// TestOptional checks that a resource from an optional Condition carries the optional annotation,
// and that other resources do not.
func TestOptional(t *testing.T) {
	catalog := testCatalog(t)
	conditions := "  - name: a\n    kind: platform.demoteam.io.redis\n    optional: true\n    interface: {type: v1alpha1}\n" +
		"  - name: b\n    kind: platform.demoteam.io.redis\n    optional: false\n    interface: {type: v1alpha1}\n" +
		"  - name: c\n    kind: platform.demoteam.io.redis\n    interface: {type: v1alpha1}\n"
	result, err := Adapt("profile.yaml", profile("demo", redisExtension, conditions), catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	documents := decodeAll(t, result.Data)
	for i, want := range []bool{true, false, false} {
		annotations := documents[i]["metadata"].(map[string]any)["annotations"].(map[string]any)
		value, found := annotations[AnnotationOptional]
		if result.Resources[i].Optional != want || found != want || (want && value != "true") {
			t.Errorf("resource %d: Optional %v, annotation %v %v; want %v", i, result.Resources[i].Optional, found, value, want)
		}
	}
}

// TestNoDefaultsWritten checks that the Kubernetes check fills in defaults only on its own copy:
// the written resource has no field that the Condition left out.
func TestNoDefaultsWritten(t *testing.T) {
	catalog := testCatalog(t)
	result, err := Adapt("profile.yaml", profile("demo", "  - "+testPrefix+"/data.example.com/database:0.3.0\n",
		"  - name: db\n    kind: data.example.com.database\n    interface: {type: v1, engine: postgres}\n"), catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(result.Data), "spec:\n  engine: postgres\n") {
		t.Errorf("the resource has more than the Condition asks for:\n%s", result.Data)
	}
}
