//go:build slim

// Package kube, built with the tag slim, has the same API as the normal build but runs no code of
// the Kubernetes API server, so a program that uses it stays small, such as the WebAssembly build
// for web browsers. New only reads the schemas. Validate fills in defaults and checks formats and
// the unique items of lists of type set and map, with the small code in checks.go, which gives
// the same results and messages as Kubernetes. UncheckedRules lists the CEL rules that are not
// checked, and UncheckedFormats the formats inside anyOf, oneOf and not. SkippedChecks lists every
// check that this build does not run.
package kube

import (
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/util/json"
)

// slim is true in the build that runs no Kubernetes API server code.
const slim = true

// Validator holds the schemas of one API. In this build it checks only defaults, formats and
// lists of type set and map.
type Validator struct {
	versions map[string]*slimVersion
}

type slimVersion struct {
	schema    map[string]any
	shape     *shape
	unchecked []FormatAt
}

// New reads the schemas of the API. It does not check them as the API server does.
func New(api API) (*Validator, error) {
	validator := &Validator{versions: map[string]*slimVersion{}}
	for _, version := range api.Versions {
		// Read numbers as Kubernetes does: whole numbers in defaults become int64.
		var schema map[string]any
		if err := json.Unmarshal(version.Schema, &schema); err != nil {
			return nil, fmt.Errorf("version %s: openAPIV3Schema: %w", version.Name, err)
		}
		if schema == nil {
			return nil, fmt.Errorf("version %s has no schema", version.Name)
		}
		read := &slimVersion{schema: schema}
		read.shape = readShape(schema, "", &read.unchecked)
		validator.versions[version.Name] = read
	}
	return validator, nil
}

// Has reports whether the Validator knows a version.
func (v *Validator) Has(version string) bool {
	return v.versions[version] != nil
}

// TransitionRules returns nil: this build does not compile CEL rules, so it cannot tell which ones
// use oldSelf. UncheckedRules lists every rule instead.
func (v *Validator) TransitionRules(version string) []TransitionRule {
	return nil
}

// UncheckedRules returns every CEL rule of a version, because this build checks none of them.
func (v *Validator) UncheckedRules(version string) []TransitionRule {
	checked := v.versions[version]
	if checked == nil {
		return nil
	}
	var found []TransitionRule
	rules(checked.schema, "", &found)
	return found
}

// UncheckedFormats returns the formats of a version inside anyOf, oneOf and not, which this build
// does not check.
func (v *Validator) UncheckedFormats(version string) []FormatAt {
	if checked := v.versions[version]; checked != nil {
		return checked.unchecked
	}
	return nil
}

// Validate checks a resource, given as JSON, as the API server checks it when it is created, but
// only for formats and for unique items in lists of type set and map. Like the API server, it
// first fills in defaults, on a copy. Each problem is one message, as Kubernetes writes it.
func (v *Validator) Validate(version string, resource []byte) ([]string, error) {
	checked := v.versions[version]
	if checked == nil {
		return nil, fmt.Errorf("no schema for version %s", version)
	}
	// Read numbers as Kubernetes does: whole numbers become int64, not float64.
	object := map[string]any{}
	if err := json.Unmarshal(resource, &object); err != nil {
		return nil, err
	}
	pruneNulls(object, checked.shape)
	fillDefaults(object, checked.shape)
	var problems []string
	for _, err := range append(formatErrors(checked.shape, "", object), listErrors(nil, checked.shape, object)...) {
		problems = append(problems, err.Error())
	}
	return problems, nil
}

// rules finds the x-kubernetes-validations rules in a schema. Paths are written as in the normal
// build: fields joined with '.', [*] for the items of a list or the values of a map.
func rules(schema map[string]any, path string, found *[]TransitionRule) {
	if schema == nil {
		return
	}
	if list, ok := schema["x-kubernetes-validations"].([]any); ok {
		where := path
		if where == "" {
			where = "(root)"
		}
		for _, item := range list {
			fields, _ := item.(map[string]any)
			if rule, ok := fields["rule"].(string); ok {
				message, _ := fields["message"].(string)
				*found = append(*found, TransitionRule{Path: where, Rule: rule, Message: message})
			}
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			next := name
			if path != "" {
				next = path + "." + name
			}
			property, _ := properties[name].(map[string]any)
			rules(property, next, found)
		}
	}
	items, _ := schema["items"].(map[string]any)
	rules(items, path+"[*]", found)
	additional, _ := schema["additionalProperties"].(map[string]any)
	rules(additional, path+"[*]", found)
}
