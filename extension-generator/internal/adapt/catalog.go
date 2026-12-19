// Package adapt turns the Conditions of a Runtime Conditions Profile back into the platform
// resources that extension-generator described: Kratix resource requests, Crossplane v2
// composite resources and resources of a CustomResourceDefinition.
package adapt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"gopkg.in/yaml.v3"
	"k8s.io/kube-openapi/pkg/validation/strfmt"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// Adapter says which platform resource a Condition of one kind becomes. extension-generator writes
// it as adapter.yaml next to the extension definition.
type Adapter struct {
	Extension string   `yaml:"extension"` // full id of the extension
	Kind      string   `yaml:"kind"`      // the Condition kind
	Source    string   `yaml:"source"`    // kratix-promise, crossplane-xrd or crd
	Resource  Resource `yaml:"resource"`
	Renames   []Rename `yaml:"renames,omitempty"`

	path       string                        // where adapter.yaml was read, for messages
	version    string                        // metadata.version of the extension
	schemas    map[string]*jsonschema.Schema // the extension schema of each interface type
	kubernetes *kube.Validator               // checks a resource as the Kubernetes API server does
	// The file as YAML nodes and lines, for source links ("adapter" targets with the path).
	node *yaml.Node
	text *sourcemap.Text
}

// Rename says that a field under interface in a Condition has another name under spec, in some
// versions of the resource.
type Rename struct {
	InterfaceField string   `yaml:"interfaceField"`
	SpecField      string   `yaml:"specField"`
	Versions       []string `yaml:"versions"` // the versions that have the field under spec
}

// specField returns the name under spec of an interface field in one version.
func (a *Adapter) specField(version, name string) string {
	if index := a.renameIndex(version, name); index >= 0 {
		return a.Renames[index].SpecField
	}
	return name
}

// renameIndex returns the index in Renames of the rename of an interface field in one version,
// or -1 when the field keeps its name.
func (a *Adapter) renameIndex(version, name string) int {
	for i, rename := range a.Renames {
		if rename.InterfaceField == name && slices.Contains(rename.Versions, version) {
			return i
		}
	}
	return -1
}

// interfaceField returns the interface field of a field under spec in one version.
func (a *Adapter) interfaceField(version, name string) string {
	for _, rename := range a.Renames {
		if rename.SpecField == name && slices.Contains(rename.Versions, version) {
			return rename.InterfaceField
		}
	}
	return name
}

// Resource is the platform resource that a Condition becomes.
type Resource struct {
	Group    string   `yaml:"group"`
	Kind     string   `yaml:"kind"`
	Scope    string   `yaml:"scope"` // Namespaced or Cluster
	Versions []string `yaml:"versions"`
}

// Catalog holds every adapter found in a directory.
type Catalog struct {
	dir      string // the directory, for messages; "" when the catalog came from LoadCatalogFS
	adapters []*Adapter
}

// where names the catalog in messages.
func (c *Catalog) where() string {
	if c.dir == "" {
		return "the catalog"
	}
	return c.dir
}

// named names the catalog after "in" in messages: the catalog and its directory, if it has one.
func (c *Catalog) named() string {
	if c.dir == "" {
		return "the catalog"
	}
	return "the catalog " + c.dir
}

// LoadCatalog reads every adapter.yaml below dir and the extension definition next to it. Any
// problem with any of them is an error. It reads dir with LoadCatalogFS, and messages name the
// files by their path below dir.
func LoadCatalog(dir string) (*Catalog, error) {
	// Report a missing dir by its name, as filepath.WalkDir does; os.DirFS would call it ".".
	if _, err := os.Lstat(dir); err != nil {
		return nil, err
	}
	// A file, or a link to no directory, holds no catalog.
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("no %s found in %s; write the catalog with extension-generator first", generate.AdapterFile, dir)
	}
	return loader{fsys: os.DirFS(dir), dir: dir}.load()
}

// LoadCatalogFS reads every adapter.yaml in fsys and the extension definition next to it, such as
// the files that extension-generator returns, held in memory. Any problem with any of them is an
// error. Messages name the files by their path in fsys.
func LoadCatalogFS(fsys fs.FS) (*Catalog, error) {
	return loader{fsys: fsys}.load()
}

// loader reads a catalog from a file system. dir, when set, is the directory that fsys reads, so
// that messages name a file by its path on disk.
type loader struct {
	fsys fs.FS
	dir  string
}

// show returns the name of a file in fsys as messages write it.
func (l loader) show(name string) string {
	if l.dir == "" {
		return name
	}
	return filepath.Join(l.dir, filepath.FromSlash(name))
}

// named makes an error from fsys name the file as messages write it.
func (l loader) named(err error) error {
	var pathErr *fs.PathError
	if l.dir != "" && errors.As(err, &pathErr) {
		pathErr.Path = l.show(pathErr.Path)
	}
	return err
}

func (l loader) readFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(l.fsys, name)
	return data, l.named(err)
}

func (l loader) load() (*Catalog, error) {
	catalog := &Catalog{dir: l.dir}
	ids := map[string]string{}
	err := fs.WalkDir(l.fsys, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return l.named(err)
		}
		if entry.IsDir() || entry.Name() != generate.AdapterFile {
			return nil
		}
		adapter, err := l.readAdapter(name)
		if err != nil {
			return err
		}
		if other, ok := ids[adapter.Extension]; ok {
			return fmt.Errorf("%s and %s both describe extension %s", other, adapter.path, adapter.Extension)
		}
		ids[adapter.Extension] = adapter.path
		catalog.adapters = append(catalog.adapters, adapter)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(catalog.adapters) == 0 {
		return nil, fmt.Errorf("no %s found in %s; write the catalog with extension-generator first", generate.AdapterFile, catalog.where())
	}
	return catalog, nil
}

func (l loader) readAdapter(name string) (*Adapter, error) {
	data, err := l.readFile(name)
	if err != nil {
		return nil, err
	}
	path := l.show(name)
	adapter := &Adapter{path: path}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(adapter); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: the file is empty; write the catalog again with extension-generator", path)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return nil, fmt.Errorf("%s: expected one YAML document, found more than one", path)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err == nil && len(document.Content) > 0 {
		adapter.node = document.Content[0]
	}
	adapter.text = sourcemap.NewText("adapter", 0, path, data)
	resource := adapter.Resource
	switch {
	case adapter.Extension == "" || adapter.Kind == "" || resource.Group == "" || resource.Kind == "" || len(resource.Versions) == 0:
		return nil, fmt.Errorf("%s: extension, kind, resource.group, resource.kind and resource.versions are required", path)
	case adapter.Source != generate.AdapterSourcePromise && adapter.Source != generate.AdapterSourceXRD && adapter.Source != generate.AdapterSourceCRD:
		return nil, fmt.Errorf("%s: source %q must be %s, %s or %s", path, adapter.Source, generate.AdapterSourcePromise, generate.AdapterSourceXRD, generate.AdapterSourceCRD)
	case resource.Scope != "Namespaced" && resource.Scope != "Cluster":
		return nil, fmt.Errorf("%s: resource.scope %q must be Namespaced or Cluster", path, resource.Scope)
	}
	interfaceFields, specFields := map[string]bool{}, map[string]bool{}
	for _, rename := range adapter.Renames {
		switch {
		case rename.InterfaceField == "" || rename.SpecField == "" || rename.InterfaceField == "type" || len(rename.Versions) == 0:
			return nil, fmt.Errorf("%s: each item of renames needs interfaceField, specField and versions, and interfaceField cannot be type; write the catalog again with extension-generator", path)
		case interfaceFields[rename.InterfaceField] || specFields[rename.SpecField]:
			return nil, fmt.Errorf("%s: renames names %s or %s twice", path, rename.InterfaceField, rename.SpecField)
		}
		for _, version := range rename.Versions {
			if !slices.Contains(resource.Versions, version) {
				return nil, fmt.Errorf("%s: the rename of %s names version %s, which is not in resource.versions", path, rename.SpecField, version)
			}
		}
		interfaceFields[rename.InterfaceField], specFields[rename.SpecField] = true, true
	}
	folder := pathpkg.Dir(name)
	if err := adapter.readExtension(l, pathpkg.Join(folder, generate.DefinitionFile)); err != nil {
		return nil, err
	}
	if err := adapter.readKubernetesSchema(l, pathpkg.Join(folder, generate.KubernetesSchemaFile)); err != nil {
		return nil, err
	}
	return adapter, nil
}

// readKubernetesSchema reads the Kubernetes schemas next to adapter.yaml, so that the adapter can
// check each resource as the Kubernetes API server does.
func (a *Adapter) readKubernetesSchema(l loader, name string) error {
	data, err := l.readFile(name)
	path := l.show(name)
	if err != nil {
		return fmt.Errorf("%s needs %s next to it; write the catalog again with extension-generator: %w", a.path, generate.KubernetesSchemaFile, err)
	}
	extension, versions, err := generate.KubernetesAPI(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if extension != a.Extension {
		return fmt.Errorf("%s: expected the schemas of extension %s that %s names", path, a.Extension, a.path)
	}
	a.kubernetes, err = kube.New(kube.API{Group: a.Resource.Group, Kind: a.Resource.Kind, Scope: a.Resource.Scope, Versions: versions})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, version := range a.Resource.Versions {
		if !a.kubernetes.Has(version) {
			return fmt.Errorf("%s has no schema for version %s", path, version)
		}
	}
	return nil
}

// readExtension reads the extension definition next to adapter.yaml and compiles its schema for
// each version of the resource.
func (a *Adapter) readExtension(l loader, name string) error {
	data, err := l.readFile(name)
	path := l.show(name)
	if err != nil {
		return fmt.Errorf("%s needs the extension definition next to it: %w", a.path, err)
	}
	var definition struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			ID      string `yaml:"id"`
			Version string `yaml:"version"`
		} `yaml:"metadata"`
		Spec struct {
			Schemas []struct {
				AppliesToKind          string `yaml:"appliesToKind"`
				AppliesToInterfaceType string `yaml:"appliesToInterfaceType"`
				Schema                 any    `yaml:"schema"`
			} `yaml:"schemas"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(data, &definition); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if definition.Kind != "RuntimeConditionsExtensionDefinition" || definition.Metadata.ID != a.Extension {
		return fmt.Errorf("%s: expected the extension definition %s that %s names", path, a.Extension, a.path)
	}
	a.version = definition.Metadata.Version
	a.schemas = map[string]*jsonschema.Schema{}
	for _, item := range definition.Spec.Schemas {
		if item.AppliesToKind != a.Kind || !slices.Contains(a.Resource.Versions, item.AppliesToInterfaceType) {
			continue
		}
		location := fmt.Sprintf("%s/schemas/%s", a.Extension, item.AppliesToInterfaceType)
		document, err := jsonValue(item.Schema)
		if err != nil {
			return fmt.Errorf("%s: schema for %s: %w", path, item.AppliesToInterfaceType, err)
		}
		compiler := jsonschema.NewCompiler()
		kubernetesFormats(compiler, document)
		if err := compiler.AddResource(location, document); err != nil {
			return fmt.Errorf("%s: schema for %s: %w", path, item.AppliesToInterfaceType, err)
		}
		compiled, err := compiler.Compile(location)
		if err != nil {
			return fmt.Errorf("%s: schema for %s: %w", path, item.AppliesToInterfaceType, err)
		}
		a.schemas[item.AppliesToInterfaceType] = compiled
	}
	for _, version := range a.Resource.Versions {
		if a.schemas[version] == nil {
			return fmt.Errorf("%s has no schema for kind %s and interface type %s", path, a.Kind, version)
		}
	}
	return nil
}

// matches reports whether an extension reference from a Profile names this adapter's extension.
// A reference is the full id, the full id with :<version>, or the short form
// <url>:<version>, which stands for <url>/<version>/runtimeconditions.extension.yaml.
func (a *Adapter) matches(reference string) bool {
	id, version := splitReference(reference)
	if id == a.Extension {
		return version == "" || version == a.version
	}
	return version != "" && strings.HasPrefix(id, "https://") && !strings.HasSuffix(id, "/"+generate.DefinitionFile) &&
		id+"/"+version+"/"+generate.DefinitionFile == a.Extension
}

// splitReference splits <id>:<version>. The last ':' is the separator only when it comes after the
// scheme and after the last '/'.
func splitReference(value string) (id, version string) {
	separator := strings.LastIndex(value, ":")
	schemeEnd := strings.Index(value, "://")
	if separator > 0 && separator > schemeEnd+2 && separator > strings.LastIndex(value, "/") && separator < len(value)-1 {
		return value[:separator], value[separator+1:]
	}
	return value, ""
}

// validate checks a whole Condition against the extension schema of one interface type.
func (a *Adapter) validate(interfaceType string, condition any) error {
	err := a.schemas[interfaceType].Validate(condition)
	var invalid *jsonschema.ValidationError
	if !errors.As(err, &invalid) {
		return err
	}
	var problems []string
	// Each problem also says where it is in the Condition, for source links.
	where := map[string]*placed{}
	var collect func(e *jsonschema.ValidationError)
	collect = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			// A copy without causes prints as one line: at '<location>': <problem>.
			leaf := &jsonschema.ValidationError{SchemaURL: e.SchemaURL, InstanceLocation: e.InstanceLocation, ErrorKind: e.ErrorKind}
			problems = append(problems, leaf.Error())
			item := &placed{err: errors.New(leaf.Error()), field: strings.Join(e.InstanceLocation, "."), path: e.InstanceLocation, located: true}
			// An unknown field is at its own key, not at the whole object around it.
			if extra, ok := e.ErrorKind.(*kind.AdditionalProperties); ok {
				item.keys = extra.Properties
			}
			where[leaf.Error()] = item
		}
		for _, cause := range e.Causes {
			collect(cause)
		}
	}
	collect(invalid)
	// The causes come in no fixed order, so the problems are sorted by field to give the same
	// message on every run.
	slices.Sort(problems)
	list := &placedList{text: strings.Join(problems, "; ")}
	for _, problem := range problems {
		list.items = append(list.items, where[problem])
	}
	return list
}

// kubernetesFormats makes the compiler check the formats of a schema as Kubernetes checks them, so
// that one run finds a wrong format together with the other schema problems. Kubernetes checks
// only the formats that k8s.io/kube-openapi knows, and only on text; it ignores the others. The
// compiler checks "regex" in its own way and cannot be told otherwise, so that format is taken out
// of the schema, which is a copy.
func kubernetesFormats(compiler *jsonschema.Compiler, document any) {
	compiler.AssertFormat()
	for _, name := range schemaFormats(document) {
		compiler.RegisterFormat(&jsonschema.Format{Name: name, Validate: func(value any) error {
			text, ok := value.(string)
			if !ok || !strfmt.Default.ContainsName(name) || strfmt.Default.Validates(name, text) {
				return nil
			}
			return errors.New("the Kubernetes API server would reject it")
		}})
	}
}

// schemaFormats returns the formats in a schema and in the schemas inside it. It follows only the
// keywords that hold schemas, so that a value in enum or default that has a format key is left alone.
func schemaFormats(schema any) []string {
	var found []string
	var walk func(schema any)
	walk = func(schema any) {
		object, ok := schema.(map[string]any)
		if !ok {
			return
		}
		if format, ok := object["format"].(string); ok {
			if format == "regex" {
				delete(object, "format")
			} else if !slices.Contains(found, format) {
				found = append(found, format)
			}
		}
		for _, key := range []string{"properties", "patternProperties", "$defs", "definitions"} {
			if schemas, ok := object[key].(map[string]any); ok {
				for _, next := range schemas {
					walk(next)
				}
			}
		}
		for _, key := range []string{"items", "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames"} {
			walk(object[key])
		}
		for _, key := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
			if list, ok := object[key].([]any); ok {
				for _, next := range list {
					walk(next)
				}
			}
		}
	}
	walk(schema)
	return found
}

// jsonValue turns a decoded YAML value into the form that jsonschema validates.
func jsonValue(value any) (any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(data))
}
