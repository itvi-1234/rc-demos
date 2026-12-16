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
	"path/filepath"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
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
	for _, rename := range a.Renames {
		if rename.InterfaceField == name && slices.Contains(rename.Versions, version) {
			return rename.SpecField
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
	dir      string
	adapters []*Adapter
}

// LoadCatalog reads every adapter.yaml below dir and the extension definition next to it. Any
// problem with any of them is an error.
func LoadCatalog(dir string) (*Catalog, error) {
	catalog := &Catalog{dir: dir}
	ids := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() != generate.AdapterFile {
			return nil
		}
		adapter, err := readAdapter(path)
		if err != nil {
			return err
		}
		if other, ok := ids[adapter.Extension]; ok {
			return fmt.Errorf("%s and %s both describe extension %s", other, path, adapter.Extension)
		}
		ids[adapter.Extension] = path
		catalog.adapters = append(catalog.adapters, adapter)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(catalog.adapters) == 0 {
		return nil, fmt.Errorf("no %s found in %s; write the catalog with extension-generator first", generate.AdapterFile, dir)
	}
	return catalog, nil
}

func readAdapter(path string) (*Adapter, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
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
	if err := adapter.readExtension(filepath.Join(filepath.Dir(path), generate.DefinitionFile)); err != nil {
		return nil, err
	}
	if err := adapter.readKubernetesSchema(filepath.Join(filepath.Dir(path), generate.KubernetesSchemaFile)); err != nil {
		return nil, err
	}
	return adapter, nil
}

// readKubernetesSchema reads the Kubernetes schemas next to adapter.yaml, so that the adapter can
// check each resource as the Kubernetes API server does.
func (a *Adapter) readKubernetesSchema(path string) error {
	data, err := os.ReadFile(path)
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
func (a *Adapter) readExtension(path string) error {
	data, err := os.ReadFile(path)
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
	var collect func(e *jsonschema.ValidationError)
	collect = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			// A copy without causes prints as one line: at '<location>': <problem>.
			leaf := &jsonschema.ValidationError{SchemaURL: e.SchemaURL, InstanceLocation: e.InstanceLocation, ErrorKind: e.ErrorKind}
			problems = append(problems, leaf.Error())
		}
		for _, cause := range e.Causes {
			collect(cause)
		}
	}
	collect(invalid)
	return errors.New(strings.Join(problems, "; "))
}

// jsonValue turns a decoded YAML value into the form that jsonschema validates.
func jsonValue(value any) (any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(data))
}
