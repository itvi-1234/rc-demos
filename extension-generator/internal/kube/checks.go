package kube

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	openapierrors "k8s.io/kube-openapi/pkg/validation/errors"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
)

// This file holds the checks that the build with the tag slim runs with its own small code,
// because the Kubernetes packages that run them would make the browser build much bigger: defaults,
// formats and the unique items of lists of type set and map. Each function follows one function of
// the Kubernetes API server, named in its comment, and returns the same messages. The tests of the
// normal build (checks_test.go) compare them with the Kubernetes functions. The normal build does
// not use this code; it runs the Kubernetes functions themselves.

// shape is the part of an openAPIV3Schema that these checks read.
type shape struct {
	format       string // a format that Kubernetes checks on text, or ""
	nullable     bool
	defaultValue any // nil when the schema has no default
	properties   map[string]*shape
	additional   *shape // additionalProperties, when it is a schema
	items        *shape
	allOf        []*shape
	listType     string // x-kubernetes-list-type
	mapKeys      []string
}

// FormatAt is a format of a field, such as date-time on spec.start.
type FormatAt struct {
	Path   string // fields joined with '.', [*] for the items of a list or the values of a map
	Format string
}

// readShape reads a schema that was read with k8s.io/apimachinery/pkg/util/json, as Kubernetes
// reads it, so that whole numbers in defaults are int64. It adds the formats inside anyOf, oneOf
// and not to unchecked, because these checks do not evaluate those keywords.
func readShape(schema map[string]any, path string, unchecked *[]FormatAt) *shape {
	if schema == nil {
		return nil
	}
	s := &shape{format: checkedFormat(schema)}
	s.nullable, _ = schema["nullable"].(bool)
	s.defaultValue = schema["default"]
	s.listType, _ = schema["x-kubernetes-list-type"].(string)
	if keys, ok := schema["x-kubernetes-list-map-keys"].([]any); ok {
		for _, key := range keys {
			if name, ok := key.(string); ok {
				s.mapKeys = append(s.mapKeys, name)
			}
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		s.properties = map[string]*shape{}
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[name].(map[string]any)
			if property == nil {
				property = map[string]any{}
			}
			s.properties[name] = readShape(property, joinPath(path, name), unchecked)
		}
	}
	if additional, ok := schema["additionalProperties"].(map[string]any); ok {
		s.additional = readShape(additional, path+"[*]", unchecked)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		s.items = readShape(items, path+"[*]", unchecked)
	}
	if list, ok := schema["allOf"].([]any); ok {
		for _, item := range list {
			branch, _ := item.(map[string]any)
			if branch == nil {
				branch = map[string]any{}
			}
			s.allOf = append(s.allOf, readShape(branch, path, unchecked))
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		list, _ := schema[keyword].([]any)
		for _, item := range list {
			branch, _ := item.(map[string]any)
			formats(branch, path, unchecked)
		}
	}
	not, _ := schema["not"].(map[string]any)
	formats(not, path, unchecked)
	return s
}

// checkedFormat returns the format of a schema if Kubernetes checks it, or "". Kubernetes keeps
// only the formats that it supports on a schema of type string or without a type, and then checks
// a format that k8s.io/kube-openapi knows on a value that is text. See
// StripUnsupportedFormatsPostProcessorForVersion in k8s.io/apiextensions-apiserver and
// formatValidator in k8s.io/kube-openapi. The tests check that Kubernetes supports every format
// that kube-openapi knows.
func checkedFormat(schema map[string]any) string {
	format, _ := schema["format"].(string)
	kind, _ := schema["type"].(string)
	if format == "" || (kind != "" && kind != "string") || !strfmt.Default.ContainsName(format) {
		return ""
	}
	return format
}

// formats adds every format in a schema that Kubernetes checks to found.
func formats(schema map[string]any, path string, found *[]FormatAt) {
	if schema == nil {
		return
	}
	if format := checkedFormat(schema); format != "" {
		where := path
		if where == "" {
			where = "(root)"
		}
		*found = append(*found, FormatAt{Path: where, Format: format})
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[name].(map[string]any)
			formats(property, joinPath(path, name), found)
		}
	}
	for _, key := range []string{"additionalProperties", "items"} {
		next, _ := schema[key].(map[string]any)
		formats(next, path+"[*]", found)
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		list, _ := schema[keyword].([]any)
		for _, item := range list {
			branch, _ := item.(map[string]any)
			formats(branch, path, found)
		}
	}
	not, _ := schema["not"].(map[string]any)
	formats(not, path, found)
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func (s *shape) property(name string) *shape {
	if s == nil {
		return nil
	}
	if property, ok := s.properties[name]; ok {
		return property
	}
	return s.additional
}

// pruneNulls removes the nulls that a schema does not allow and that have no default, as
// PruneNonNullableNullsWithoutDefaults in k8s.io/apiextensions-apiserver does.
func pruneNulls(x any, s *shape) {
	switch x := x.(type) {
	case map[string]any:
		for k, v := range x {
			schema := s.property(k)
			if v == nil && schema != nil && !schema.nullable && schema.defaultValue == nil {
				delete(x, k)
			} else {
				pruneNulls(v, schema)
			}
		}
	case []any:
		var schema *shape
		if s != nil {
			schema = s.items
		}
		for i := range x {
			pruneNulls(x[i], schema)
		}
	}
}

func nonNullableNull(x any, s *shape) bool {
	return x == nil && s != nil && !s.nullable
}

// fillDefaults fills in the defaults of a schema, as Default in k8s.io/apiextensions-apiserver
// does.
func fillDefaults(x any, s *shape) {
	if s == nil {
		return
	}
	switch x := x.(type) {
	case map[string]any:
		for k, property := range s.properties {
			if property.defaultValue == nil {
				continue
			}
			if value, found := x[k]; !found || nonNullableNull(value, property) {
				x[k] = deepCopy(property.defaultValue)
			}
		}
		for k := range x {
			if property, found := s.properties[k]; found {
				fillDefaults(x[k], property)
			} else if s.additional != nil {
				if nonNullableNull(x[k], s.additional) {
					x[k] = deepCopy(s.additional.defaultValue)
				}
				fillDefaults(x[k], s.additional)
			}
		}
	case []any:
		for i := range x {
			if nonNullableNull(x[i], s.items) {
				x[i] = deepCopy(s.items.defaultValue)
			}
			fillDefaults(x[i], s.items)
		}
	}
}

func deepCopy(x any) any {
	switch x := x.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = deepCopy(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = deepCopy(v)
		}
		return out
	}
	return x
}

// mustValidateAllSchemas is the message of k8s.io/kube-openapi when a value fails a schema of
// allOf (MustValidateAllSchemasError). The tests compare it with the message of Kubernetes.
const mustValidateAllSchemas = "%q must validate all the schemas (allOf)%s"

// formatErrors checks the formats of a value, as the OpenAPI schema validator of Kubernetes does
// (SchemaValidator in k8s.io/kube-openapi and ValidateCustomResource in
// k8s.io/apiextensions-apiserver): at the value itself, in each schema of allOf, and in its
// properties, map values and list items. path is written as kube-openapi writes it.
func formatErrors(s *shape, path string, value any) field.ErrorList {
	if s == nil || value == nil {
		return nil
	}
	var errs field.ErrorList
	if len(s.allOf) > 0 {
		valid := 0
		for _, branch := range s.allOf {
			branchErrs := formatErrors(branch, path, value)
			if len(branchErrs) == 0 {
				valid++
			}
			errs = append(errs, branchErrs...)
		}
		if valid != len(s.allOf) {
			more := ""
			if valid == 0 {
				more = ". None validated"
			}
			errs = append(errs, field.Invalid(nil, "", fmt.Sprintf(mustValidateAllSchemas, path, more)))
		}
	}
	switch value := value.(type) {
	case string:
		if s.format != "" && !strfmt.Default.Validates(s.format, value) {
			err := openapierrors.InvalidType(path, "body", s.format, value)
			var errPath *field.Path
			if path != "" && path != "." {
				errPath = errPath.Child(strings.TrimPrefix(path, "."))
			}
			errs = append(errs, field.TypeInvalid(errPath, value, err.Error()))
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			if property, ok := s.properties[key]; ok {
				errs = append(errs, formatErrors(property, joinPath(path, key), value[key])...)
			} else if s.additional != nil {
				errs = append(errs, formatErrors(s.additional, path+"."+key, value[key])...)
			}
		}
	case []any:
		for i, item := range value {
			errs = append(errs, formatErrors(s.items, fmt.Sprintf("%s[%d]", path, i), item)...)
		}
	}
	return errs
}

// listErrors checks that the items of lists of type set are unique, and the keys of the items of
// lists of type map, as ValidateListSetsAndMaps in k8s.io/apiextensions-apiserver does.
func listErrors(path *field.Path, s *shape, object map[string]any) field.ErrorList {
	if s == nil || object == nil {
		return nil
	}
	var errs field.ErrorList
	keys := slices.Sorted(maps.Keys(object))
	if s.additional != nil {
		for _, k := range keys {
			errs = append(errs, listValueErrors(path.Key(k), s.additional, object[k])...)
		}
	}
	if s.properties != nil {
		for _, k := range keys {
			if property, ok := s.properties[k]; ok {
				errs = append(errs, listValueErrors(path.Child(k), property, object[k])...)
			}
		}
	}
	return errs
}

func listValueErrors(path *field.Path, s *shape, value any) field.ErrorList {
	switch value := value.(type) {
	case []any:
		return listItemErrors(path, s, value)
	case map[string]any:
		return listErrors(path, s, value)
	}
	return nil
}

func listItemErrors(path *field.Path, s *shape, list []any) field.ErrorList {
	var errs field.ErrorList
	switch s.listType {
	case "set":
		duplicates, err := duplicateItems(path, list)
		if err != nil {
			errs = append(errs, err)
		} else {
			for _, i := range duplicates {
				errs = append(errs, field.Duplicate(path.Index(i), list[i]))
			}
		}
	case "map":
		errs = append(errs, mapItemErrors(path, s, list)...)
	}
	if s.items != nil {
		for i := range list {
			errs = append(errs, listValueErrors(path.Index(i), s.items, list[i])...)
		}
	}
	return errs
}

// duplicateItems returns the index of the second item of each value that appears more than once.
// Lists and objects are compared as JSON, other values as Go values.
func duplicateItems(path *field.Path, list []any) ([]int, *field.Error) {
	if len(list) <= 1 {
		return nil, nil
	}
	scalars := map[any]int{}
	compounds := map[string]int{}
	var duplicates []int
	for i, item := range list {
		switch item.(type) {
		case map[string]any, []any:
			data, err := json.Marshal(item)
			if err != nil {
				return nil, field.Invalid(path.Index(i), item, "internal error")
			}
			compounds[string(data)]++
			if compounds[string(data)] == 2 {
				duplicates = append(duplicates, i)
			}
		default:
			scalars[item]++
			if scalars[item] == 2 {
				duplicates = append(duplicates, i)
			}
		}
	}
	return duplicates, nil
}

// missingKey stands for a map key field that an item does not have.
type missingKey struct{}

func mapItemErrors(path *field.Path, s *shape, list []any) field.ErrorList {
	for i, item := range list {
		if _, ok := item.(map[string]any); item != nil && !ok {
			return field.ErrorList{field.Invalid(path.Index(i), item, "must be an object for an array of list-type map")}
		}
	}
	if len(list) <= 1 {
		return nil
	}
	if len(s.mapKeys) == 1 {
		name := s.mapKeys[0]
		keys := make([]any, 0, len(list))
		for _, item := range list {
			var key any = missingKey{}
			if object, ok := item.(map[string]any); ok {
				if value, found := object[name]; found {
					key = value
				}
			}
			keys = append(keys, key)
		}
		duplicates, err := duplicateItems(path, keys)
		if err != nil {
			return field.ErrorList{err}
		}
		var errs field.ErrorList
		for _, i := range duplicates {
			if keys[i] == (missingKey{}) {
				errs = append(errs, field.Duplicate(path.Index(i), map[string]any{}))
			} else {
				errs = append(errs, field.Duplicate(path.Index(i), map[string]any{name: keys[i]}))
			}
		}
		return errs
	}
	keys := make([]any, 0, len(list))
	for _, item := range list {
		key := map[string]any{}
		if object, ok := item.(map[string]any); ok {
			for _, name := range s.mapKeys {
				if value, found := object[name]; found {
					key[name] = value
				}
			}
		}
		keys = append(keys, key)
	}
	duplicates, err := duplicateItems(path, keys)
	if err != nil {
		return field.ErrorList{err}
	}
	var errs field.ErrorList
	for _, i := range duplicates {
		errs = append(errs, field.Duplicate(path.Index(i), keys[i]))
	}
	return errs
}
