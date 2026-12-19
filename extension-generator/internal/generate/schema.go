package generate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// schemaOrder is the order of keywords in a generated JSON Schema object.
var schemaOrder = []string{
	"type", "enum", "format", "pattern", "minLength", "maxLength",
	"minimum", "exclusiveMinimum", "maximum", "exclusiveMaximum", "multipleOf",
	"minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties",
	"required", "properties", "additionalProperties", "items",
	"allOf", "anyOf", "oneOf", "not", "title", "description",
}

// copied keywords have the same meaning in OpenAPI v3 (Kubernetes) and JSON Schema 2020-12.
var copied = map[string]bool{
	"format": true, "pattern": true, "minLength": true, "maxLength": true, "multipleOf": true,
	"minItems": true, "maxItems": true, "uniqueItems": true, "minProperties": true, "maxProperties": true,
	"title": true,
}

// handled keywords are read by the converter itself.
var handled = map[string]bool{
	"type": true, "enum": true, "minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
	"required": true, "properties": true, "additionalProperties": true, "items": true,
	"allOf": true, "anyOf": true, "oneOf": true, "not": true, "description": true, "default": true, "nullable": true,
	"x-kubernetes-int-or-string": true, "x-kubernetes-preserve-unknown-fields": true,
	"x-kubernetes-list-type": true, "x-kubernetes-list-map-keys": true, "x-kubernetes-validations": true,
	"x-kubernetes-embedded-resource": true,
	// These change how Kubernetes merges or documents a value, not which values are valid.
	"x-kubernetes-map-type": true, "example": true, "externalDocs": true,
}

// schema is a generated JSON Schema object before it is written out in schemaOrder.
type schema map[string]*yaml.Node

// enumValues is a list of allowed string values found at a Condition field path.
type enumValues struct {
	path   string // such as interface.size or interface.ports[].protocol
	values []string
	place  sourcemap.Place // the enum in the input, for source links
	key    *yaml.Node      // the key of the field in the input, for source links
	// renamed tells that a rename changed the path, so the path also comes from the rename option.
	renamed bool
}

// converter turns the OpenAPI v3 schema of a Kubernetes API into JSON Schema 2020-12.
type converter struct {
	kind     string // the Kubernetes kind, for fallback descriptions
	where    string // for warnings, such as "Kratix Promise redis, version v1alpha1"
	warnings []string
	enums    []enumValues
	// rec records where each written node came from in text, the input. Both are nil when no
	// source links are asked for.
	rec  *sourcemap.Recorder
	text *sourcemap.Text
}

// place says where a schema sits, for descriptions, warnings and field values.
type place struct {
	path      string // the path in the Kubernetes object, such as spec.size
	valuePath string // the path in the Condition, or "" where field values cannot point
	fallback  string // description to use when the schema has none
	element   bool   // a list item or a map value, which cannot be left out on its own
	// For source links: the schema object in the input, the key of the field it belongs to, and
	// where the extra sentences for its description came from.
	source sourcemap.Place
	field  *yaml.Node
	notes  []sourcemap.Place
}

// record records that the written node out came from places in the input.
func (c *converter) record(out *yaml.Node, places ...sourcemap.Place) {
	if c.rec != nil {
		c.rec.Add(out, c.text.Targets(places...)...)
	}
}

// node writes a converted schema object and records that it came from the schema object at source.
func (c *converter) node(converted schema, source sourcemap.Place) *yaml.Node {
	written := converted.node()
	c.record(written, source)
	return written
}

func (c *converter) warn(path, format string, args ...any) {
	warning := fmt.Sprintf("%s: %s: %s", c.where, path, fmt.Sprintf(format, args...))
	if !slices.Contains(c.warnings, warning) {
		c.warnings = append(c.warnings, warning)
	}
}

// convert converts one schema object. extra holds sentences to add to its description.
func (c *converter) convert(in *yaml.Node, at place, extra ...string) (schema, error) {
	if in == nil || in.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: %s: expected a schema object", c.where, at.path)
	}
	out := schema{}
	for i := 0; i+1 < len(in.Content); i += 2 {
		key, value := in.Content[i].Value, in.Content[i+1]
		switch {
		case key == "$ref":
			return nil, fmt.Errorf("%s: %s: the schema has $ref (line %d), but Kubernetes does not allow $ref in the schema of a CustomResourceDefinition; write the referenced schema out in full", c.where, at.path, in.Content[i].Line)
		case copied[key]:
			out[key] = clone(value)
			c.record(out[key], sourcemap.Place{Key: in.Content[i], Value: value})
		case !handled[key]:
			c.warn(at.path, "dropped %s, which this tool does not know", key)
		}
	}
	flags := map[string]bool{}
	for _, key := range []string{"nullable", "x-kubernetes-int-or-string", "x-kubernetes-preserve-unknown-fields", "x-kubernetes-embedded-resource"} {
		value, err := boolValue(in, key)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", c.where, at.path, err)
		}
		flags[key] = value
	}
	nullable, intOrString := flags["nullable"], flags["x-kubernetes-int-or-string"]
	preserve, embedded := flags["x-kubernetes-preserve-unknown-fields"], flags["x-kubernetes-embedded-resource"]
	kubernetesType := scalar(in, "type")

	var types []string
	typePlaces := []sourcemap.Place{pair(in, "type")}
	switch {
	case intOrString:
		types = []string{"integer", "string"}
		typePlaces = append(typePlaces, pair(in, "x-kubernetes-int-or-string"))
	case kubernetesType != "":
		types = []string{kubernetesType}
	}
	enum := get(in, "enum")
	// Kubernetes rejects null for a field with an enum, even when the field is nullable and even
	// when the enum lists null. So null is only allowed for a nullable field without an enum.
	if nullable && enum != nil {
		c.warn(at.path, "nullable is not used, because Kubernetes rejects null for a field with an enum")
	}
	if nullable && enum == nil && len(types) > 0 {
		types = append(types, "null")
		typePlaces = append(typePlaces, pair(in, "nullable"))
	}
	switch len(types) {
	case 0:
	case 1:
		out["type"] = str(types[0])
	default:
		out["type"] = flowStrings(types...)
	}
	c.record(out["type"], typePlaces...)

	if enum != nil {
		values := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
		allStrings := true
		var stringsOnly []string
		for _, item := range enum.Content {
			if item.Kind == yaml.ScalarNode && item.Tag == "!!null" {
				c.warn(at.path, "null in enum is left out, because Kubernetes rejects null for a field with an enum")
				continue
			}
			values.Content = append(values.Content, clone(item))
			if item.Kind == yaml.ScalarNode && item.Tag == "!!str" {
				stringsOnly = append(stringsOnly, item.Value)
			} else {
				allStrings = false
			}
			if len(types) > 0 && !matchesType(item, types) {
				hint := ""
				if slices.Contains(types, "string") && item.Kind == yaml.ScalarNode {
					hint = "; put it in quotes in the Promise or XRD if it is meant as text"
				}
				c.warn(at.path, "enum value %s (line %d) is not of type %s, so neither Kubernetes nor this extension accepts it%s", describeValue(item), item.Line, strings.Join(types, " or "), hint)
			}
		}
		out["enum"] = values
		c.record(values, pair(in, "enum"))
		if allStrings && len(stringsOnly) > 0 && at.valuePath != "" {
			c.enums = append(c.enums, enumValues{path: at.valuePath, values: stringsOnly, place: pair(in, "enum"), key: at.field})
		}
	}

	// OpenAPI v3.0 writes an exclusive bound as a flag next to minimum or maximum. JSON Schema
	// 2020-12 writes the bound itself under exclusiveMinimum or exclusiveMaximum.
	for _, bound := range [][2]string{{"minimum", "exclusiveMinimum"}, {"maximum", "exclusiveMaximum"}} {
		value := get(in, bound[0])
		exclusive, err := boolValue(in, bound[1])
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", c.where, at.path, err)
		}
		if value == nil {
			continue
		}
		if exclusive {
			out[bound[1]] = clone(value)
			c.record(out[bound[1]], pair(in, bound[0]), pair(in, bound[1]))
		} else {
			out[bound[0]] = clone(value)
			c.record(out[bound[0]], pair(in, bound[0]))
		}
	}

	var notes []string
	// noteSources are where the sentences in notes came from, for source links.
	var noteSources []sourcemap.Place
	switch listType := scalar(in, "x-kubernetes-list-type"); listType {
	case "set":
		out["uniqueItems"] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}
		c.record(out["uniqueItems"], pair(in, "x-kubernetes-list-type"))
	case "map":
		keys := stringList(get(in, "x-kubernetes-list-map-keys"))
		if len(keys) > 0 {
			notes = append(notes, fmt.Sprintf("Each item must have a different %s.", joinWords(keys)))
			noteSources = append(noteSources, pair(in, "x-kubernetes-list-map-keys"))
			c.warn(at.path, "x-kubernetes-list-type map with keys %s cannot be checked by JSON Schema; the description says it, and extension-adapter checks it", strings.Join(keys, ", "))
		}
	}

	// Kubernetes fills in defaults before it checks required fields, so a field with a default may
	// be left out even when it is required.
	required := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	if list := get(in, "required"); list != nil {
		for _, item := range list.Content {
			// Kubernetes rejects a CRD whose required list holds a value that is not text, such as
			// an unquoted y, which it reads as the boolean true.
			if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
				return nil, fmt.Errorf("%s: %s: required lists %s (line %d), which is not text, so Kubernetes rejects the schema; put the field name in quotes", c.where, at.path, describeValue(item), item.Line)
			}
		}
	}
	if list := get(in, "required"); list != nil {
		for _, item := range list.Content {
			if get(get(get(in, "properties"), item.Value), "default") == nil {
				written := str(item.Value)
				c.record(written, sourcemap.Place{Value: item, Item: true})
				required.Content = append(required.Content, written)
			}
		}
	}
	c.record(required, pair(in, "required"))

	var mapping *yaml.Node
	if properties := get(in, "properties"); properties != nil && properties.Kind == yaml.MappingNode {
		mapping = &yaml.Node{Kind: yaml.MappingNode}
		c.record(mapping, pair(in, "properties"))
		for i := 0; i+1 < len(properties.Content); i += 2 {
			name := properties.Content[i].Value
			child := place{
				path: at.path + "." + name, fallback: fmt.Sprintf("Value for %s.%s of %s.", at.path, name, c.kind),
				source: sourcemap.Place{Key: properties.Content[i], Value: properties.Content[i+1]}, field: properties.Content[i],
			}
			// A field values path uses . and [] as separators, so it cannot name such a field.
			if at.valuePath != "" && !strings.ContainsAny(name, ".[]") {
				child.valuePath = at.valuePath + "." + name
			}
			converted, err := c.convert(properties.Content[i+1], child)
			if err != nil {
				return nil, err
			}
			// The key of the property points to the key alone, for the name of an interface field.
			written := str(name)
			c.record(written, sourcemap.Place{Value: properties.Content[i]})
			mapping.Content = append(mapping.Content, written, c.node(converted, child.source))
		}
	}
	if embedded {
		// Kubernetes accepts apiVersion, kind and metadata in an embedded object even when the
		// schema does not list them, and it needs apiVersion and kind.
		embeddedPlace := pair(in, "x-kubernetes-embedded-resource")
		if mapping == nil {
			mapping = &yaml.Node{Kind: yaml.MappingNode}
			c.record(mapping, embeddedPlace)
		}
		var added []*yaml.Node
		for _, item := range []struct{ name, kind, description string }{
			{"apiVersion", "string", "API version of the object, such as v1 or apps/v1."},
			{"kind", "string", "Kind of the object, such as ConfigMap."},
			{"metadata", "object", "Metadata of the object, such as its name and labels."},
		} {
			if get(mapping, item.name) != nil {
				continue
			}
			property := schema{"type": str(item.kind), "description": str(item.description)}
			if item.kind == "string" {
				property["minLength"] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"}
			}
			written := property.node()
			c.record(written, embeddedPlace)
			added = append(added, str(item.name), written)
		}
		mapping.Content = append(added, mapping.Content...)
		for _, name := range []string{"apiVersion", "kind"} {
			if !slices.Contains(stringList(required), name) && get(get(get(in, "properties"), name), "default") == nil {
				written := str(name)
				c.record(written, embeddedPlace)
				required.Content = append(required.Content, written)
			}
		}
		c.record(required, embeddedPlace)
		notes = append(notes, "The value is a whole Kubernetes object: it must have apiVersion and kind, and it may have metadata.")
		noteSources = append(noteSources, embeddedPlace)
	}
	if len(required.Content) > 0 {
		out["required"] = required
	}
	if mapping != nil {
		out["properties"] = mapping
	}
	switch additional := get(in, "additionalProperties"); {
	case additional != nil && additional.Kind == yaml.ScalarNode:
		out["additionalProperties"] = clone(additional)
		c.record(out["additionalProperties"], pair(in, "additionalProperties"))
	case additional != nil:
		next := place{path: at.path + ".*", element: true, source: pair(in, "additionalProperties"), field: at.field}
		converted, err := c.convert(additional, next)
		if err != nil {
			return nil, err
		}
		out["additionalProperties"] = c.node(converted, next.source)
	case kubernetesType == "object" && !preserve:
		// Kubernetes drops or rejects fields that the schema does not list.
		out["additionalProperties"] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"}
		c.record(out["additionalProperties"], pair(in, "type"))
	}
	if items := get(in, "items"); items != nil {
		next := place{path: at.path + "[]", element: true, source: pair(in, "items"), field: at.field}
		if at.valuePath != "" {
			next.valuePath = at.valuePath + "[]"
		}
		converted, err := c.convert(items, next)
		if err != nil {
			return nil, err
		}
		out["items"] = c.node(converted, next.source)
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		list := get(in, keyword)
		if list == nil {
			continue
		}
		sequence := &yaml.Node{Kind: yaml.SequenceNode}
		c.record(sequence, pair(in, keyword))
		for _, item := range list.Content {
			next := place{path: at.path, source: sourcemap.Place{Value: item, Item: true}}
			converted, err := c.convert(item, next)
			if err != nil {
				return nil, err
			}
			sequence.Content = append(sequence.Content, c.node(converted, next.source))
		}
		out[keyword] = sequence
	}
	if not := get(in, "not"); not != nil {
		next := place{path: at.path, source: pair(in, "not")}
		converted, err := c.convert(not, next)
		if err != nil {
			return nil, err
		}
		out["not"] = c.node(converted, next.source)
	}

	if rules := get(in, "x-kubernetes-validations"); rules != nil {
		for _, rule := range rules.Content {
			text, message := scalar(rule, "rule"), scalar(rule, "message")
			if message != "" {
				notes = append(notes, fmt.Sprintf("The platform also checks this rule: %s (rule: %s).", strings.TrimSuffix(message, "."), text))
			} else {
				notes = append(notes, fmt.Sprintf("The platform also checks this rule: %s.", text))
			}
			noteSources = append(noteSources, sourcemap.Place{Value: rule, Item: true})
			optional, _ := boolValue(rule, "optionalOldSelf")
			c.warn(at.path, "x-kubernetes-validations rule %q %s", text, ruleNote(text, optional))
		}
	}
	// A list item or a map value cannot be left out on its own, so its default gets no sentence.
	if value := get(in, "default"); value != nil && !at.element {
		notes = append(notes, "If left out, the platform uses "+describeValue(value)+".")
		noteSources = append(noteSources, pair(in, "default"))
	}

	description := strings.TrimSpace(scalar(in, "description"))
	descriptionSources := []sourcemap.Place{pair(in, "description")}
	if description == "" {
		description = at.fallback
		// The fallback names the field, so it points to the key of the field.
		descriptionSources = []sourcemap.Place{{Value: at.source.Key}}
	}
	parts := []string{}
	for _, part := range append(append([]string{description}, notes...), extra...) {
		if part != "" {
			parts = append(parts, part)
		}
	}
	// End each part as a sentence, so that the added sentences do not run into the description.
	for i := 0; i < len(parts)-1; i++ {
		if !strings.HasSuffix(parts[i], ".") && !strings.HasSuffix(parts[i], "!") && !strings.HasSuffix(parts[i], "?") {
			parts[i] += "."
		}
	}
	if len(parts) > 0 {
		out["description"] = str(strings.Join(parts, " "))
		c.record(out["description"], append(append(descriptionSources, noteSources...), at.notes...)...)
	}
	return out, nil
}

// ruleNote says who checks a CEL rule. JSON Schema cannot express it, so rc does not check it.
// extension-adapter checks it with the code of the Kubernetes API server, but not a rule that
// compares with the old value (oldSelf), which Kubernetes checks only when a resource changes.
//
// With optionalOldSelf: true, Kubernetes checks such a rule when a resource is created too, so
// extension-adapter checks it. A build that does not run CEL rules (the build tag slim) says so.
func ruleNote(rule string, optionalOldSelf bool) string {
	checks := "extension-adapter checks it"
	if !kube.Runs(kube.CheckCEL) {
		checks = "the normal build of extension-adapter checks it, but this build does not run CEL rules"
	}
	switch {
	case strings.Contains(rule, "oldSelf") && optionalOldSelf:
		return "cannot be checked by JSON Schema, so rc does not check it; the description says it. It uses oldSelf with optionalOldSelf: true, so Kubernetes also checks it when the resource is created, and " + checks
	case strings.Contains(rule, "oldSelf"):
		return "cannot be checked by JSON Schema, so rc does not check it; the description says it. It uses oldSelf, so Kubernetes checks it only when the resource changes, and extension-adapter does not check it"
	}
	return "cannot be checked by JSON Schema, so rc does not check it; the description says it, and " + checks
}

// matchesType is true when an enum value has one of the JSON Schema types.
func matchesType(item *yaml.Node, types []string) bool {
	for _, kind := range types {
		switch {
		case kind == "object" && item.Kind == yaml.MappingNode,
			kind == "array" && item.Kind == yaml.SequenceNode,
			kind == "string" && item.Kind == yaml.ScalarNode && item.Tag == "!!str",
			kind == "boolean" && item.Kind == yaml.ScalarNode && item.Tag == "!!bool",
			kind == "integer" && item.Kind == yaml.ScalarNode && item.Tag == "!!int",
			kind == "number" && item.Kind == yaml.ScalarNode && (item.Tag == "!!int" || item.Tag == "!!float"):
			return true
		}
	}
	return false
}

// node writes the schema out with its keywords in schemaOrder.
func (s schema) node() *yaml.Node {
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	for _, key := range schemaOrder {
		if value, ok := s[key]; ok {
			mapping.Content = append(mapping.Content, str(key), value)
		}
	}
	return mapping
}

func (s schema) description() string {
	if value := s["description"]; value != nil {
		return value.Value
	}
	return ""
}

// describeValue writes a default value for a sentence in a description.
func describeValue(value *yaml.Node) string {
	if value.Kind == yaml.ScalarNode {
		if value.Tag == "!!str" && value.Value == "" {
			return "an empty string"
		}
		return value.Value
	}
	var decoded any
	if err := value.Decode(&decoded); err != nil {
		return value.Value
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return value.Value
	}
	return string(data)
}

func stringList(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	var values []string
	for _, item := range node.Content {
		values = append(values, item.Value)
	}
	return values
}

// joinWords writes a list as "a", "a and b" or "a, b and c".
func joinWords(words []string) string {
	if len(words) <= 1 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// clone copies a node and its children, without comments or styles, so the output does not depend
// on how the input was written. It keeps the line and column, so errors can point to the input;
// the YAML encoder does not use them.
func clone(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		return clone(node.Alias)
	}
	copied := &yaml.Node{Kind: node.Kind, Tag: node.ShortTag(), Value: node.Value, Line: node.Line, Column: node.Column}
	if copied.Kind == yaml.ScalarNode && copied.Tag == "!!str" {
		quoteYAML11Word(copied)
	}
	for _, child := range node.Content {
		copied.Content = append(copied.Content, clone(child))
	}
	return copied
}

// str is a string scalar. A string with line breaks is written as a literal block.
func str(value string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
	if strings.Contains(value, "\n") {
		node.Style = yaml.LiteralStyle
	}
	quoteYAML11Word(node)
	return node
}

// quoteYAML11Word quotes a string such as on, no or 1:20, which YAML 1.1 readers would take for a
// boolean or a base 60 number.
func quoteYAML11Word(node *yaml.Node) {
	if _, ok := yaml11Bools[node.Value]; ok || node.Value == "~" || strings.EqualFold(node.Value, "null") || yaml11Base60.MatchString(node.Value) {
		node.Style = yaml.DoubleQuotedStyle
	}
}

// yaml11Base60 is a YAML 1.1 base 60 number, such as 1:20 (80) or 1:30.5.
var yaml11Base60 = regexp.MustCompile(`^[-+]?[0-9][0-9_]*(:[0-5]?[0-9])+(\.[0-9_]*)?$`)

func flowStrings(values ...string) *yaml.Node {
	sequence := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, value := range values {
		sequence.Content = append(sequence.Content, str(value))
	}
	return sequence
}
