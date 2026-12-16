package generate

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// specOf returns the schema of spec in the openAPIV3Schema root. described is false when the root
// does not describe spec. Then the returned schema allows any field if the root keeps unknown
// fields, because Kubernetes keeps whatever spec holds, and else no field.
func specOf(root *yaml.Node) (spec *yaml.Node, described bool, err error) {
	if spec := get(get(root, "properties"), "spec"); spec != nil {
		return spec, true, nil
	}
	spec = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str("type"), str("object")}}
	preserve, err := boolValue(root, "x-kubernetes-preserve-unknown-fields")
	if err != nil {
		return nil, false, err
	}
	if preserve {
		spec.Content = append(spec.Content, str("x-kubernetes-preserve-unknown-fields"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	return spec, false, nil
}

// APISpec is the JSON Schema (draft 2020-12) of spec of one served version of a Promise or XRD.
type APISpec struct {
	Group   string
	Kind    string // the kind as the Promise or XRD names it, such as Redis
	Version string
	Schema  *yaml.Node
}

// SpecSchemas converts the schema of spec of every served version in input with the same
// conversion as the interface schema of an extension, but as it is: nothing is left out and there
// is no type field. It lets a check compare a resource that extension-adapter wrote with the
// platform API itself.
func SpecSchemas(input Input) ([]APISpec, error) {
	sources, _, err := readSources(input.Name, input.Data)
	if err != nil {
		return nil, err
	}
	var specs []APISpec
	for _, found := range sources {
		for _, version := range found.versions {
			where := fmt.Sprintf("%s %s, version %s", found.from, found.name, version.name)
			spec, _, err := specOf(version.schema)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", where, err)
			}
			c := &converter{kind: found.kind, where: where}
			converted, err := c.convert(spec, place{path: "spec"})
			if err != nil {
				return nil, err
			}
			specs = append(specs, APISpec{Group: found.group, Kind: found.kind, Version: version.name, Schema: converted.node()})
		}
	}
	return specs, nil
}

// Plain returns a copy of a YAML value with its aliases and merge keys resolved, as Kubernetes
// reads them, and without comments or styles. Strings such as on or no stay quoted.
func Plain(node *yaml.Node) (*yaml.Node, error) {
	expanded, err := (&expander{left: maxNodes}).expand(node)
	if err != nil {
		return nil, err
	}
	return clone(expanded), nil
}
