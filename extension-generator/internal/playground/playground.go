// Package playground runs extension-generator and extension-adapter on text in memory, for the
// browser build in the folder wasm. It reads and writes no files: inputs, generated files and
// Profiles are strings, and generated files are keyed by the same relative paths that
// extension-generator writes below --out.
//
// The js/wasm main only turns JavaScript values into these types and back, so everything here
// runs and is tested on the host too.
package playground

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing/fstest"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// Input is one input file: a Kratix Promise, a Crossplane v2 XRD or a CustomResourceDefinition.
type Input struct {
	Name string // shown in messages
	Data string
}

// GenerateOptions are the options of extension-generator.
type GenerateOptions struct {
	IDPrefix string   // --id-prefix, required
	Kind     string   // --kind
	Version  string   // --version
	Renames  []string // --rename values, such as type=networkType
}

// Extension is one generated extension.
type Extension struct {
	ID             string
	Kind           string // the Condition kind
	Version        string
	InterfaceTypes []string
	Files          map[string]string // its three files, by path below --out
	// StarterType is the interface type of the Condition in StarterProfile: the storage version of
	// the API, else the newest served version that is not deprecated, else the first one.
	StarterType string
	// StarterProfile is a Profile with one Condition of this kind and StarterType, with every
	// required field filled in, that Adapt accepts unchanged. The optional fields under
	// interface are comments, and Adapt also accepts the Profile with any one of them uncommented.
	// That holds for the checks of this build: the slim build runs no CEL rules, so it leaves out a
	// field with its own rules, but a rule that compares fields can still reject a value.
	StarterProfile string
	// Links are the source links of each file in Files, by the same paths: which lines of the
	// input each line came from. Every file has an entry, which may be empty.
	Links map[string][]sourcemap.Link
}

// GenerateResult is what Generate produced.
type GenerateResult struct {
	Extensions []Extension
	Files      map[string]string // the files of every extension, by path below --out
	Warnings   []string
}

// fieldNames turns the flag names in messages into the names of the fields on the playground
// page, which has no flags.
var fieldNames = strings.NewReplacer(
	"--id-prefix", "Extension ID prefix",
	"--version", "Version",
	"--kind", "Kind",
	"--namespace", "Namespace",
	"--rename", "rename",
)

// withFieldNames returns err with the flag names in its message replaced by field names.
func withFieldNames(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(fieldNames.Replace(err.Error()))
}

// Generate runs extension-generator on the inputs. Messages name the options as the playground
// page does, such as Version instead of --version.
func Generate(inputs []Input, options GenerateOptions) (GenerateResult, error) {
	result, err := generateFiles(inputs, options)
	return result, withFieldNames(err)
}

func generateFiles(inputs []Input, options GenerateOptions) (GenerateResult, error) {
	var read []generate.Input
	for _, input := range inputs {
		read = append(read, generate.Input{Name: input.Name, Data: []byte(input.Data)})
	}
	generateOptions := generate.Options{IDPrefix: options.IDPrefix, Kind: options.Kind, Version: options.Version, Links: true}
	for _, value := range options.Renames {
		rename, err := generate.ParseRename(value)
		if err != nil {
			return GenerateResult{}, err
		}
		generateOptions.Renames = append(generateOptions.Renames, rename)
	}
	generated, err := generate.Generate(read, generateOptions)
	if err != nil {
		return GenerateResult{}, err
	}
	result := GenerateResult{Files: map[string]string{}, Warnings: generated.Warnings}
	for _, extension := range generated.Extensions {
		files := map[string]string{}
		for name, data := range extension.Files() {
			files[name] = string(data)
			result.Files[name] = string(data)
		}
		definition, err := readDefinition(files, extension.Path)
		if err != nil {
			return GenerateResult{}, err
		}
		starter, err := StarterProfile(files, extension.Path, extension.StarterType)
		if err != nil {
			return GenerateResult{}, fmt.Errorf("%s: starter Profile: %w", extension.ID, err)
		}
		links := map[string][]sourcemap.Link{}
		for name := range files {
			links[name] = extension.Links[name]
		}
		result.Extensions = append(result.Extensions, Extension{
			ID: extension.ID, Kind: extension.Kind, Version: definition.Metadata.Version,
			InterfaceTypes: definition.interfaceTypes(extension.Kind), Files: files,
			StarterType: extension.StarterType, StarterProfile: starter, Links: links,
		})
	}
	return result, nil
}

// AdaptOptions are the options of extension-adapter.
type AdaptOptions struct {
	Namespace string // --namespace
}

// Written is one platform resource that Adapt wrote.
type Written struct {
	Condition  string // the Condition name, or conditions[<index>] when it has none
	APIVersion string
	Kind       string
	Name       string
}

// AdaptResult is what Adapt produced.
type AdaptResult struct {
	Resources string // every resource as one multi-document YAML stream
	Written   []Written
	Skipped   []string
	Notes     []string
	// Links are the source links of Resources: which lines of the Profile and of each adapter.yaml
	// (by its path in files) each line came from.
	Links []sourcemap.Link
	// Problems are the problems of an error about the Profile, in the order of the message, and
	// the lines each one is about. Adapt returns them together with the error.
	Problems []adapt.Problem
}

// Adapt runs extension-adapter on a Profile, with the files that Generate returned as the catalog.
// Messages name the options as the playground page does, such as Namespace instead of --namespace.
// When the error is about the Profile, the result has its Problems.
func Adapt(profile string, files map[string]string, options AdaptOptions) (AdaptResult, error) {
	result, err := adaptProfile(profile, files, options)
	var problems *adapt.Error
	if errors.As(err, &problems) {
		result = AdaptResult{Problems: problems.Problems}
	}
	return result, withFieldNames(err)
}

// loadCatalog reads the generated files as the catalog of extension-adapter.
func loadCatalog(files map[string]string) (*adapt.Catalog, error) {
	catalog := fstest.MapFS{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("file name %q is not a relative path such as group/kind/version/adapter.yaml", name)
		}
		catalog[name] = &fstest.MapFile{Data: []byte(files[name]), Mode: 0o644}
	}
	return adapt.LoadCatalogFS(catalog)
}

func adaptProfile(profile string, files map[string]string, options AdaptOptions) (AdaptResult, error) {
	loaded, err := loadCatalog(files)
	if err != nil {
		return AdaptResult{}, err
	}
	adapted, err := adapt.Adapt("profile", []byte(profile), loaded, adapt.Options{Namespace: options.Namespace, Links: true})
	if err != nil {
		return AdaptResult{}, err
	}
	result := AdaptResult{Resources: string(adapted.Data), Skipped: adapted.Skipped, Notes: adapted.Notes, Links: adapted.Links}
	for _, resource := range adapted.Resources {
		result.Written = append(result.Written, Written{Condition: resource.Condition, APIVersion: resource.APIVersion, Kind: resource.Kind, Name: resource.Name})
	}
	return result, nil
}

// SkippedChecks lists, in plain English, the Kubernetes API server checks that this build does not
// run. It is empty in the normal build and lists every such check in the build with the tag slim.
func SkippedChecks() []string {
	var skipped []string
	for _, check := range kube.SkippedChecks() {
		skipped = append(skipped, string(check))
	}
	return skipped
}

// definition is the part of an extension definition that the playground reads.
type definition struct {
	Metadata struct {
		ID      string `yaml:"id"`
		Version string `yaml:"version"`
	} `yaml:"metadata"`
	Spec struct {
		InterfaceTypes []struct {
			Name       string `yaml:"name"`
			TargetKind string `yaml:"targetKind"`
		} `yaml:"interfaceTypes"`
		Schemas []struct {
			AppliesToKind          string    `yaml:"appliesToKind"`
			AppliesToInterfaceType string    `yaml:"appliesToInterfaceType"`
			Schema                 yaml.Node `yaml:"schema"`
		} `yaml:"schemas"`
	} `yaml:"spec"`
}

func readDefinition(files map[string]string, path string) (*definition, error) {
	data, ok := files[path]
	if !ok {
		return nil, fmt.Errorf("no file %s", path)
	}
	read := &definition{}
	if err := yaml.Unmarshal([]byte(data), read); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return read, nil
}

// interfaceTypes returns the interface types of a kind, in the order of the definition.
func (d *definition) interfaceTypes(kind string) []string {
	types := []string{}
	for _, item := range d.Spec.InterfaceTypes {
		if item.TargetKind == kind {
			types = append(types, item.Name)
		}
	}
	return types
}
