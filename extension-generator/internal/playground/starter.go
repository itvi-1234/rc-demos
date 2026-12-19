package playground

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
)

// The names in a starter Profile.
const (
	starterProfileName = "example"
	starterWorkloadURI = "https://example.com/workloads/example"
)

// StarterProfile writes a small Profile for the extension whose definition is at definitionPath in
// files. It has one Condition of the extension's kind and the interface type interfaceType, or
// the first interface type when interfaceType is empty or not one of them. When the kind has more
// interface types, a comment at the top lists the others. Each required
// field gets a value that the extension schema accepts: its const, its default, the first enum
// value, or a placeholder of its type that meets its pattern, format, length and bounds.
//
// The optional fields under interface follow as comments, each with a value and a short hint, such
// as "# size: medium  # one of small, medium, large; the platform's default is small". The value
// is not the platform's default, because a Condition should leave a default out, and the Profile
// with that one line uncommented must pass Adapt. A field without such a value is left out.
func StarterProfile(files map[string]string, definitionPath, interfaceType string) (string, error) {
	read, err := readDefinition(files, definitionPath)
	if err != nil {
		return "", err
	}
	adapterPath := path.Join(path.Dir(definitionPath), generate.AdapterFile)
	var adapter struct {
		Kind     string `yaml:"kind"`
		Resource struct {
			Group    string   `yaml:"group"`
			Kind     string   `yaml:"kind"`
			Scope    string   `yaml:"scope"`
			Versions []string `yaml:"versions"`
		} `yaml:"resource"`
		Renames []struct {
			InterfaceField string   `yaml:"interfaceField"`
			SpecField      string   `yaml:"specField"`
			Versions       []string `yaml:"versions"`
		} `yaml:"renames"`
	}
	if err := yaml.Unmarshal([]byte(files[adapterPath]), &adapter); err != nil {
		return "", fmt.Errorf("%s: %w", adapterPath, err)
	}
	types := read.interfaceTypes(adapter.Kind)
	if len(types) == 0 {
		return "", fmt.Errorf("%s has no interface type for kind %s", definitionPath, adapter.Kind)
	}
	// Put the chosen type first, so that types[0] is the type of the Condition and the rest are
	// the others.
	if index := slices.Index(types, interfaceType); index > 0 {
		types = slices.Concat([]string{interfaceType}, types[:index], types[index+1:])
	}
	var schema *yaml.Node
	for i := range read.Spec.Schemas {
		item := &read.Spec.Schemas[i]
		if item.AppliesToKind == adapter.Kind && item.AppliesToInterfaceType == types[0] {
			schema = &item.Schema
			break
		}
	}
	if schema == nil {
		return "", fmt.Errorf("%s has no schema for kind %s and interface type %s", definitionPath, adapter.Kind, types[0])
	}
	condition := sample(schema, "", 0)
	if condition.Kind != yaml.MappingNode {
		return "", errors.New("the schema of a Condition is not an object")
	}
	// Name the Condition after the resource kind, so the resource is called example-<kind>.
	name := strings.ToLower(adapter.Resource.Kind)
	if name == "" {
		name = "condition"
	}
	condition.Content = append([]*yaml.Node{text("name"), text(name)}, condition.Content...)
	document := mapping(
		"apiVersion", text("runtimeconditions.io/v1alpha1"),
		"kind", text("RuntimeConditionsProfile"),
		"metadata", mapping("name", text(starterProfileName)),
		"workload", mapping("uri", text(starterWorkloadURI)),
		"extensions", &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{text(read.Metadata.ID)}},
		"conditions", &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{condition}},
	)
	document.HeadComment = fmt.Sprintf("A starter Profile with one Condition of kind %s, interface type %s.\n"+
		"It has only the required fields. Add or change fields under interface.", adapter.Kind, types[0])

	// The spec field of each interface field, for its default.
	specFields := map[string]string{}
	for _, rename := range adapter.Renames {
		if slices.Contains(rename.Versions, types[0]) {
			specFields[rename.InterfaceField] = rename.SpecField
		}
	}
	specField := func(name string) string {
		if renamed, ok := specFields[name]; ok {
			return renamed
		}
		return name
	}
	schemaPath := path.Join(path.Dir(definitionPath), generate.KubernetesSchemaFile)
	defaults, err := specDefaults(files, schemaPath, types[0])
	if err != nil {
		return "", err
	}
	unchecked, err := uncheckedFields(files, schemaPath, kube.API{Group: adapter.Resource.Group, Kind: adapter.Resource.Kind, Scope: adapter.Resource.Scope}, types[0])
	if err != nil {
		return "", err
	}
	catalog, err := loadCatalog(files)
	if err != nil {
		return "", err
	}
	accepts := func(document *yaml.Node) bool {
		data, err := encode(document)
		if err != nil {
			return false
		}
		_, err = adapt.Adapt("starter", data, catalog, adapt.Options{})
		return err == nil
	}
	iface := get(condition, "interface")
	hints, more := optionalHints(document, iface, get(get(schema, "properties"), "interface"), func(name string) (any, bool) {
		value, ok := defaults[specField(name)]
		return value, ok
	}, func(name string) bool {
		return unchecked[specField(name)]
	}, accepts)
	if len(hints) > 0 {
		document.HeadComment = fmt.Sprintf("A starter Profile with one Condition of kind %s, interface type %s.\n"+
			"It has only the required fields. The optional fields are comments under interface:\n"+
			"remove the \"# \" at the start of a line to add that field.", adapter.Kind, types[0])
	}
	if len(types) > 1 {
		document.HeadComment += fmt.Sprintf("\nOther interface types of this kind: %s. To use one, change type; each type has its own fields.", strings.Join(types[1:], ", "))
	}
	data, err := encode(document)
	if err != nil {
		return "", err
	}
	return insertHints(string(data), hints, more), nil
}

// encode writes a YAML document with an indent of two spaces.
func encode(document *yaml.Node) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// maxHints is the most optional fields that a starter Profile shows, to keep it short.
const maxHints = 8

// Lines of the starter Profile around the optional fields.
const (
	hintsHeader = "# Optional fields:"
	hintsMore   = "# ... and %d more optional %s; the extension lists them all."
)

// specDefaults reads the defaults of the fields under spec of one version from the Kubernetes
// schemas of an extension.
func specDefaults(files map[string]string, schemaPath, version string) (map[string]any, error) {
	_, versions, err := generate.KubernetesAPI([]byte(files[schemaPath]))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", schemaPath, err)
	}
	defaults := map[string]any{}
	for _, item := range versions {
		if item.Name != version {
			continue
		}
		var schema struct {
			Properties struct {
				Spec struct {
					Properties map[string]map[string]any `json:"properties"`
				} `json:"spec"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(item.Schema, &schema); err != nil {
			return nil, fmt.Errorf("%s: version %s: %w", schemaPath, version, err)
		}
		for name, property := range schema.Properties.Spec.Properties {
			if value, ok := property["default"]; ok && value != nil {
				defaults[name] = value
			}
		}
	}
	return defaults, nil
}

// uncheckedFields returns the fields directly under spec of one version that have a CEL rule
// (x-kubernetes-validations) on them or inside them that this build does not run. Adapt cannot
// tell whether a value of such a field passes its rules, so the starter Profile shows no hint for
// it. The build for web browsers (the build tag slim) runs no CEL rules.
func uncheckedFields(files map[string]string, schemaPath string, api kube.API, version string) (map[string]bool, error) {
	// The normal build runs every CEL rule, so it skips reading the schemas again.
	if kube.Runs(kube.CheckCEL) {
		return nil, nil
	}
	_, versions, err := generate.KubernetesAPI([]byte(files[schemaPath]))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", schemaPath, err)
	}
	api.Versions = versions
	validator, err := kube.New(api)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", schemaPath, err)
	}
	fields := map[string]bool{}
	for _, rule := range validator.UncheckedRules(version) {
		// A path such as spec.retention, spec.ports[*].name or spec.settings.size names the field
		// retention, ports or settings. A rule on spec itself compares fields; it names none.
		rest, ok := strings.CutPrefix(rule.Path, "spec.")
		if !ok {
			continue
		}
		if end := strings.IndexAny(rest, ".["); end >= 0 {
			rest = rest[:end]
		}
		fields[rest] = true
	}
	return fields, nil
}

// optionalHints returns a commented-out line for each optional field of the interface schema,
// up to maxHints, and the number of optional fields left out. iface is the interface of the
// Condition in document; unchecked says whether a field has CEL rules that this build does not
// run; accepts says whether Adapt accepts document.
func optionalHints(document, iface, schema *yaml.Node, defaultOf func(string) (any, bool), unchecked func(string) bool, accepts func(*yaml.Node) bool) ([]string, int) {
	properties := get(schema, "properties")
	if iface == nil || properties == nil || properties.Kind != yaml.MappingNode {
		return nil, 0
	}
	var hints []string
	more := 0
	for i := 0; i+1 < len(properties.Content); i += 2 {
		name, property := properties.Content[i].Value, properties.Content[i+1]
		if name == "type" || get(iface, name) != nil {
			continue
		}
		if len(hints) == maxHints || unchecked(name) {
			more++
			continue
		}
		defaultValue, hasDefault := defaultOf(name)
		line := ""
		for _, value := range fieldValues(property, name) {
			written, ok := inline(value)
			if !ok || (hasDefault && sameValue(value, defaultValue)) {
				continue
			}
			key, ok := inline(text(name))
			if !ok {
				break
			}
			iface.Content = append(iface.Content, text(name), value)
			accepted := accepts(document)
			iface.Content = iface.Content[:len(iface.Content)-2]
			if accepted {
				line = "# " + key + ": " + written + "  # " + fieldHint(property, defaultValue, hasDefault)
				break
			}
		}
		if line == "" {
			more++
			continue
		}
		hints = append(hints, line)
	}
	return hints, more
}

// fieldValues returns values to try for an optional field, in order. A list or a group of fields
// gets one item first, so that the hint shows what goes in it.
func fieldValues(schema *yaml.Node, name string) []*yaml.Node {
	var values []*yaml.Node
	if fuller := withOneItem(schema); fuller != nil {
		values = append(values, sample(fuller, name, 0))
	}
	for index := range 4 {
		values = append(values, sample(schema, name, index))
	}
	if schemaType(schema) == "boolean" {
		values = append(values, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"})
	}
	return values
}

// withOneItem returns a copy of the schema of a list or an object that asks for at least one item
// or field, or nil when the schema already asks for one or is of another type.
func withOneItem(schema *yaml.Node) *yaml.Node {
	keyword := ""
	switch schemaType(schema) {
	case "array":
		keyword = "minItems"
	case "object":
		if required := get(schema, "required"); required != nil && len(required.Content) > 0 {
			return nil
		}
		keyword = "minProperties"
	default:
		return nil
	}
	if count, err := strconv.Atoi(scalar(schema, keyword)); err == nil && count > 0 {
		return nil
	}
	fuller := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(schema.Content); i += 2 {
		if schema.Content[i].Value != keyword {
			fuller.Content = append(fuller.Content, schema.Content[i], schema.Content[i+1])
		}
	}
	fuller.Content = append(fuller.Content, text(keyword), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"})
	return fuller
}

// inline writes a value on one line, in YAML flow style.
func inline(value *yaml.Node) (string, bool) {
	data, err := yaml.Marshal(flow(value))
	if err != nil {
		return "", false
	}
	written := strings.TrimSuffix(string(data), "\n")
	return written, written != "" && !strings.Contains(written, "\n")
}

// flow returns a copy of a value in flow style, without comments.
func flow(value *yaml.Node) *yaml.Node {
	out := &yaml.Node{Kind: value.Kind, Tag: value.Tag, Value: value.Value, Style: value.Style &^ (yaml.LiteralStyle | yaml.FoldedStyle)}
	if value.Kind == yaml.MappingNode || value.Kind == yaml.SequenceNode {
		out.Style = yaml.FlowStyle
	}
	for _, item := range value.Content {
		out.Content = append(out.Content, flow(item))
	}
	return out
}

// sameValue reports whether a YAML value and a JSON value are the same, such as 1 and 1.0.
func sameValue(value *yaml.Node, other any) bool {
	var decoded any
	if err := value.Decode(&decoded); err != nil {
		return false
	}
	left, leftErr := json.Marshal(decoded)
	right, rightErr := json.Marshal(other)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// fieldHint says in a few words which values a field takes, and its default.
func fieldHint(schema *yaml.Node, defaultValue any, hasDefault bool) string {
	hint := ""
	if enum := get(schema, "enum"); enum != nil && enum.Kind == yaml.SequenceNode && len(enum.Content) > 0 {
		var values []string
		for i, item := range enum.Content {
			if i == 6 {
				values = append(values, "...")
				break
			}
			written, _ := inline(item)
			values = append(values, written)
		}
		hint = "one of " + strings.Join(values, ", ")
	} else {
		// A field can take more than one type, such as a number or a percent as text.
		var words []string
		for _, name := range schemaTypes(schema) {
			word := ""
			switch name {
			case "integer":
				word = "a whole number"
			case "number":
				word = "a number"
			case "boolean":
				word = "true or false"
			case "array":
				word = "a list"
			case "object":
				word = "a group of fields"
			default:
				word = "text"
				if format := scalar(schema, "format"); format != "" {
					word = "text in the format " + format
				}
			}
			if !slices.Contains(words, word) {
				words = append(words, word)
			}
		}
		hint = strings.Join(words, " or ")
	}
	if hasDefault {
		written, err := json.Marshal(defaultValue)
		switch {
		case err == nil && len(written) <= 40:
			// JSON is also YAML; show text without quotes when that is the same text.
			shown := string(written)
			if text, ok := defaultValue.(string); ok && text != "" && !strings.ContainsAny(text, " #:,'\"{}[]") {
				shown = text
			}
			hint += "; the platform's default is " + shown
		default:
			hint += "; the platform has a default"
		}
	}
	return hint
}

// insertHints adds the lines of the optional fields at the end of interface, in the YAML that
// StarterProfile writes: the keys of the Condition are indented by four spaces, and the fields
// under interface by six.
func insertHints(profile string, hints []string, more int) string {
	if len(hints) == 0 {
		return profile
	}
	lines := strings.Split(strings.TrimSuffix(profile, "\n"), "\n")
	start := slices.Index(lines, "    interface:")
	if start < 0 {
		return profile
	}
	end := start + 1
	for end < len(lines) && (strings.HasPrefix(lines[end], "      ") || strings.TrimSpace(lines[end]) == "") {
		end++
	}
	added := []string{"      " + hintsHeader}
	for _, hint := range hints {
		added = append(added, "      "+hint)
	}
	if more > 0 {
		fields := "fields"
		if more == 1 {
			fields = "field"
		}
		added = append(added, "      "+fmt.Sprintf(hintsMore, more, fields))
	}
	lines = slices.Insert(lines, end, added...)
	return strings.Join(lines, "\n") + "\n"
}

// sample returns a value that a JSON Schema accepts. name is the field name, used for a few
// placeholders such as apiVersion and kind. index is the place of the value in a list: values
// with another index differ where the schema allows it, so that a list can have unique items.
// It needs no depth limit: the schema is a tree that extension-generator has already read.
func sample(schema *yaml.Node, name string, index int) *yaml.Node {
	if schema == nil || schema.Kind != yaml.MappingNode {
		return text(placeholder(name))
	}
	if value := get(schema, "const"); value != nil {
		return value
	}
	if value := get(schema, "default"); value != nil {
		return value
	}
	if enum := get(schema, "enum"); enum != nil && enum.Kind == yaml.SequenceNode {
		var values []*yaml.Node
		for _, item := range enum.Content {
			if item.ShortTag() != "!!null" {
				values = append(values, item)
			}
		}
		// Take the next enum value for each index, and start again when they run out.
		if len(values) > 0 {
			return values[index%len(values)]
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if list := get(schema, key); list != nil && list.Kind == yaml.SequenceNode && len(list.Content) > 0 {
			return sample(list.Content[0], name, index)
		}
	}
	switch schemaType(schema) {
	case "object":
		return sampleObject(schema, index)
	case "array":
		return sampleArray(schema, name, index)
	case "integer":
		return number(sampleNumber(schema, true, index))
	case "number":
		return number(sampleNumber(schema, false, index))
	case "boolean":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}
	case "null":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	}
	return text(sampleString(schema, name, index))
}

// number writes a whole number without a fraction, so YAML shows it as 1 and not as !!float 1.
func number(value float64) *yaml.Node {
	tag := "!!float"
	if value == math.Trunc(value) {
		tag = "!!int"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: strconv.FormatFloat(value, 'f', -1, 64)}
}

// schemaTypes returns the types of a schema that are not null, or the one type that schemaType
// returns when there are none.
func schemaTypes(schema *yaml.Node) []string {
	var types []string
	if value := get(schema, "type"); value != nil && value.Kind == yaml.SequenceNode {
		for _, item := range value.Content {
			if item.Value != "null" {
				types = append(types, item.Value)
			}
		}
	}
	if len(types) == 0 {
		types = []string{schemaType(schema)}
	}
	return types
}

// schemaType returns the first type of a schema that is not null. A schema without a type is an
// object when it has properties, an array when it has items, and a string otherwise.
func schemaType(schema *yaml.Node) string {
	value := get(schema, "type")
	switch {
	case value != nil && value.Kind == yaml.ScalarNode:
		return value.Value
	case value != nil && value.Kind == yaml.SequenceNode:
		for _, item := range value.Content {
			if item.Value != "null" {
				return item.Value
			}
		}
		return "null"
	case get(schema, "properties") != nil:
		return "object"
	case get(schema, "items") != nil:
		return "array"
	}
	return "string"
}

// sampleObject fills in the required properties, in the order of properties, and more properties
// when minProperties asks for them: first other properties, then keys key1, key2 and so on with
// values of additionalProperties. Every value gets the index of the object, so that the objects
// of a list differ, also in their map keys (x-kubernetes-list-map-keys).
func sampleObject(schema *yaml.Node, index int) *yaml.Node {
	properties := get(schema, "properties")
	additional := get(schema, "additionalProperties")
	if additional != nil && additional.Kind != yaml.MappingNode {
		additional = nil
	}
	required := map[string]bool{}
	var order []string
	if list := get(schema, "required"); list != nil {
		for _, item := range list.Content {
			required[item.Value] = true
		}
	}
	if properties != nil {
		for i := 0; i+1 < len(properties.Content); i += 2 {
			if name := properties.Content[i].Value; required[name] {
				order = append(order, name)
			}
		}
	}
	if list := get(schema, "required"); list != nil {
		for _, item := range list.Content {
			if get(properties, item.Value) == nil {
				order = append(order, item.Value)
			}
		}
	}
	if minimum, err := strconv.Atoi(scalar(schema, "minProperties")); err == nil {
		if properties != nil {
			for i := 0; i+1 < len(properties.Content) && len(order) < minimum; i += 2 {
				if name := properties.Content[i].Value; !required[name] {
					order = append(order, name)
				}
			}
		}
		for key := 1; additional != nil && len(order) < minimum; key++ {
			if name := "key" + strconv.Itoa(key); get(properties, name) == nil && !slices.Contains(order, name) {
				order = append(order, name)
			}
		}
	}
	object := &yaml.Node{Kind: yaml.MappingNode}
	for _, name := range order {
		property := get(properties, name)
		if property == nil {
			property = additional
		}
		object.Content = append(object.Content, text(name), sample(property, name, index))
	}
	return object
}

// sampleArray makes as many items as minItems asks for. Each item gets its own index, so items
// differ where their schema allows it.
func sampleArray(schema *yaml.Node, name string, index int) *yaml.Node {
	list := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	count, _ := strconv.Atoi(scalar(schema, "minItems"))
	items := get(schema, "items")
	for i := 0; i < count; i++ {
		// Add the index of the list, so that the lists in a list differ too.
		list.Content = append(list.Content, sample(items, name, index+i))
	}
	if len(list.Content) > 0 && list.Content[0].Kind != yaml.ScalarNode {
		list.Style = 0
	}
	return list
}

// sampleNumber returns 1 plus index, or the nearest value inside the bounds, as a multiple of
// multipleOf.
func sampleNumber(schema *yaml.Node, integer bool, index int) float64 {
	step := 1.0
	if !integer {
		step = 0.5
	}
	value := 1.0 + float64(index)
	low, lowErr := strconv.ParseFloat(scalar(schema, "minimum"), 64)
	if lowErr == nil && value < low {
		value = low
	}
	if low, err := strconv.ParseFloat(scalar(schema, "exclusiveMinimum"), 64); err == nil && value <= low {
		value = low + step
	}
	high, highErr := strconv.ParseFloat(scalar(schema, "maximum"), 64)
	if highErr == nil && value > high {
		value = high
	}
	if high, err := strconv.ParseFloat(scalar(schema, "exclusiveMaximum"), 64); err == nil && value >= high {
		value = high - step
	}
	if multiple, err := strconv.ParseFloat(scalar(schema, "multipleOf"), 64); err == nil && multiple > 0 {
		value = math.Ceil(value/multiple) * multiple
		// Kubernetes reads a whole number as an integer and then checks multipleOf with the
		// factor cut to an integer, so 1 fails multipleOf 0.25. Take the next multiple instead.
		if !integer && multiple != math.Trunc(multiple) && value == math.Trunc(value) {
			if highErr != nil || value+multiple <= high {
				value += multiple
			} else if lowErr != nil || value-multiple >= low {
				value -= multiple
			}
		}
	}
	if integer {
		value = math.Ceil(value)
	}
	return value
}

// formatSamples are values for the JSON Schema and Kubernetes formats, by the format name without
// dashes, as Kubernetes compares format names: date-time and datetime are the same format.
var formatSamples = map[string]string{
	"datetime":     "2026-01-01T00:00:00Z",
	"date":         "2026-01-01",
	"time":         "00:00:00Z",
	"duration":     "1h",
	"email":        "user@example.com",
	"hostname":     "example.com",
	"ipv4":         "192.0.2.1",
	"ipv6":         "2001:db8::1",
	"cidr":         "192.0.2.0/24",
	"uri":          "https://example.com",
	"url":          "https://example.com",
	"uuid":         "00000000-0000-4000-8000-000000000000",
	"uuid3":        "00000000-0000-3000-8000-000000000000",
	"uuid4":        "00000000-0000-4000-8000-000000000000",
	"uuid5":        "00000000-0000-5000-8000-000000000000",
	"byte":         "ZXhhbXBsZQ==",
	"password":     "example",
	"bsonobjectid": "507f1f77bcf86cd799439011",
	"mac":          "01:23:45:67:89:ab",
	"isbn":         "0321751043",
	"isbn10":       "0321751043",
	"isbn13":       "978-0321751041",
	"creditcard":   "4111111111111111",
	"ssn":          "123-45-6789",
	"hexcolor":     "#ffffff",
	"rgbcolor":     "rgb(0,0,0)",
	"k8sshortname": "example",
	"k8slongname":  "example.com",
}

// sampleString returns a placeholder that meets the format, pattern and lengths of a schema.
// With an index above 0, a placeholder without a format gets a suffix, such as example2, when
// the pattern and lengths still hold.
func sampleString(schema *yaml.Node, name string, index int) string {
	value := placeholder(name)
	format, hasFormat := formatSamples[strings.ReplaceAll(scalar(schema, "format"), "-", "")]
	if hasFormat {
		value = format
	}
	var compiled *regexp.Regexp
	if pattern := scalar(schema, "pattern"); pattern != "" {
		compiled, _ = regexp.Compile(pattern)
		if compiled != nil && !compiled.MatchString(value) {
			if matching, ok := fromPattern(pattern); ok && compiled.MatchString(matching) {
				value = matching
			}
		}
	}
	minimum, minErr := strconv.Atoi(scalar(schema, "minLength"))
	maximum, maxErr := strconv.Atoi(scalar(schema, "maxLength"))
	fits := func(candidate string) bool {
		length := utf8.RuneCountInString(candidate)
		return (minErr != nil || length >= minimum) && (maxErr != nil || length <= maximum) &&
			(compiled == nil || compiled.MatchString(candidate))
	}
	// Pad with x, or else with the last character, which keeps a pattern such as ^[0-9]+$.
	// Cut to maxLength. Take the first try that fits, or else the first try.
	runes := []rune(value)
	fillers := []rune{'x'}
	if len(runes) > 0 {
		fillers = append(fillers, runes[len(runes)-1])
	}
	var tries []string
	for _, filler := range fillers {
		try := slices.Clone(runes)
		for minErr == nil && len(try) < minimum {
			try = append(try, filler)
		}
		if maxErr == nil && maximum >= 0 && len(try) > maximum {
			try = try[:maximum]
		}
		tries = append(tries, string(try))
	}
	value = tries[0]
	for _, try := range tries {
		if fits(try) {
			value = try
			break
		}
	}
	if index == 0 || hasFormat {
		return value
	}
	// Add a number or a letter, and cut the text before it to keep maxLength.
	for _, suffix := range []string{strconv.Itoa(index + 1), string(rune('a' + index%26))} {
		base := []rune(value)
		if maxErr == nil && len(base)+len(suffix) > maximum {
			if maximum <= len(suffix) {
				continue
			}
			base = base[:maximum-len(suffix)]
		}
		if candidate := string(base) + suffix; fits(candidate) {
			return candidate
		}
	}
	// Take another branch of the pattern, such as prod for ^(dev|prod)$.
	if compiled != nil {
		if other, ok := fromPatternChoice(compiled.String(), index); ok && fits(other) {
			return other
		}
	}
	return value
}

// placeholder is the text for a field without format or pattern.
func placeholder(name string) string {
	switch name {
	case "apiVersion":
		return "v1"
	case "kind":
		return "ConfigMap"
	}
	return "example"
}

// fromPattern returns a short text that a regular expression matches, or false when the
// expression cannot be read.
func fromPattern(pattern string) (string, bool) {
	return fromPatternChoice(pattern, 0)
}

// fromPatternChoice is fromPattern, but it takes the branch choice (counted from 0, and again from
// the start when there are fewer) of each alternation, such as dev|prod.
func fromPatternChoice(pattern string, choice int) (string, bool) {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", false
	}
	var out strings.Builder
	write(&out, parsed.Simplify(), choice)
	return out.String(), true
}

func write(out *strings.Builder, re *syntax.Regexp, choice int) {
	switch re.Op {
	case syntax.OpLiteral:
		out.WriteString(string(re.Rune))
	case syntax.OpCharClass:
		out.WriteRune(classRune(re.Rune))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		out.WriteRune('a')
	case syntax.OpCapture:
		write(out, re.Sub[0], choice)
	case syntax.OpPlus:
		write(out, re.Sub[0], choice)
	case syntax.OpRepeat:
		for i := 0; i < re.Min; i++ {
			write(out, re.Sub[0], choice)
		}
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			write(out, sub, choice)
		}
	case syntax.OpAlternate:
		write(out, re.Sub[choice%len(re.Sub)], choice)
	}
	// Anchors, empty matches, * and ? add nothing.
}

// classRune picks a letter or digit from a character class if it has one, else its first rune.
func classRune(ranges []rune) rune {
	for _, wanted := range []rune{'a', '0', 'A'} {
		for i := 0; i+1 < len(ranges); i += 2 {
			if ranges[i] <= wanted && wanted <= ranges[i+1] {
				return wanted
			}
		}
	}
	if len(ranges) == 0 {
		return 'a'
	}
	return ranges[0]
}

func text(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func mapping(pairs ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(pairs); i += 2 {
		node.Content = append(node.Content, text(pairs[i].(string)), pairs[i+1].(*yaml.Node))
	}
	return node
}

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

func scalar(node *yaml.Node, key string) string {
	if value := get(node, key); value != nil && value.Kind == yaml.ScalarNode {
		return value.Value
	}
	return ""
}
