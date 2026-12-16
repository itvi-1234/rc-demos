// Package generate turns a Kratix Promise, a Crossplane v2 XRD or a CustomResourceDefinition into
// a Runtime Conditions extension definition.
package generate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
)

// DefinitionFile is the file name of every generated extension definition.
const DefinitionFile = "runtimeconditions.extension.yaml"

// AdapterFile is the file name of the adapter description that goes next to each extension
// definition. extension-adapter reads it to turn a Condition back into the platform resource.
const AdapterFile = "adapter.yaml"

// KubernetesSchemaFile is the file name of the Kubernetes schemas that go next to each extension
// definition. extension-adapter reads it to check a resource as the Kubernetes API server does.
const KubernetesSchemaFile = "kubernetes-schema.yaml"

// Input is one file to read. It may hold several YAML documents.
type Input struct {
	Name string // shown in messages, usually the file path
	Data []byte
}

// Options control the generated extensions.
type Options struct {
	// IDPrefix is the https URL under which the platform publishes its extensions. Required.
	IDPrefix string
	// Kind replaces the derived kind name. Allowed only when the inputs hold one Promise or XRD.
	Kind string
	// Version is the extension version. When empty, a Promise's kratix.io/promise-version label is used.
	Version string
	// Renames give top-level spec fields another name under interface, such as spec.type, which
	// would clash with interface.type.
	Renames []Rename
}

// Rename gives a top-level spec field another name in a Condition.
type Rename struct {
	Field string // the name under spec, such as type
	To    string // the name under interface, such as networkType
}

// fieldName is a name that --rename may give a field.
var fieldName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// ParseRename reads a --rename value: <field>=<new name>.
func ParseRename(value string) (Rename, error) {
	field, to, ok := strings.Cut(value, "=")
	if !ok || field == "" || to == "" {
		return Rename{}, fmt.Errorf("--rename %q must be <field>=<new name>, such as type=networkType", value)
	}
	return Rename{Field: field, To: to}, nil
}

func checkRenames(renames []Rename) error {
	fields, names := map[string]bool{}, map[string]bool{}
	for _, rename := range renames {
		flag := "--rename " + rename.Field + "=" + rename.To
		switch {
		case rename.Field == "" || rename.To == "":
			return fmt.Errorf("--rename %s=%s must be <field>=<new name>, such as type=networkType", rename.Field, rename.To)
		case rename.To == "type":
			return fmt.Errorf("%s: the new name cannot be type, because interface.type holds the API version", flag)
		case !fieldName.MatchString(rename.To):
			return fmt.Errorf("%s: the new name must start with a letter and have only letters, digits, '_' and '-'", flag)
		case rename.Field == rename.To:
			return fmt.Errorf("%s: the new name is the same as the field name", flag)
		case fields[rename.Field]:
			return fmt.Errorf("%s: field %s is renamed twice", flag, rename.Field)
		case names[rename.To]:
			return fmt.Errorf("%s: two fields get the name %s", flag, rename.To)
		}
		fields[rename.Field], names[rename.To] = true, true
	}
	return nil
}

// Extension is one generated extension definition and its adapter description.
type Extension struct {
	Path string // path below the output directory, the same as the id below the prefix
	ID   string
	Kind string
	Data []byte

	AdapterPath string // path of the adapter description below the output directory
	Adapter     []byte

	SchemaPath string // path of the Kubernetes schemas below the output directory
	Schema     []byte

	renamed map[string][]string // spec fields that a rename applied to, and the versions where it did
}

// Files returns every file of the extension by its path below the output directory.
func (e Extension) Files() map[string][]byte {
	return map[string][]byte{e.Path: e.Data, e.AdapterPath: e.Adapter, e.SchemaPath: e.Schema}
}

// Result is what Generate produced.
type Result struct {
	Extensions []Extension
	Warnings   []string
}

// Generate reads every input and returns one extension per Promise or XRD. It writes nothing. Any
// problem with any input is an error, so a run either makes every extension or none.
func Generate(inputs []Input, options Options) (Result, error) {
	prefix, err := checkPrefix(options.IDPrefix)
	if err != nil {
		return Result{}, err
	}
	if options.Version != "" && !semverPattern.MatchString(options.Version) {
		return Result{}, fmt.Errorf("--version %q is not a semantic version such as 0.1.0", options.Version)
	}
	if err := checkRenames(options.Renames); err != nil {
		return Result{}, err
	}
	var sources []source
	var result Result
	for _, input := range inputs {
		found, notes, err := readSources(input.Name, input.Data)
		if err != nil {
			return Result{}, err
		}
		sources = append(sources, found...)
		result.Warnings = append(result.Warnings, notes...)
	}
	if options.Kind != "" && len(sources) != 1 {
		return Result{}, fmt.Errorf("--kind needs exactly one Promise, XRD or CRD in the input, found %d", len(sources))
	}
	renamed := map[string]bool{}
	paths := map[string]string{}
	kinds := map[string]string{}
	for _, found := range sources {
		extension, warnings, err := build(found, prefix, options)
		if err != nil {
			return Result{}, err
		}
		if other, ok := paths[extension.Path]; ok {
			return Result{}, fmt.Errorf("%s and %s both make %s; give them different versions or run the tool once for each", other, found.origin, extension.Path)
		}
		if other, ok := kinds[extension.Kind]; ok {
			return Result{}, fmt.Errorf("%s and %s both define kind %s", other, found.origin, extension.Kind)
		}
		paths[extension.Path], kinds[extension.Kind] = found.origin, found.origin
		for field := range extension.renamed {
			renamed[field] = true
		}
		result.Extensions = append(result.Extensions, extension)
		result.Warnings = append(result.Warnings, warnings...)
	}
	for _, rename := range options.Renames {
		if !renamed[rename.Field] {
			return Result{}, fmt.Errorf("--rename %s=%s: no input has a field %s directly under spec", rename.Field, rename.To, rename.Field)
		}
	}
	return result, nil
}

func checkPrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", fmt.Errorf("--id-prefix is required: the https URL under which the platform publishes its extensions")
	}
	parsed, err := url.Parse(prefix)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return "", fmt.Errorf("--id-prefix %q must be an https URL without a query or fragment, such as https://platform.example.com/extensions", prefix)
	}
	return strings.TrimRight(prefix, "/"), nil
}

func build(found source, prefix string, options Options) (Extension, []string, error) {
	version := options.Version
	if version == "" {
		version = found.version
	}
	if version == "" {
		hint := "set --version"
		if found.from == sourcePromise {
			hint = "add the label kratix.io/promise-version to the Promise or set --version"
		}
		return Extension{}, nil, fmt.Errorf("%s: %s %s has no version for the extension; %s", found.origin, found.from, found.name, hint)
	}
	lowerKind := strings.ToLower(found.kind)
	kindName := found.group + "." + lowerKind
	if options.Kind != "" {
		kindName = options.Kind
	}
	relative := path.Join(found.group, lowerKind, version, DefinitionFile)
	id := prefix + "/" + relative

	g := &builder{source: found, kindName: kindName, renames: options.Renames, renamed: map[string][]string{}}
	spec, err := g.spec()
	if err != nil {
		return Extension{}, nil, err
	}
	// Check the schemas as the Kubernetes API server checks a CustomResourceDefinition, so that
	// the extension never describes an API that Kubernetes would not take. The conversion above
	// runs first, because its messages are easier to read.
	schema, err := kubernetesSchemaData(found, id)
	if err != nil {
		return Extension{}, nil, err
	}
	document := mapping(
		"apiVersion", str("runtimeconditions.io/v1alpha1"),
		"kind", str("RuntimeConditionsExtensionDefinition"),
		"metadata", mapping(
			"id", str(id),
			"version", str(version),
			"description", str(g.metadataDescription()),
		),
		"spec", spec,
	)
	data, err := encode(document)
	if err != nil {
		return Extension{}, nil, err
	}
	adapter, err := adapterData(found, id, kindName, g.renames, g.renamed)
	if err != nil {
		return Extension{}, nil, err
	}
	return Extension{
		Path: relative, ID: id, Kind: kindName, Data: data,
		AdapterPath: path.Join(path.Dir(relative), AdapterFile), Adapter: adapter,
		SchemaPath: path.Join(path.Dir(relative), KubernetesSchemaFile), Schema: schema,
		renamed: g.renamed,
	}, g.warnings, nil
}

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

// KubernetesAPI reads the Kubernetes schemas file that the generator wrote next to an extension.
// It returns the extension id that the file names, and the schema of each version as JSON.
func KubernetesAPI(data []byte) (extension string, versions []kube.Version, err error) {
	var document struct {
		Extension string `yaml:"extension"`
		Versions  []struct {
			Name   string `yaml:"name"`
			Schema any    `yaml:"openAPIV3Schema"`
		} `yaml:"versions"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		return "", nil, err
	}
	for _, version := range document.Versions {
		schema, err := json.Marshal(version.Schema)
		if err != nil {
			return "", nil, fmt.Errorf("version %s: %w", version.Name, err)
		}
		versions = append(versions, kube.Version{Name: version.Name, Schema: schema})
	}
	return document.Extension, versions, nil
}

// kubernetesSchemaData checks the schema of every served version as the Kubernetes API server
// checks a CustomResourceDefinition, and writes the schemas as they are for extension-adapter.
func kubernetesSchemaData(found source, id string) ([]byte, error) {
	versions := &yaml.Node{Kind: yaml.SequenceNode}
	for _, version := range found.versions {
		versions.Content = append(versions.Content, mapping("name", str(version.name), "openAPIV3Schema", clone(version.schema)))
	}
	document := mapping("extension", str(id), "versions", versions)
	document.HeadComment = fmt.Sprintf("Written by extension-generator. extension-adapter reads it.\n"+
		"The openAPIV3Schema of each served version of the %s %s, as Kubernetes reads it.\n"+
		"extension-adapter checks each resource against it, as the Kubernetes API server does.", found.from, found.name)
	data, err := encode(document)
	if err != nil {
		return nil, err
	}
	_, schemas, err := KubernetesAPI(data)
	if err != nil {
		return nil, err
	}
	if _, err := kube.New(kube.API{Group: found.group, Kind: found.kind, Scope: found.scope, Versions: schemas}); err != nil {
		return nil, fmt.Errorf("%s: %s %s: %w", found.origin, found.from, found.name, err)
	}
	return data, nil
}

// Source values in an adapter description.
const (
	AdapterSourcePromise = "kratix-promise"
	AdapterSourceXRD     = "crossplane-xrd"
	AdapterSourceCRD     = "crd"
)

// adapterData writes the adapter description: which platform resource a Condition of kindName
// becomes, and which interface fields have another name under spec.
// A rename applies only in the versions that have the field, so adapter.yaml lists them.
func adapterData(found source, id, kindName string, renames []Rename, renamed map[string][]string) ([]byte, error) {
	from := AdapterSourcePromise
	switch found.from {
	case sourceXRD:
		from = AdapterSourceXRD
	case sourceCRD:
		from = AdapterSourceCRD
	}
	versions := flowStrings()
	for _, version := range found.versions {
		versions.Content = append(versions.Content, str(version.name))
	}
	document := mapping(
		"extension", str(id),
		"kind", str(kindName),
		"source", str(from),
		"resource", mapping(
			"group", str(found.group),
			"kind", str(found.kind),
			"scope", str(found.scope),
			"versions", versions,
		),
	)
	list := &yaml.Node{Kind: yaml.SequenceNode}
	for _, rename := range renames {
		if len(renamed[rename.Field]) == 0 {
			continue
		}
		in := flowStrings()
		for _, version := range renamed[rename.Field] {
			in.Content = append(in.Content, str(version))
		}
		list.Content = append(list.Content, mapping("interfaceField", str(rename.To), "specField", str(rename.Field), "versions", in))
	}
	if len(list.Content) > 0 {
		document.Content = append(document.Content, str("renames"), list)
	}
	document.HeadComment = "Written by extension-generator. extension-adapter reads it."
	return encode(document)
}

// builder makes the spec of one extension.
type builder struct {
	source   source
	kindName string
	renames  []Rename
	renamed  map[string][]string // spec fields that a rename applied to, and the versions where it did
	warnings []string
	required map[string][]string // required interface fields by version
}

// renameOf returns the interface name of a top-level spec field, or "" when it keeps its name.
func (g *builder) renameOf(field string) string {
	for _, rename := range g.renames {
		if rename.Field == field {
			return rename.To
		}
	}
	return ""
}

func (g *builder) what() string {
	return fmt.Sprintf("%s %s", g.source.from, g.source.name)
}

func (g *builder) spec() (*yaml.Node, error) {
	kinds := &yaml.Node{Kind: yaml.SequenceNode}
	interfaceTypes := &yaml.Node{Kind: yaml.SequenceNode}
	interfaceFields := &yaml.Node{Kind: yaml.SequenceNode}
	fieldValues := &yaml.Node{Kind: yaml.SequenceNode}
	schemas := &yaml.Node{Kind: yaml.SequenceNode}
	g.required = map[string][]string{}

	var kindDescription string
	for _, version := range g.source.versions {
		if kindDescription == "" {
			kindDescription = strings.TrimSpace(scalar(version.schema, "description"))
		}
	}
	kinds.Content = append(kinds.Content, mapping("name", str(g.kindName), "description", str(g.kindDescription(kindDescription))))

	for _, version := range g.source.versions {
		c := &converter{kind: g.source.kind, where: fmt.Sprintf("%s, version %s", g.what(), version.name)}
		interfaceSchema, fields, err := g.interfaceSchema(c, version)
		if err != nil {
			return nil, err
		}
		g.warnings = append(g.warnings, c.warnings...)
		interfaceTypes.Content = append(interfaceTypes.Content, mapping(
			"name", str(version.name),
			"targetKind", str(g.kindName),
			"description", str(g.interfaceTypeDescription(version.name)),
		))
		for _, field := range fields {
			interfaceFields.Content = append(interfaceFields.Content, mapping(
				"name", str(field.name),
				"targetKind", str(g.kindName),
				"targetType", str(version.name),
				"description", str(field.description),
			))
		}
		for _, enum := range c.enums {
			fieldValues.Content = append(fieldValues.Content, mapping(
				"field", str(enum.path),
				"targetKind", str(g.kindName),
				"targetType", str(version.name),
				"values", flowStrings(enum.values...),
			))
		}
		schemas.Content = append(schemas.Content, mapping(
			"id", str(strings.ReplaceAll(g.kindName, ".", "-")+"-"+version.name),
			"appliesToKind", str(g.kindName),
			"appliesToInterfaceType", str(version.name),
			"description", str(fmt.Sprintf("Checks a Condition of interface type %s against the spec of %s %s. Fields from other extensions are allowed.", version.name, g.source.kind, version.name)),
			"schema", mapping(
				"$schema", str("https://json-schema.org/draft/2020-12/schema"),
				"type", str("object"),
				"required", flowStrings("kind", "interface"),
				"properties", mapping(
					"kind", mapping("const", str(g.kindName), "description", str("Always "+g.kindName+".")),
					"interface", interfaceSchema,
				),
			),
		))
	}

	spec := mapping("kinds", kinds, "interfaceTypes", interfaceTypes)
	if len(interfaceFields.Content) > 0 {
		spec.Content = append(spec.Content, str("interfaceFields"), interfaceFields)
	}
	if len(fieldValues.Content) > 0 {
		spec.Content = append(spec.Content, str("fieldValues"), fieldValues)
	}
	spec.Content = append(spec.Content, str("schemas"), schemas)
	return spec, nil
}

type field struct {
	name        string
	description string
}

// interfaceSchema converts spec of one version into the schema of interface, and lists its fields.
func (g *builder) interfaceSchema(c *converter, version apiVersion) (*yaml.Node, []field, error) {
	root := version.schema
	var rootRules []string
	if rules := get(root, "x-kubernetes-validations"); rules != nil {
		for _, rule := range rules.Content {
			text := scalar(rule, "rule")
			optional, _ := boolValue(rule, "optionalOldSelf")
			rootRules = append(rootRules, fmt.Sprintf("The platform also checks this rule on the whole object: %s.", text))
			c.warn("(root)", "x-kubernetes-validations rule %q %s", text, strings.Replace(ruleNote(text, optional), "the description", "the interface description", 1))
		}
	}
	spec, described, err := specOf(root)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %s, version %s: openAPIV3Schema: %w", g.source.origin, g.what(), version.name, err)
	}
	switch {
	case described:
	case get(spec, "x-kubernetes-preserve-unknown-fields") != nil:
		c.warn("spec", "the schema does not describe spec but keeps unknown fields, so interface allows any field")
	default:
		c.warn("spec", "the schema does not describe spec, so interface can hold only type")
	}
	// Leave out what the Condition cannot hold before converting.
	spec = clone(spec)
	if properties := get(spec, "properties"); properties != nil {
		kept := properties.Content[:0]
		for i := 0; i+1 < len(properties.Content); i += 2 {
			name := properties.Content[i].Value
			switch {
			case name == "type" && g.renameOf("type") == "":
				return nil, nil, fmt.Errorf("%s: %s, version %s: spec has a field named type, but interface.type holds the API version in a Condition; give the field another name in the Condition with --rename type=<new name>, such as --rename type=%sType", g.source.origin, g.what(), version.name, strings.ToLower(g.source.kind[:1])+g.source.kind[1:])
			case name == "crossplane" && g.source.from == sourceXRD:
				c.warn("spec.crossplane", "left out, because Crossplane owns spec.crossplane")
				continue
			}
			kept = append(kept, properties.Content[i], properties.Content[i+1])
		}
		properties.Content = kept
	}
	if required := get(spec, "required"); required != nil {
		kept := required.Content[:0]
		for _, item := range required.Content {
			if !(item.Value == "crossplane" && g.source.from == sourceXRD) {
				kept = append(kept, item)
			}
		}
		required.Content = kept
	}

	fallback := fmt.Sprintf("The fields of spec of %s %s.", g.source.kind, version.name)
	converted, err := c.convert(spec, place{path: "spec", valuePath: "interface", fallback: fallback}, rootRules...)
	if err != nil {
		return nil, nil, err
	}
	if err := g.rename(c, converted, version.name); err != nil {
		return nil, nil, err
	}

	// interface.type comes first, in properties and in required.
	properties := converted["properties"]
	if properties == nil {
		properties = &yaml.Node{Kind: yaml.MappingNode}
	}
	var fields []field
	for i := 0; i+1 < len(properties.Content); i += 2 {
		fields = append(fields, field{name: properties.Content[i].Value, description: scalar(properties.Content[i+1], "description")})
	}
	typeProperty := mapping("const", str(version.name), "description", str("Always "+version.name+", the API version of "+g.source.kind+"."))
	properties.Content = append([]*yaml.Node{str("type"), typeProperty}, properties.Content...)
	converted["properties"] = properties

	required := flowStrings("type")
	if existing := converted["required"]; existing != nil {
		for _, item := range existing.Content {
			required.Content = append(required.Content, item)
			g.required[version.name] = append(g.required[version.name], item.Value)
		}
	}
	converted["required"] = required
	if converted["type"] == nil {
		converted["type"] = str("object")
	}
	return converted.node(), fields, nil
}

// rename gives the renamed top-level spec fields their name under interface, in properties,
// required and field values. The description says the name under spec.
func (g *builder) rename(c *converter, converted schema, version string) error {
	properties := converted["properties"]
	if properties == nil {
		return nil
	}
	names := map[string]bool{}
	for i := 0; i+1 < len(properties.Content); i += 2 {
		names[properties.Content[i].Value] = true
	}
	for i := 0; i+1 < len(properties.Content); i += 2 {
		field := properties.Content[i].Value
		to := g.renameOf(field)
		if to == "" {
			continue
		}
		if names[to] && g.renameOf(to) == "" {
			return fmt.Errorf("%s: %s, version %s: --rename %s=%s: spec already has a field named %s", g.source.origin, g.what(), version, field, to, to)
		}
		g.renamed[field] = append(g.renamed[field], version)
		properties.Content[i] = str(to)
		property := properties.Content[i+1]
		for j := 0; j+1 < len(property.Content); j += 2 {
			if property.Content[j].Value == "description" {
				text := strings.TrimSpace(property.Content[j+1].Value)
				if !strings.HasSuffix(text, ".") {
					text += "."
				}
				property.Content[j+1] = str(fmt.Sprintf("%s In the %s resource, this field is spec.%s.", text, g.source.kind, field))
			}
		}
		if required := converted["required"]; required != nil {
			for j, item := range required.Content {
				if item.Value == field {
					required.Content[j] = str(to)
				}
			}
		}
		for j := range c.enums {
			if rest, ok := strings.CutPrefix(c.enums[j].path, "interface."+field); ok && (rest == "" || rest[0] == '.' || rest[0] == '[') {
				c.enums[j].path = "interface." + to + rest
			}
		}
	}
	return nil
}

func (g *builder) kindDescription(apiDescription string) string {
	parts := []string{}
	if apiDescription != "" {
		parts = append(parts, apiDescription)
	}
	parts = append(parts, fmt.Sprintf("The platform offers %s (API group %s) through the %s %s. A Condition of this kind asks for one.", g.source.kind, g.source.group, g.source.from, g.source.name))
	return strings.Join(parts, " ")
}

func (g *builder) interfaceTypeDescription(version string) string {
	text := fmt.Sprintf("Version %s of %s (%s/%s). The fields under interface are the fields of spec of this version.", version, g.source.kind, g.source.group, version)
	if required := g.required[version]; len(required) > 0 {
		text += fmt.Sprintf(" Required: %s.", strings.Join(required, ", "))
	} else {
		text += " No field is required."
	}
	return text
}

func (g *builder) metadataDescription() string {
	var versions []string
	for _, version := range g.source.versions {
		versions = append(versions, version.name)
	}
	lines := []string{
		fmt.Sprintf("Generated from the %s %s. Do not edit this file: change the %s and generate it again.", g.source.from, g.source.name, strings.SplitN(g.source.from, " ", 2)[1]),
		"",
		fmt.Sprintf("The platform offers %s (API group %s). Add a Condition of kind %s when your workload needs one.", g.source.kind, g.source.group, g.kindName),
		"",
		"To fill a Condition:",
		"",
		fmt.Sprintf("- Set kind to %s.", g.kindName),
		fmt.Sprintf("- Set interface.type to the API version you want: %s.", joinWords(versions)),
		"- Put the fields of spec of that version under interface, with the same names.",
	}
	if len(g.renamed) > 0 {
		lines[len(lines)-1] = "- Put the fields of spec of that version under interface, with the same names, except for the fields that have another name below."
	}
	for _, version := range g.source.versions {
		if required := g.required[version.name]; len(required) > 0 {
			lines = append(lines, fmt.Sprintf("- For %s, these fields are required: %s.", version.name, strings.Join(required, ", ")))
		}
	}
	for _, rename := range g.renames {
		in := g.renamed[rename.Field]
		if len(in) == 0 {
			continue
		}
		line := fmt.Sprintf("Write the field spec.%s as interface.%s", rename.Field, rename.To)
		if len(in) < len(g.source.versions) {
			line = fmt.Sprintf("For %s, write the field spec.%s as interface.%s", joinWords(in), rename.Field, rename.To)
		}
		if rename.Field == "type" {
			line += ", because interface.type holds the API version"
		}
		lines = append(lines, "- "+line+".")
	}
	lines = append(lines, "- Leave a field out to let the platform decide. Kubernetes then uses the default of the field, if it has one. Do not copy a default into the Condition.")
	return strings.Join(lines, "\n")
}

// mapping makes a mapping node from key and value pairs, in order.
func mapping(pairs ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(pairs); i += 2 {
		node.Content = append(node.Content, str(pairs[i].(string)), pairs[i+1].(*yaml.Node))
	}
	return node
}
