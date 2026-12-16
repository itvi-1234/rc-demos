package adapt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

// Annotations that every written resource carries.
const (
	AnnotationProfile   = "runtimeconditions.io/profile"
	AnnotationCondition = "runtimeconditions.io/condition"
	AnnotationExtension = "runtimeconditions.io/extension"
	// AnnotationOptional is "true" on a resource from a Condition with optional: true.
	AnnotationOptional = "runtimeconditions.io/optional"
)

// Options control the written resources.
type Options struct {
	// Namespace goes into metadata.namespace of each Namespaced resource. When empty, the
	// resources have no namespace, so "kubectl apply -n" decides.
	Namespace string
}

// Written is one written platform resource.
type Written struct {
	Condition  string // the Condition name, or conditions[<index>] when it has none
	APIVersion string
	Kind       string
	Name       string
	Extension  string
	// Optional is true for a Condition with optional: true. The Profile spec leaves the meaning
	// to the platform. The resource is written and checked like any other; a step that applies
	// the resources can use this to go on when an optional resource fails.
	Optional bool
	// ConditionName is the name of the Condition, or "" when it has none.
	ConditionName string
	Source        string // kratix-promise, crossplane-xrd or crd, from adapter.yaml
	Scope         string // Namespaced or Cluster
	Namespace     string // metadata.namespace of the resource, or "" when it has none
	// Object is the resource as JSON values, with whole numbers as int64, ready to send to the
	// Kubernetes API server.
	Object map[string]any
}

// Result is what Adapt produced.
type Result struct {
	Profile          string // metadata.name of the Profile
	ProfileNamespace string // metadata.namespace of the Profile, or "" when it has none
	Resources        []Written
	Data             []byte   // every resource as one multi-document YAML stream
	Skipped          []string // Conditions with a kind that no adapter in the catalog knows
	Notes            []string // what the adapter could not check, such as CEL rules that use oldSelf
}

// Adapt turns each Condition of the Profile whose kind has an adapter in the catalog into the
// platform resource. It writes nothing. Any problem with any Condition is an error, so it either
// returns every resource or none. A Profile with no Condition of a kind from the catalog gives no
// resources and empty Data: that is not an error.
func Adapt(name string, profile []byte, catalog *Catalog, options Options) (Result, error) {
	if options.Namespace != "" && !isDNS1123Label(options.Namespace) {
		return Result{}, fmt.Errorf("--namespace %q is not a valid namespace name: lower case letters, digits and '-', at most 63 characters", options.Namespace)
	}
	document, err := readProfile(name, profile)
	if err != nil {
		return Result{}, err
	}
	profileName, err := text(get(document, "metadata"), "name")
	if err != nil {
		return Result{}, fmt.Errorf("%s: metadata.%w", name, err)
	}
	if profileName == "" {
		return Result{}, fmt.Errorf("%s: the Profile has no metadata.name", name)
	}
	profileNamespace, err := text(get(document, "metadata"), "namespace")
	if err != nil {
		return Result{}, fmt.Errorf("%s: metadata.%w", name, err)
	}
	var references []string
	if list := get(document, "extensions"); list != nil && list.Kind == yaml.SequenceNode {
		for _, item := range list.Content {
			if item.Kind == yaml.ScalarNode {
				references = append(references, item.Value)
			}
		}
	}
	conditions := get(document, "conditions")
	if conditions != nil && conditions.Kind != yaml.SequenceNode {
		return Result{}, fmt.Errorf("%s: conditions must be a list", name)
	}

	result := Result{Profile: profileName, ProfileNamespace: profileNamespace}
	var documents []*yaml.Node
	names := map[string]string{}
	for index, condition := range conditionList(conditions) {
		label := fmt.Sprintf("conditions[%d]", index)
		if condition.Kind != yaml.MappingNode {
			return Result{}, fmt.Errorf("%s: condition %s: expected a mapping", name, label)
		}
		conditionName, err := text(condition, "name")
		if err != nil {
			return Result{}, fmt.Errorf("%s: condition %s: %w", name, label, err)
		}
		if conditionName != "" {
			label = conditionName
		}
		where := fmt.Sprintf("%s: condition %s", name, label)
		kind, err := text(condition, "kind")
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", where, err)
		}
		if kind == "" {
			return Result{}, fmt.Errorf("%s has no kind", where)
		}
		extension, err := text(condition, "extension")
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", where, err)
		}
		adapter, err := catalog.pick(kind, extension, references)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", where, err)
		}
		if adapter == nil {
			result.Skipped = append(result.Skipped, fmt.Sprintf("condition %s: kind %s has no adapter in %s", label, kind, catalog.dir))
			continue
		}
		resource, built, notes, err := build(condition, adapter, profileName, conditionName, label, options)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", where, err)
		}
		for _, note := range notes {
			note = fmt.Sprintf("condition %s: %s", label, note)
			if !slices.Contains(result.Notes, note) {
				result.Notes = append(result.Notes, note)
			}
		}
		if other, ok := names[resource.Name]; ok {
			return Result{}, fmt.Errorf("%s: conditions %s and %s both become a resource named %s; give the Conditions names that differ in letters or digits", name, other, label, resource.Name)
		}
		names[resource.Name] = label
		result.Resources = append(result.Resources, resource)
		documents = append(documents, built)
	}
	result.Data = []byte{}
	if len(documents) == 0 {
		return result, nil
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	for _, built := range documents {
		if err := encoder.Encode(built); err != nil {
			return Result{}, err
		}
	}
	if err := encoder.Close(); err != nil {
		return Result{}, err
	}
	result.Data = buffer.Bytes()
	return result, nil
}

// readProfile reads the one Profile document, with aliases and merge keys resolved.
func readProfile(name string, data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var found *yaml.Node
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(document.Content) == 0 || document.Content[0].Tag == "!!null" {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s: expected one Profile, found more than one YAML document", name)
		}
		found = document.Content[0]
	}
	if found == nil {
		return nil, fmt.Errorf("%s: the file is empty", name)
	}
	plain, err := generate.Plain(found)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if plain.Kind != yaml.MappingNode || scalar(plain, "apiVersion") != "runtimeconditions.io/v1alpha1" || scalar(plain, "kind") != "RuntimeConditionsProfile" {
		return nil, fmt.Errorf("%s: expected a RuntimeConditionsProfile (runtimeconditions.io/v1alpha1)", name)
	}
	return plain, nil
}

func conditionList(conditions *yaml.Node) []*yaml.Node {
	if conditions == nil {
		return nil
	}
	return conditions.Content
}

// pick returns the adapter for a Condition, or nil when no adapter in the catalog has its kind.
// As for rc, the extension must be listed under extensions in the Profile: a kind only has a
// meaning through an extension that the Profile lists.
func (c *Catalog) pick(kind, extension string, references []string) (*Adapter, error) {
	var candidates, listed []*Adapter
	for _, adapter := range c.adapters {
		if adapter.Kind == kind {
			candidates = append(candidates, adapter)
			if slices.ContainsFunc(references, adapter.matches) {
				listed = append(listed, adapter)
			}
		}
	}
	if extension != "" {
		for _, adapter := range c.adapters {
			if !adapter.matches(extension) {
				continue
			}
			if adapter.Kind != kind {
				return nil, fmt.Errorf("extension %s is for kind %s, not %s", extension, adapter.Kind, kind)
			}
			if !slices.Contains(listed, adapter) {
				return nil, fmt.Errorf("extension %s is not listed under extensions in the Profile; add it there", extension)
			}
			return adapter, nil
		}
		if len(candidates) == 0 {
			// The extension and the kind come from another catalog.
			return nil, nil
		}
		return nil, fmt.Errorf("extension %s is not in the catalog %s; for kind %s it has %s", extension, c.dir, kind, extensionList(candidates))
	}
	switch {
	case len(candidates) == 0:
		return nil, nil
	case len(listed) == 1:
		return listed[0], nil
	case len(listed) == 0:
		return nil, fmt.Errorf("the Profile lists no extension of kind %s that is in the catalog %s; the catalog has %s; list it under extensions in the Profile", kind, c.dir, extensionList(candidates))
	default:
		return nil, fmt.Errorf("the Profile lists more than one extension of kind %s: %s; list only one of them under extensions in the Profile, or set extension in the Condition", kind, extensionList(listed))
	}
}

func extensionList(adapters []*Adapter) string {
	var ids []string
	for _, adapter := range adapters {
		ids = append(ids, adapter.Extension)
	}
	slices.Sort(ids)
	return strings.Join(ids, ", ")
}

// build checks one Condition and writes the platform resource for it. It first checks the
// Condition against the JSON Schema of the extension, as rc does, because those messages are easy
// to read. Then it checks the resource as the Kubernetes API server does, with the CEL rules.
func build(condition *yaml.Node, adapter *Adapter, profileName, conditionName, label string, options Options) (Written, *yaml.Node, []string, error) {
	iface := get(condition, "interface")
	if iface == nil || iface.Kind != yaml.MappingNode {
		return Written{}, nil, nil, errors.New("interface must be a mapping with type and the fields of the resource")
	}
	interfaceType, err := text(iface, "type")
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("interface.%w", err)
	}
	if interfaceType == "" {
		return Written{}, nil, nil, fmt.Errorf("interface.type is missing; use %s", strings.Join(adapter.Resource.Versions, " or "))
	}
	if !slices.Contains(adapter.Resource.Versions, interfaceType) {
		return Written{}, nil, nil, fmt.Errorf("interface.type %q is not a version of %s (%s); use %s", interfaceType, adapter.Resource.Kind, adapter.Resource.Group, strings.Join(adapter.Resource.Versions, " or "))
	}
	optional := false
	if value := get(condition, "optional"); value != nil {
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!bool" {
			return Written{}, nil, nil, fmt.Errorf("optional must be true or false, not %s", describe(value))
		}
		optional = value.Value == "true"
	}
	var decoded any
	if err := condition.Decode(&decoded); err != nil {
		return Written{}, nil, nil, err
	}
	value, err := jsonValue(decoded)
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("cannot be checked: %w", err)
	}
	if err := adapter.validate(interfaceType, value); err != nil {
		return Written{}, nil, nil, fmt.Errorf("interface does not match the schema of kind %s, interface type %s: %w", adapter.Kind, interfaceType, err)
	}

	named := conditionName
	if conditionName == "" {
		// A Condition may leave out its name. The resource kind stands in for it.
		conditionName = adapter.Resource.Kind
	}
	resourceName, err := resourceName(profileName, conditionName)
	if err != nil {
		return Written{}, nil, nil, err
	}

	spec := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(iface.Content); i += 2 {
		if name := iface.Content[i].Value; name != "type" {
			spec.Content = append(spec.Content, str(adapter.specField(interfaceType, name)), iface.Content[i+1])
		}
	}
	metadata := mapping("name", str(resourceName))
	if options.Namespace != "" && adapter.Resource.Scope == "Namespaced" {
		metadata.Content = append(metadata.Content, str("namespace"), str(options.Namespace))
	}
	annotations := mapping(
		AnnotationProfile, str(profileName),
		AnnotationCondition, str(label),
		AnnotationExtension, str(adapter.Extension),
	)
	if optional {
		annotations.Content = append(annotations.Content, str(AnnotationOptional), str("true"))
	}
	metadata.Content = append(metadata.Content, str("annotations"), annotations)
	apiVersion := adapter.Resource.Group + "/" + interfaceType
	document, err := generate.Plain(mapping(
		"apiVersion", str(apiVersion),
		"kind", str(adapter.Resource.Kind),
		"metadata", metadata,
		"spec", spec,
	))
	if err != nil {
		return Written{}, nil, nil, err
	}
	if err := adapter.validateResource(interfaceType, document); err != nil {
		return Written{}, nil, nil, err
	}
	var notes []string
	for _, rule := range adapter.kubernetes.TransitionRules(interfaceType) {
		notes = append(notes, fmt.Sprintf("did not check the rule %q on %s of %s %s: it uses oldSelf, so Kubernetes checks it only when the resource changes, not when it is created", rule.Rule, rule.Path, adapter.Resource.Kind, interfaceType))
	}
	object, err := jsonObject(document)
	if err != nil {
		return Written{}, nil, nil, err
	}
	written := Written{
		Condition: label, APIVersion: apiVersion, Kind: adapter.Resource.Kind, Name: resourceName,
		Extension: adapter.Extension, Optional: optional, ConditionName: named,
		Source: adapter.Source, Scope: adapter.Resource.Scope, Object: object,
	}
	if adapter.Resource.Scope == "Namespaced" {
		written.Namespace = options.Namespace
	}
	return written, document, notes, nil
}

// validateResource checks the written resource as the Kubernetes API server checks it when it is
// created: the schema, list types, embedded objects and the CEL rules. The check fills in
// defaults on a copy, as the API server does; the written resource keeps no default.
func (a *Adapter) validateResource(version string, document *yaml.Node) error {
	var decoded any
	if err := document.Decode(&decoded); err != nil {
		return err
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return err
	}
	problems, err := a.kubernetes.Validate(version, data)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("the Kubernetes API server would reject the %s resource: %s", a.Resource.Kind, strings.Join(problems, "; "))
	}
	return nil
}

// jsonObject turns a written resource into JSON values. Whole numbers become int64, as the
// Kubernetes client libraries expect.
func jsonObject(document *yaml.Node) (map[string]any, error) {
	var decoded any
	if err := document.Decode(&decoded); err != nil {
		return nil, err
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := utiljson.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	return object, nil
}

// describe writes a YAML value for a message.
func describe(value *yaml.Node) string {
	switch {
	case value.Kind == yaml.MappingNode:
		return "a mapping"
	case value.Kind == yaml.SequenceNode:
		return "a list"
	case value.ShortTag() == "!!str":
		return fmt.Sprintf("the text %q", value.Value)
	}
	return value.Value
}

var notNameCharacters = regexp.MustCompile(`[^a-z0-9-]+`)
var dashes = regexp.MustCompile(`-{2,}`)
var dns1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func isDNS1123Label(value string) bool {
	return len(value) <= 63 && dns1123Label.MatchString(value)
}

// resourceName makes the resource name from the Profile name and the Condition name: lower case,
// every other character becomes '-', no repeated '-' and none at the ends.
func resourceName(profileName, conditionName string) (string, error) {
	name := notNameCharacters.ReplaceAllString(strings.ToLower(profileName+"-"+conditionName), "-")
	name = strings.Trim(dashes.ReplaceAllString(name, "-"), "-")
	switch {
	case name == "":
		return "", fmt.Errorf("the Profile name %q and the Condition name %q give no resource name; use names with letters or digits", profileName, conditionName)
	case len(name) > 63:
		return "", fmt.Errorf("the resource name %s has %d characters, but at most 63 are allowed, because Crossplane puts the name into label values; use a shorter Profile or Condition name", name, len(name))
	case !isDNS1123Label(name):
		return "", fmt.Errorf("the resource name %s is not a valid name: lower case letters, digits and '-'", name)
	}
	return name, nil
}

// mapping makes a mapping node from key and value pairs, in order.
func mapping(pairs ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(pairs); i += 2 {
		node.Content = append(node.Content, str(pairs[i].(string)), pairs[i+1].(*yaml.Node))
	}
	return node
}

// str is a string scalar. generate.Plain quotes it where YAML 1.1 readers would take it for a boolean.
func str(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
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

// text returns the string value of key in a mapping node, or "" when the key is not there. A
// value that is not a string, such as a number, null or a list, is an error.
func text(node *yaml.Node, key string) (string, error) {
	value := get(node, key)
	switch {
	case value == nil:
		return "", nil
	case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str":
		return value.Value, nil
	case value.Kind == yaml.MappingNode:
		return "", fmt.Errorf("%s must be a string, not a mapping", key)
	case value.Kind == yaml.SequenceNode:
		return "", fmt.Errorf("%s must be a string, not a list", key)
	case value.ShortTag() == "!!null":
		return "", fmt.Errorf("%s must be a string, not null", key)
	default:
		return "", fmt.Errorf("%s must be a string, not %s; put it in quotes to use it as text", key, value.Value)
	}
}

// scalar returns the scalar value of key in a mapping node, or "".
func scalar(node *yaml.Node, key string) string {
	value := get(node, key)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}
