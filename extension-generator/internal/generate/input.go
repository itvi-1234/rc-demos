package generate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
	k8sversion "k8s.io/apimachinery/pkg/version"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// Source kinds the generator reads.
const (
	sourcePromise = "Kratix Promise"
	sourceXRD     = "Crossplane XRD"
	sourceCRD     = "Kubernetes CustomResourceDefinition"
)

// source is one Kratix Promise, Crossplane XRD or CustomResourceDefinition, reduced to what the
// generator needs.
type source struct {
	origin   string // where it was read from, for messages
	from     string // sourcePromise, sourceXRD or sourceCRD
	name     string // metadata.name of the Promise, XRD or CRD
	group    string
	kind     string
	version  string // extension version found in the source, if any
	scope    string // Namespaced or Cluster
	versions []apiVersion

	// The nodes below point to the lines of the input, for source links. The expander keeps the
	// line and column of each node, so they point to what the user wrote, also through aliases.
	text         *sourcemap.Text // the input text, set only when source links are asked for
	root         *yaml.Node      // the document
	spec         *yaml.Node      // spec of the CRD or XRD: spec.api.spec of a Promise
	versionLabel sourcemap.Place // the kratix.io/promise-version label, when the version came from it
}

// apiVersion is one served version of the API and its openAPIV3Schema.
type apiVersion struct {
	name       string
	schema     *yaml.Node // the openAPIV3Schema mapping, or nil
	storage    bool       // storage, or referenceable in a Crossplane XRD
	deprecated bool
	node       *yaml.Node // the item of spec.versions
	schemaKey  *yaml.Node // the key openAPIV3Schema
}

var semverPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)

// readSources reads every YAML document in data. Empty documents are skipped. Any other document
// must be a Kratix Promise, a Crossplane v2 XRD or a CustomResourceDefinition.
func readSources(origin string, data []byte) ([]source, []string, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var sources []source
	var skipped []string
	for index := 1; ; index++ {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: document %d: %w", origin, index, err)
		}
		if len(document.Content) == 0 || document.Content[0].Kind == yaml.ScalarNode && document.Content[0].Tag == "!!null" {
			continue
		}
		where := fmt.Sprintf("%s: document %d", origin, index)
		// Read the document as Kubernetes does: follow aliases and apply merge keys first.
		root, err := (&expander{left: maxNodes}).expand(document.Content[0])
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", where, err)
		}
		if root.Kind != yaml.MappingNode {
			return nil, nil, fmt.Errorf("%s: expected a mapping", where)
		}
		keyNotes, err := readAsKubernetes(root)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", where, err)
		}
		for _, note := range keyNotes {
			skipped = append(skipped, fmt.Sprintf("%s: %s", where, note))
		}
		found, notes, err := readSource(where, root)
		if err != nil {
			return nil, nil, err
		}
		skipped = append(skipped, notes...)
		found.root = root
		sources = append(sources, found)
	}
	if len(sources) == 0 {
		return nil, nil, fmt.Errorf("%s: no Kratix Promise, Crossplane XRD or CustomResourceDefinition found", origin)
	}
	return sources, skipped, nil
}

func readSource(where string, root *yaml.Node) (source, []string, error) {
	apiVersionValue := scalar(root, "apiVersion")
	kind := scalar(root, "kind")
	name := scalar(get(root, "metadata"), "name")
	switch {
	case apiVersionValue == "platform.kratix.io/v1alpha1" && kind == "Promise":
		return readPromise(where, name, root)
	case apiVersionValue == "apiextensions.crossplane.io/v2" && kind == "CompositeResourceDefinition":
		return readXRD(where, name, root)
	case apiVersionValue == "apiextensions.k8s.io/v1" && kind == "CustomResourceDefinition":
		return readCRD(where, name, root)
	case apiVersionValue == "apiextensions.crossplane.io/v1" && kind == "CompositeResourceDefinition":
		return source{}, nil, fmt.Errorf("%s: XRD %s uses apiextensions.crossplane.io/v1; only apiextensions.crossplane.io/v2 XRDs are supported", where, name)
	case kind == "":
		return source{}, nil, fmt.Errorf("%s: the document has no kind; expected a Kratix Promise, a Crossplane v2 XRD or a CustomResourceDefinition", where)
	}
	return source{}, nil, fmt.Errorf("%s: %s %s is not supported; expected a Kratix Promise (platform.kratix.io/v1alpha1), a Crossplane XRD (apiextensions.crossplane.io/v2) or a CustomResourceDefinition (apiextensions.k8s.io/v1)", where, apiVersionValue, kind)
}

// readCRD reads a plain CustomResourceDefinition, as a Promise holds one in spec.api. It has no
// version label, so the extension version comes from --version.
func readCRD(where, name string, root *yaml.Node) (source, []string, error) {
	if name == "" {
		return source{}, nil, fmt.Errorf("%s: the CustomResourceDefinition has no metadata.name", where)
	}
	spec := get(root, "spec")
	found := source{origin: where, from: sourceCRD, name: name}
	if err := crdScope(&found, spec); err != nil {
		return source{}, nil, fmt.Errorf("%s: CustomResourceDefinition %s: %w", where, name, err)
	}
	notes, err := readAPI(where, &found, spec)
	return found, notes, err
}

// crdScope reads spec.scope of a CustomResourceDefinition, which must say its scope.
func crdScope(found *source, spec *yaml.Node) error {
	switch found.scope = scalar(spec, "scope"); found.scope {
	case "Namespaced", "Cluster":
		return nil
	case "":
		return fmt.Errorf("spec.scope is missing; set it to Namespaced or Cluster")
	}
	return fmt.Errorf("spec.scope %q must be Namespaced or Cluster", found.scope)
}

func readPromise(where, name string, root *yaml.Node) (source, []string, error) {
	if name == "" {
		return source{}, nil, fmt.Errorf("%s: the Promise has no metadata.name", where)
	}
	spec := get(root, "spec")
	api := get(spec, "api")
	if api == nil || api.Kind != yaml.MappingNode || len(api.Content) == 0 {
		return source{}, nil, fmt.Errorf("%s: Promise %s has no spec.api, so it offers no API to describe", where, name)
	}
	if scalar(api, "apiVersion") != "apiextensions.k8s.io/v1" || scalar(api, "kind") != "CustomResourceDefinition" {
		return source{}, nil, fmt.Errorf("%s: Promise %s: spec.api must be an apiextensions.k8s.io/v1 CustomResourceDefinition", where, name)
	}
	found := source{origin: where, from: sourcePromise, name: name}
	// A CustomResourceDefinition must say its scope.
	switch found.scope = scalar(get(api, "spec"), "scope"); found.scope {
	case "Namespaced", "Cluster":
	case "":
		return source{}, nil, fmt.Errorf("%s: Promise %s: spec.api has no spec.scope; set it to Namespaced or Cluster", where, name)
	default:
		return source{}, nil, fmt.Errorf("%s: Promise %s: spec.api spec.scope %q must be Namespaced or Cluster", where, name, found.scope)
	}
	if label := scalar(get(get(root, "metadata"), "labels"), "kratix.io/promise-version"); label != "" {
		found.version = strings.TrimPrefix(label, "v")
		found.versionLabel = pair(get(get(root, "metadata"), "labels"), "kratix.io/promise-version")
		if !semverPattern.MatchString(found.version) {
			return source{}, nil, fmt.Errorf("%s: Promise %s: label kratix.io/promise-version %q is not a semantic version such as v0.1.0; set --version", where, name, label)
		}
	}
	notes, err := readAPI(where, &found, get(api, "spec"))
	return found, notes, err
}

func readXRD(where, name string, root *yaml.Node) (source, []string, error) {
	if name == "" {
		return source{}, nil, fmt.Errorf("%s: the XRD has no metadata.name", where)
	}
	spec := get(root, "spec")
	found := source{origin: where, from: sourceXRD, name: name}
	// A Crossplane v2 XRD is Namespaced when it does not say its scope.
	switch found.scope = scalar(spec, "scope"); found.scope {
	case "Namespaced", "Cluster":
	case "":
		found.scope = "Namespaced"
	case "LegacyCluster":
		return source{}, nil, fmt.Errorf("%s: XRD %s has scope LegacyCluster, which is for claims; only Namespaced and Cluster XRDs are supported", where, name)
	default:
		return source{}, nil, fmt.Errorf("%s: XRD %s: spec.scope %q must be Namespaced or Cluster", where, name, found.scope)
	}
	notes, err := readAPI(where, &found, spec)
	return found, notes, err
}

// readAPI reads the group, kind and served versions of a CRD or XRD spec.
func readAPI(where string, found *source, spec *yaml.Node) ([]string, error) {
	found.spec = spec
	found.group = scalar(spec, "group")
	found.kind = scalar(get(spec, "names"), "kind")
	if found.group == "" || found.kind == "" {
		return nil, fmt.Errorf("%s: %s %s needs spec.group and spec.names.kind", where, found.from, found.name)
	}
	// Kubernetes allows only these names. The checks also keep the output paths inside --out.
	if len(found.group) > 253 || !dns1123Subdomain.MatchString(found.group) {
		return nil, fmt.Errorf("%s: %s %s: spec.group %q is not a DNS subdomain such as platform.example.com", where, found.from, found.name, found.group)
	}
	if !isDNS1035Label(strings.ToLower(found.kind)) {
		return nil, fmt.Errorf("%s: %s %s: spec.names.kind %q must start with a letter and have only letters, digits and '-'", where, found.from, found.name, found.kind)
	}
	versions := get(spec, "versions")
	if versions == nil || versions.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: %s %s has no spec.versions", where, found.from, found.name)
	}
	var notes []string
	for _, version := range versions.Content {
		name := scalar(version, "name")
		if name == "" {
			return nil, fmt.Errorf("%s: %s %s has a version without a name", where, found.from, found.name)
		}
		if !isDNS1035Label(name) {
			return nil, fmt.Errorf("%s: %s %s: version name %q must be lower case letters, digits and '-', starting with a letter", where, found.from, found.name, name)
		}
		served, err := boolValue(version, "served")
		if err != nil {
			return nil, fmt.Errorf("%s: %s %s, version %s: %w", where, found.from, found.name, name, err)
		}
		if !served {
			notes = append(notes, fmt.Sprintf("%s %s: version %s is not served, so it gets no interface type", found.from, found.name, name))
			continue
		}
		for _, existing := range found.versions {
			if existing.name == name {
				return nil, fmt.Errorf("%s: %s %s lists version %s twice", where, found.from, found.name, name)
			}
		}
		schemaPlace := pair(get(version, "schema"), "openAPIV3Schema")
		schema := schemaPlace.Value
		if schema == nil || schema.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s: %s %s, version %s: there is no schema.openAPIV3Schema, so the tool cannot tell which fields the API takes", where, found.from, found.name, name)
		}
		// These only choose the interface type of a starter Condition, so a value that is not a
		// boolean counts as false.
		storageKey := "storage"
		if found.from == sourceXRD {
			// Crossplane stores the referenceable version.
			storageKey = "referenceable"
		}
		storage, _ := boolValue(version, storageKey)
		deprecated, _ := boolValue(version, "deprecated")
		found.versions = append(found.versions, apiVersion{name: name, schema: schema, storage: storage, deprecated: deprecated, node: version, schemaKey: schemaPlace.Key})
	}
	if len(found.versions) == 0 {
		return nil, fmt.Errorf("%s: %s %s has no served version", where, found.from, found.name)
	}
	return notes, nil
}

// starterVersion returns the version that a new Condition should use: the storage version, else
// the newest served version that is not deprecated, else the first one.
func (s source) starterVersion() string {
	newest := ""
	for _, version := range s.versions {
		if version.storage {
			return version.name
		}
		if !version.deprecated && (newest == "" || k8sversion.CompareKubeAwareVersionStrings(version.name, newest) > 0) {
			newest = version.name
		}
	}
	if newest == "" && len(s.versions) > 0 {
		return s.versions[0].name
	}
	return newest
}

var dns1123Subdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

var dns1035Label = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

func isDNS1035Label(value string) bool {
	return len(value) <= 63 && dns1035Label.MatchString(value)
}

// yaml11Bools are the words that Kubernetes tools read as booleans when they are not quoted.
// Kubernetes reads YAML 1.1, so yes, on and their kin count too.
var yaml11Bools = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true,
	"true": true, "True": true, "TRUE": true, "on": true, "On": true, "ON": true,
	"n": false, "N": false, "no": false, "No": false, "NO": false,
	"false": false, "False": false, "FALSE": false, "off": false, "Off": false, "OFF": false,
}

// boolValue reads a boolean keyword such as served or nullable. A missing keyword is false. The
// document was read with readAsKubernetes, so an unquoted yes is already the boolean true.
func boolValue(node *yaml.Node, key string) (bool, error) {
	value := get(node, key)
	if value == nil {
		return false, nil
	}
	if value.Kind == yaml.ScalarNode && value.ShortTag() == "!!bool" {
		if result, ok := yaml11Bools[value.Value]; ok {
			return result, nil
		}
	}
	return false, fmt.Errorf("%s must be true or false, not %q", key, value.Value)
}

// maxNodes limits how large a document may grow when its aliases are expanded.
const maxNodes = 1_000_000

// expander copies a YAML tree, replacing each alias with a copy of what it points to and each
// merge key (<<) with the keys it merges. Keys written in the mapping win over merged keys, and an
// earlier merged mapping wins over a later one.
type expander struct{ left int }

func (e *expander) expand(node *yaml.Node) (*yaml.Node, error) {
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if e.left--; e.left < 0 {
		return nil, errors.New("the document is too large once its YAML aliases are expanded")
	}
	copied := *node
	copied.Anchor, copied.Content = "", nil
	if node.Kind != yaml.MappingNode {
		for _, child := range node.Content {
			expanded, err := e.expand(child)
			if err != nil {
				return nil, err
			}
			copied.Content = append(copied.Content, expanded)
		}
		return &copied, nil
	}
	isMerge := func(key *yaml.Node) bool { return key.Kind == yaml.ScalarNode && key.ShortTag() == "!!merge" }
	written := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if !isMerge(node.Content[i]) {
			written[node.Content[i].Value] = true
		}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, err := e.expand(node.Content[i])
		if err != nil {
			return nil, err
		}
		value, err := e.expand(node.Content[i+1])
		if err != nil {
			return nil, err
		}
		if !isMerge(node.Content[i]) {
			copied.Content = append(copied.Content, key, value)
			continue
		}
		sources := []*yaml.Node{value}
		if value.Kind == yaml.SequenceNode {
			sources = value.Content
		}
		for _, source := range sources {
			if source.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("line %d: a merge key (<<) must point to a mapping or a list of mappings", node.Content[i].Line)
			}
			for j := 0; j+1 < len(source.Content); j += 2 {
				if name := source.Content[j].Value; !written[name] {
					written[name] = true
					copied.Content = append(copied.Content, source.Content[j], source.Content[j+1])
				}
			}
		}
	}
	return &copied, nil
}

// get returns the value of key in a mapping node, or nil.
func get(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// pair returns the place of key and its value in a mapping node, for source links. It is empty
// when the key is not there.
func pair(node *yaml.Node, key string) sourcemap.Place {
	if node == nil || node.Kind != yaml.MappingNode {
		return sourcemap.Place{}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return sourcemap.Place{Key: node.Content[i], Value: node.Content[i+1]}
		}
	}
	return sourcemap.Place{}
}

// scalar returns the scalar value of key in a mapping node, or "".
func scalar(node *yaml.Node, key string) string {
	value := get(node, key)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}
