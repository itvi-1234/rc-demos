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
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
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
	// Links asks for the source links of each written file: which lines of the input each line
	// came from. The playground uses them.
	Links bool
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

	// StarterType is the interface type that a new Condition should use: the storage version of
	// the API, else the newest served version that is not deprecated, else the first one.
	StarterType string

	// Links are the source links of each file, by the same paths as Files, when Options.Links is
	// set. Their targets are lines of the input ("input"), counted over the whole input text.
	Links map[string][]sourcemap.Link

	renamed    map[string][]string // spec fields that a rename applied to, and the versions where it did
	linkErrors []error             // files whose links could not be made; the file then has no links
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
	for index, input := range inputs {
		found, notes, err := readSources(input.Name, input.Data)
		if err != nil {
			return Result{}, err
		}
		if options.Links {
			text := sourcemap.NewText("input", index, "", input.Data)
			for i := range found {
				found[i].text = text
			}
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

	g := &builder{source: found, kindName: kindName, kindOption: options.Kind != "", versionOption: options.Version != "", renames: options.Renames, renamed: map[string][]string{}}
	if options.Links {
		g.rec = sourcemap.NewRecorder()
	}
	spec, err := g.spec()
	if err != nil {
		return Extension{}, nil, err
	}
	// Check the schemas as the Kubernetes API server checks a CustomResourceDefinition, so that
	// the extension never describes an API that Kubernetes would not take. The conversion above
	// runs first, because its messages are easier to read.
	schemaDocument, schema, err := kubernetesSchemaData(g, id)
	if err != nil {
		return Extension{}, nil, err
	}
	idNode, versionNode := str(id), str(version)
	g.recordID(idNode)
	if g.versionOption {
		g.rec.AddOptions(versionNode, "version")
	} else {
		g.record(versionNode, found.versionLabel)
	}
	lines := g.metadataDescription()
	var texts []string
	for _, line := range lines {
		texts = append(texts, line.text)
	}
	descriptionNode := str(strings.Join(texts, "\n"))
	for i, line := range lines {
		g.rec.AddLine(descriptionNode, i+1, g.at(line.places...)...)
		g.rec.AddLineOptions(descriptionNode, i+1, line.options...)
	}
	document := mapping(
		"apiVersion", str("runtimeconditions.io/v1alpha1"),
		"kind", str("RuntimeConditionsExtensionDefinition"),
		"metadata", mapping(
			"id", idNode,
			"version", versionNode,
			"description", descriptionNode,
		),
		"spec", spec,
	)
	data, err := encode(document)
	if err != nil {
		return Extension{}, nil, err
	}
	adapterDocument, adapter, err := adapterData(g, id)
	if err != nil {
		return Extension{}, nil, err
	}
	extension := Extension{
		Path: relative, ID: id, Kind: kindName, Data: data,
		AdapterPath: path.Join(path.Dir(relative), AdapterFile), Adapter: adapter,
		SchemaPath: path.Join(path.Dir(relative), KubernetesSchemaFile), Schema: schema,
		StarterType: found.starterVersion(), renamed: g.renamed,
	}
	if g.rec != nil {
		extension.Links = map[string][]sourcemap.Link{}
		for _, file := range []struct {
			path     string
			document *yaml.Node
			data     []byte
		}{{extension.Path, document, data}, {extension.AdapterPath, adapterDocument, adapter}, {extension.SchemaPath, schemaDocument, schema}} {
			links, err := g.rec.Links([]*yaml.Node{file.document}, file.data, found.text)
			if err != nil {
				// A file whose links cannot be made gets none, rather than wrong ones.
				extension.linkErrors = append(extension.linkErrors, fmt.Errorf("%s: %w", file.path, err))
				links = nil
			}
			extension.Links[file.path] = links
		}
	}
	return extension, g.warnings, nil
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
// It returns the written document and its text.
//
// The schemas are copied with clone, which keeps the line and column of each node, so the lines
// below openAPIV3Schema get their source links with no recorded origin.
func kubernetesSchemaData(g *builder, id string) (*yaml.Node, []byte, error) {
	found := g.source
	versions := &yaml.Node{Kind: yaml.SequenceNode}
	for _, version := range found.versions {
		name, schema := str(version.name), clone(version.schema)
		g.record(name, versionName(version))
		g.record(schema, sourcemap.Place{Key: version.schemaKey, Value: version.schema})
		item := mapping("name", name, "openAPIV3Schema", schema)
		g.record(item, versionItem(version))
		versions.Content = append(versions.Content, item)
	}
	idNode := str(id)
	g.recordID(idNode)
	document := mapping("extension", idNode, "versions", versions)
	document.HeadComment = fmt.Sprintf("Written by extension-generator. extension-adapter reads it.\n"+
		"The openAPIV3Schema of each served version of the %s %s, as Kubernetes reads it.\n"+
		"extension-adapter checks each resource against it, as the Kubernetes API server does.", found.from, found.name)
	data, err := encode(document)
	if err != nil {
		return nil, nil, err
	}
	_, schemas, err := KubernetesAPI(data)
	if err != nil {
		return nil, nil, err
	}
	if _, err := kube.New(kube.API{Group: found.group, Kind: found.kind, Scope: found.scope, Versions: schemas}); err != nil {
		return nil, nil, fmt.Errorf("%s: %s %s: %w", found.origin, found.from, found.name, err)
	}
	return document, data, nil
}

// Source values in an adapter description.
const (
	AdapterSourcePromise = "kratix-promise"
	AdapterSourceXRD     = "crossplane-xrd"
	AdapterSourceCRD     = "crd"
)

// adapterData writes the adapter description: which platform resource a Condition of the kind
// becomes, and which interface fields have another name under spec. It returns the written
// document and its text.
// A rename applies only in the versions that have the field, so adapter.yaml lists them.
func adapterData(g *builder, id string) (*yaml.Node, []byte, error) {
	found := g.source
	from := AdapterSourcePromise
	switch found.from {
	case sourceXRD:
		from = AdapterSourceXRD
	case sourceCRD:
		from = AdapterSourceCRD
	}
	// The list points to the name of each version it holds, not to the whole versions list of the
	// input, which also has the versions that are not served and every schema.
	versions := flowStrings()
	for _, version := range found.versions {
		name := str(version.name)
		g.record(name, versionName(version))
		g.record(versions, versionName(version))
		versions.Content = append(versions.Content, name)
	}
	idNode, kindNode, sourceNode := str(id), str(g.kindName), str(from)
	g.recordID(idNode)
	g.recordKind(kindNode)
	g.record(sourceNode, pair(found.root, "apiVersion"), pair(found.root, "kind"))
	groupNode, resourceKind, scopeNode := str(found.group), str(found.kind), str(found.scope)
	g.record(groupNode, g.groupPlace())
	g.record(resourceKind, g.kindPlace())
	// An XRD that leaves out its scope is Namespaced; that line then has no link.
	g.record(scopeNode, pair(found.spec, "scope"))
	document := mapping(
		"extension", idNode,
		"kind", kindNode,
		"source", sourceNode,
		"resource", mapping(
			"group", groupNode,
			"kind", resourceKind,
			"scope", scopeNode,
			"versions", versions,
		),
	)
	list := &yaml.Node{Kind: yaml.SequenceNode}
	for _, rename := range g.renames {
		if len(g.renamed[rename.Field]) == 0 {
			continue
		}
		in := flowStrings()
		var fields []sourcemap.Place
		for _, version := range g.renamed[rename.Field] {
			name := str(version)
			for _, served := range found.versions {
				if served.name == version {
					g.record(name, versionName(served))
					fields = append(fields, specProperty(served, rename.Field))
				}
			}
			in.Content = append(in.Content, name)
		}
		interfaceField, specField := str(rename.To), str(rename.Field)
		g.rec.AddOptions(interfaceField, "rename")
		g.record(specField, fields...)
		g.rec.AddOptions(specField, "rename")
		item := mapping("interfaceField", interfaceField, "specField", specField, "versions", in)
		g.record(item, fields...)
		g.rec.AddOptions(item, "rename")
		list.Content = append(list.Content, item)
	}
	if len(list.Content) > 0 {
		document.Content = append(document.Content, str("renames"), list)
	}
	document.HeadComment = "Written by extension-generator. extension-adapter reads it."
	data, err := encode(document)
	return document, data, err
}

// builder makes the spec of one extension.
type builder struct {
	source   source
	kindName string
	renames  []Rename
	renamed  map[string][]string // spec fields that a rename applied to, and the versions where it did
	warnings []string
	required map[string][]string // required interface fields by version

	kindOption    bool                // the kind name came from the Kind option
	versionOption bool                // the version came from the Version option
	rec           *sourcemap.Recorder // records source links; nil when none are asked for
}

// at returns the lines of places in the input.
func (g *builder) at(places ...sourcemap.Place) []sourcemap.Target {
	if g.rec == nil {
		return nil
	}
	return g.source.text.Targets(places...)
}

// record records that the written node out came from places in the input.
func (g *builder) record(out *yaml.Node, places ...sourcemap.Place) {
	g.rec.Add(out, g.at(places...)...)
}

// groupPlace is spec.group in the input.
func (g *builder) groupPlace() sourcemap.Place {
	return pair(g.source.spec, "group")
}

// kindPlace is spec.names.kind in the input.
func (g *builder) kindPlace() sourcemap.Place {
	return pair(get(g.source.spec, "names"), "kind")
}

// recordKind records where the kind name of the Condition came from: the group and kind of the
// API, or the Kind option.
func (g *builder) recordKind(out *yaml.Node) {
	if g.kindOption {
		g.rec.AddOptions(out, "kind")
		return
	}
	g.record(out, g.groupPlace(), g.kindPlace())
}

// recordID records where the extension id came from: the ID prefix option, the group and kind of
// the API, and the version label or the Version option.
func (g *builder) recordID(out *yaml.Node) {
	g.record(out, g.groupPlace(), g.kindPlace())
	g.rec.AddOptions(out, "idPrefix")
	if g.versionOption {
		g.rec.AddOptions(out, "version")
	} else {
		g.record(out, g.source.versionLabel)
	}
}

// versionItem is the item of spec.versions of a version in the input.
func versionItem(version apiVersion) sourcemap.Place {
	return sourcemap.Place{Value: version.node, Item: true}
}

// versionName is the name of a version in the input.
func versionName(version apiVersion) sourcemap.Place {
	return pair(version.node, "name")
}

// specSchema is the schema of spec of a version in the input, or nil when it has none.
func specSchema(version apiVersion) *yaml.Node {
	return get(get(version.schema, "properties"), "spec")
}

// specProperty is the key of a top-level field of spec of a version in the input, without its schema.
func specProperty(version apiVersion, field string) sourcemap.Place {
	return sourcemap.Place{Value: pair(get(specSchema(version), "properties"), field).Key}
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
	var kindDescriptionPlace sourcemap.Place
	for _, version := range g.source.versions {
		if kindDescription == "" {
			kindDescription = strings.TrimSpace(scalar(version.schema, "description"))
			kindDescriptionPlace = pair(version.schema, "description")
		}
	}
	kind := mapping("name", str(g.kindName), "description", str(g.kindDescription(kindDescription)))
	g.record(kind, g.groupPlace(), g.kindPlace())
	g.recordKind(get(kind, "name"))
	g.record(get(kind, "description"), kindDescriptionPlace, g.groupPlace(), g.kindPlace(), pair(get(g.source.root, "metadata"), "name"))
	kinds.Content = append(kinds.Content, kind)

	for _, version := range g.source.versions {
		c := &converter{kind: g.source.kind, where: fmt.Sprintf("%s, version %s", g.what(), version.name)}
		if g.rec != nil {
			c.rec, c.text = g.rec, g.source.text
		}
		interfaceSchema, fields, err := g.interfaceSchema(c, version)
		if err != nil {
			return nil, err
		}
		g.warnings = append(g.warnings, c.warnings...)
		interfaceType := mapping(
			"name", str(version.name),
			"targetKind", str(g.kindName),
			"description", str(g.interfaceTypeDescription(version.name)),
		)
		g.record(interfaceType, versionItem(version))
		g.record(get(interfaceType, "name"), versionName(version))
		g.recordKind(get(interfaceType, "targetKind"))
		g.record(get(interfaceType, "description"), versionName(version), pair(specSchema(version), "required"))
		if g.renamesRequired(version.name) {
			g.rec.AddOptions(get(interfaceType, "description"), "rename")
		}
		interfaceTypes.Content = append(interfaceTypes.Content, interfaceType)
		for _, field := range fields {
			item := mapping(
				"name", str(field.name),
				"targetKind", str(g.kindName),
				"targetType", str(version.name),
				"description", str(field.description),
			)
			// The converter recorded where the property and its description came from. The name
			// stands for the whole property, so it points to the whole property block too.
			g.rec.Copy(item, field.value)
			g.rec.Copy(get(item, "name"), field.value)
			g.recordKind(get(item, "targetKind"))
			g.record(get(item, "targetType"), versionName(version))
			g.rec.Copy(get(item, "description"), get(field.value, "description"))
			interfaceFields.Content = append(interfaceFields.Content, item)
		}
		for _, enum := range c.enums {
			key := sourcemap.Place{Value: enum.key}
			item := mapping(
				"field", str(enum.path),
				"targetKind", str(g.kindName),
				"targetType", str(version.name),
				"values", flowStrings(enum.values...),
			)
			g.record(item, enum.place, key)
			g.record(get(item, "field"), key)
			if enum.renamed {
				g.rec.AddOptions(get(item, "field"), "rename")
			}
			g.recordKind(get(item, "targetKind"))
			g.record(get(item, "targetType"), versionName(version))
			g.record(get(item, "values"), enum.place)
			fieldValues.Content = append(fieldValues.Content, item)
		}
		kindSchema := mapping("const", str(g.kindName), "description", str("Always "+g.kindName+"."))
		g.recordKind(kindSchema)
		item := mapping(
			"id", str(strings.ReplaceAll(g.kindName, ".", "-")+"-"+version.name),
			"appliesToKind", str(g.kindName),
			"appliesToInterfaceType", str(version.name),
			"description", str(fmt.Sprintf("Checks a Condition of interface type %s against the spec of %s %s. Fields from other extensions are allowed.", version.name, g.source.kind, version.name)),
			"schema", mapping(
				"$schema", str("https://json-schema.org/draft/2020-12/schema"),
				"type", str("object"),
				"required", flowStrings("kind", "interface"),
				"properties", mapping(
					"kind", kindSchema,
					"interface", interfaceSchema,
				),
			),
		)
		// The generator writes the top of each schema itself. It stands for the openAPIV3Schema of
		// the version, so its lines point to the line of that key only.
		schemaKey := sourcemap.Place{Key: version.schemaKey, Value: version.schema, Line: true}
		for _, key := range []string{"$schema", "type", "required", "properties"} {
			g.record(get(get(item, "schema"), key), schemaKey)
		}
		g.record(item, versionItem(version))
		g.recordKind(get(item, "id"))
		g.record(get(item, "id"), versionName(version))
		g.recordKind(get(item, "appliesToKind"))
		g.record(get(item, "appliesToInterfaceType"), versionName(version))
		g.record(get(item, "description"), versionName(version))
		g.record(get(item, "schema"), sourcemap.Place{Key: version.schemaKey, Value: version.schema})
		schemas.Content = append(schemas.Content, item)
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
	key, value  *yaml.Node // the written key and schema of the property, for source links
}

// interfaceSchema converts spec of one version into the schema of interface, and lists its fields.
func (g *builder) interfaceSchema(c *converter, version apiVersion) (*yaml.Node, []field, error) {
	root := version.schema
	var rootRules []string
	var rulePlaces []sourcemap.Place
	if rules := get(root, "x-kubernetes-validations"); rules != nil {
		for _, rule := range rules.Content {
			rulePlaces = append(rulePlaces, sourcemap.Place{Value: rule, Item: true})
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
	// interface comes from spec, or from the whole openAPIV3Schema when it does not describe spec.
	source := pair(get(root, "properties"), "spec")
	if !described {
		source = sourcemap.Place{Key: version.schemaKey, Value: version.schema}
	}
	converted, err := c.convert(spec, place{path: "spec", valuePath: "interface", fallback: fallback, source: source, notes: rulePlaces}, rootRules...)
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
		fields = append(fields, field{name: properties.Content[i].Value, description: scalar(properties.Content[i+1], "description"), key: properties.Content[i], value: properties.Content[i+1]})
	}
	typeProperty := mapping("const", str(version.name), "description", str("Always "+version.name+", the API version of "+g.source.kind+"."))
	g.record(typeProperty, versionName(version))
	properties.Content = append([]*yaml.Node{str("type"), typeProperty}, properties.Content...)
	converted["properties"] = properties

	required := flowStrings("type")
	g.record(required, pair(specSchema(version), "required"), versionName(version))
	g.record(required.Content[0], versionName(version))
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
	return c.node(converted, source), fields, nil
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
		// The new nodes point where the old ones did, and to the rename option. The schema of the
		// property stays, so the renamed property points to the field under its old name.
		renamedKey := str(to)
		g.rec.Copy(renamedKey, properties.Content[i])
		g.rec.AddOptions(renamedKey, "rename")
		properties.Content[i] = renamedKey
		property := properties.Content[i+1]
		// The line of the key, which has the new name, belongs to the property.
		g.rec.AddOptions(property, "rename")
		for j := 0; j+1 < len(property.Content); j += 2 {
			if property.Content[j].Value == "description" {
				text := strings.TrimSpace(property.Content[j+1].Value)
				if !strings.HasSuffix(text, ".") {
					text += "."
				}
				description := str(fmt.Sprintf("%s In the %s resource, this field is spec.%s.", text, g.source.kind, field))
				g.rec.Copy(description, property.Content[j+1])
				g.rec.AddOptions(description, "rename")
				property.Content[j+1] = description
			}
		}
		if required := converted["required"]; required != nil {
			for j, item := range required.Content {
				if item.Value == field {
					required.Content[j] = str(to)
					g.rec.Copy(required.Content[j], item)
					g.rec.AddOptions(required.Content[j], "rename")
				}
			}
		}
		for j := range c.enums {
			if rest, ok := strings.CutPrefix(c.enums[j].path, "interface."+field); ok && (rest == "" || rest[0] == '.' || rest[0] == '[') {
				c.enums[j].path = "interface." + to + rest
				c.enums[j].renamed = true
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

// renamesRequired tells if a rename gave a required field of the version its name, so that the
// text that lists the required fields also comes from the rename option.
func (g *builder) renamesRequired(version string) bool {
	for _, rename := range g.renames {
		if slices.Contains(g.renamed[rename.Field], version) && slices.Contains(g.required[version], rename.To) {
			return true
		}
	}
	return false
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

// descriptionLine is one line of a description, and where it came from in the input or the options.
type descriptionLine struct {
	text    string
	places  []sourcemap.Place
	options []string
}

// metadataDescription returns the lines of metadata.description.
func (g *builder) metadataDescription() []descriptionLine {
	var versions []string
	var versionNames []sourcemap.Place
	for _, version := range g.source.versions {
		versions = append(versions, version.name)
		versionNames = append(versionNames, versionName(version))
	}
	api := []sourcemap.Place{g.groupPlace(), g.kindPlace()}
	kindLine := descriptionLine{text: fmt.Sprintf("- Set kind to %s.", g.kindName), places: api}
	var kindOption []string // the Kind option, when the kind name came from it
	if g.kindOption {
		kindOption = []string{"kind"}
		kindLine = descriptionLine{text: kindLine.text, options: kindOption}
	}
	lines := []descriptionLine{
		{
			text:   fmt.Sprintf("Generated from the %s %s. Do not edit this file: change the %s and generate it again.", g.source.from, g.source.name, strings.SplitN(g.source.from, " ", 2)[1]),
			places: []sourcemap.Place{pair(get(g.source.root, "metadata"), "name"), pair(g.source.root, "kind")},
		},
		{},
		{text: fmt.Sprintf("The platform offers %s (API group %s). Add a Condition of kind %s when your workload needs one.", g.source.kind, g.source.group, g.kindName), places: api, options: kindOption},
		{},
		{text: "To fill a Condition:"},
		{},
		kindLine,
		{text: fmt.Sprintf("- Set interface.type to the API version you want: %s.", joinWords(versions)), places: versionNames},
		{text: "- Put the fields of spec of that version under interface, with the same names."},
	}
	if len(g.renamed) > 0 {
		lines[len(lines)-1].text = "- Put the fields of spec of that version under interface, with the same names, except for the fields that have another name below."
	}
	for _, version := range g.source.versions {
		if required := g.required[version.name]; len(required) > 0 {
			line := descriptionLine{
				text:   fmt.Sprintf("- For %s, these fields are required: %s.", version.name, strings.Join(required, ", ")),
				places: []sourcemap.Place{pair(specSchema(version), "required")},
			}
			if g.renamesRequired(version.name) {
				line.options = []string{"rename"}
			}
			lines = append(lines, line)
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
		var fields []sourcemap.Place
		for _, version := range g.source.versions {
			if slices.Contains(in, version.name) {
				fields = append(fields, specProperty(version, rename.Field))
			}
		}
		lines = append(lines, descriptionLine{text: "- " + line + ".", places: fields, options: []string{"rename"}})
	}
	lines = append(lines, descriptionLine{text: "- Leave a field out to let the platform decide. Kubernetes then uses the default of the field, if it has one. Do not copy a default into the Condition."})
	return lines
}

// mapping makes a mapping node from key and value pairs, in order.
func mapping(pairs ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(pairs); i += 2 {
		node.Content = append(node.Content, str(pairs[i].(string)), pairs[i+1].(*yaml.Node))
	}
	return node
}
