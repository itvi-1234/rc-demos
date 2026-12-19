//go:build !slim

package kube

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	apiextensionsinternal "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	structurallisttype "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	apiservervalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/cel/environment"
	"k8s.io/kube-openapi/pkg/validation/spec"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
)

// The tests in this file compare the code in checks.go, which the build with the tag slim uses,
// with the Kubernetes functions that the normal build uses.

// knownFormats returns the names of the formats that k8s.io/kube-openapi knows. The registry has
// no list method, so the test reads its unexported list.
func knownFormats(t *testing.T) []string {
	t.Helper()
	data := reflect.ValueOf(strfmt.Default).Elem().FieldByName("data")
	if !data.IsValid() || data.Len() == 0 {
		t.Fatal("cannot read the formats of strfmt.Default")
	}
	var names []string
	for i := range data.Len() {
		names = append(names, data.Index(i).FieldByName("OrigName").String())
	}
	return names
}

// TestKubernetesSupportsKnownFormats checks the rule of checkedFormat: Kubernetes supports every
// format that kube-openapi knows on text, and drops formats on other types.
func TestKubernetesSupportsKnownFormats(t *testing.T) {
	version := environment.DefaultCompatibilityVersion()
	names := knownFormats(t)
	if len(names) < 20 {
		t.Fatalf("only %d formats: %v", len(names), names)
	}
	for _, name := range names {
		for _, kind := range []string{"", "string", "integer", "number", "object", "array", "boolean"} {
			schema := &spec.Schema{SchemaProps: spec.SchemaProps{Format: name}}
			if kind != "" {
				schema.Type = spec.StringOrArray{kind}
			}
			kept := len(apiservervalidation.GetUnrecognizedFormats(schema, version)) == 0
			want := map[string]any{"format": name}
			if kind != "" {
				want["type"] = kind
			}
			if checked := checkedFormat(want) != ""; checked != kept {
				t.Errorf("format %s on type %q: Kubernetes keeps it %v, checkedFormat %v", name, kind, kept, checked)
			}
		}
	}
	// Formats of numbers are kept, but kube-openapi does not check them.
	for _, name := range []string{"int32", "int64", "float", "double"} {
		if strfmt.Default.ContainsName(name) || checkedFormat(map[string]any{"type": "integer", "format": name}) != "" {
			t.Errorf("format %s is checked", name)
		}
	}
}

// formatSamples are texts that some formats accept and others reject.
var formatSamples = []string{
	"", "x", "example", "UPPER", "my-name", "a.b.c", "-bad-", strings.Repeat("a", 64),
	"2026-01-01", "2026-13-01", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00.5+02:00", "2026-01-01 00:00:00",
	"1h", "1h30m", "5 days", "PT5M", "1x",
	"192.0.2.1", "300.0.0.1", "2001:db8::1", "192.0.2.0/24", "192.0.2.0/33",
	"user@example.com", "User <user@example.com>", "@example.com", "example.com", "a_b.example.com",
	"https://example.com/a?b=c", "/relative", "not a uri",
	"00000000-0000-4000-8000-000000000000", "00000000-0000-3000-8000-000000000000", "00000000-0000-5000-8000-000000000000", "00000000000040008000000000000000",
	"ZXhhbXBsZQ==", "ZXhhbXBsZQ", "not base64!",
	"01:23:45:67:89:ab", "01-23-45-67-89-AB", "#fff", "#ffffff", "fff", "#ggg", "rgb(1,2,3)", "rgb(1, 2, 300)",
	"978-0321751041", "0321751043", "123-45-6789", "4111111111111111", "4111 1111 1111 1111",
	"507f1f77bcf86cd799439011", "507f1f77bcf86cd79943901",
}

// formatSchema has one field for each known format, at the top, in a list, as map values and in
// allOf, and fields whose format Kubernetes does not check.
func formatSchema(names []string) map[string]any {
	properties := map[string]any{
		"unknownFormat": map[string]any{"type": "string", "format": "no-such-format"},
		"intFormat":     map[string]any{"type": "string", "format": "int32"},
		"intOrString":   map[string]any{"x-kubernetes-int-or-string": true, "format": "date"},
		"noType":        map[string]any{"format": "ipv4"},
		"allOf": map[string]any{"type": "string", "format": "hostname", "allOf": []any{
			map[string]any{"format": "ipv4"}, map[string]any{"format": "date-time"},
		}},
		"nested": map[string]any{"type": "object", "allOf": []any{
			map[string]any{"properties": map[string]any{"a": map[string]any{"format": "uuid"}}},
		}, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
	}
	for _, name := range names {
		properties["f-"+name] = map[string]any{"type": "string", "format": name}
		properties["list-"+name] = map[string]any{"type": "array", "items": map[string]any{"type": "string", "format": name}}
		properties["map-"+name] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string", "format": name}}
	}
	return map[string]any{"type": "object", "properties": map[string]any{
		"spec":     map[string]any{"type": "object", "properties": properties},
		"topLevel": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string", "format": "date"}},
	}}
}

// formatObject sets every field of formatSchema to one text.
func formatObject(names []string, text string) map[string]any {
	spec := map[string]any{
		"unknownFormat": text, "intFormat": text, "intOrString": text, "noType": text, "allOf": text,
		"nested": map[string]any{"a": text},
	}
	for _, name := range names {
		spec["f-"+name] = text
		spec["list-"+name] = []any{"example", text}
		spec["map-"+name] = map[string]any{"k.ey": text, "other": "example"}
	}
	return map[string]any{"spec": spec, "topLevel": map[string]any{"k": text}}
}

// internalSchema turns a schema into the internal type of the API server.
func internalSchema(t *testing.T, schema map[string]any) *apiextensionsinternal.JSONSchemaProps {
	t.Helper()
	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	v1 := &apiextensionsv1.JSONSchemaProps{}
	if err := json.Unmarshal(data, v1); err != nil {
		t.Fatal(err)
	}
	internal := &apiextensionsinternal.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v1, internal, nil); err != nil {
		t.Fatal(err)
	}
	return internal
}

// shapeOf reads a schema as the slim build reads it: from JSON.
func shapeOf(t *testing.T, schema map[string]any) (*shape, []FormatAt) {
	t.Helper()
	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var read map[string]any
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatal(err)
	}
	var unchecked []FormatAt
	return readShape(read, "", &unchecked), unchecked
}

func messages(errs field.ErrorList) []string {
	var out []string
	for _, err := range errs {
		out = append(out, err.Error())
	}
	slices.Sort(out)
	return out
}

func TestFormatErrorsMatchKubernetes(t *testing.T) {
	names := knownFormats(t)
	schema := formatSchema(names)
	validator, _, err := apiservervalidation.NewSchemaValidator(internalSchema(t, schema))
	if err != nil {
		t.Fatal(err)
	}
	read, unchecked := shapeOf(t, schema)
	if len(unchecked) != 0 {
		t.Errorf("unchecked formats: %v", unchecked)
	}
	rejected := 0
	for _, text := range formatSamples {
		object := formatObject(names, text)
		want := messages(apiservervalidation.ValidateCustomResource(nil, object, validator))
		got := messages(formatErrors(read, "", object))
		if !slices.Equal(got, want) {
			t.Errorf("text %q:\ngot  %q\nwant %q", text, got, want)
		}
		rejected += len(want)
	}
	if rejected < len(formatSamples)*len(names) {
		t.Errorf("only %d problems; the samples do not test enough", rejected)
	}
}

// TestUncheckedFormats checks that the formats inside anyOf, oneOf and not are listed.
func TestUncheckedFormats(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"spec": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"type": "string", "anyOf": []any{map[string]any{"format": "ipv4"}, map[string]any{"format": "ipv6"}}},
			"b": map[string]any{"type": "array", "items": map[string]any{"type": "string", "not": map[string]any{"format": "date"}}},
			"c": map[string]any{"type": "object", "oneOf": []any{map[string]any{"properties": map[string]any{"d": map[string]any{"format": "uuid"}}}}},
			"e": map[string]any{"type": "string", "format": "byte"},
		},
	}}}
	_, got := shapeOf(t, schema)
	want := []FormatAt{{"spec.a", "ipv4"}, {"spec.a", "ipv6"}, {"spec.b[*]", "date"}, {"spec.c.d", "uuid"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// defaultsSchema has defaults at many places, and fields that are nullable or not.
const defaultsSchema = `{
  "type": "object",
  "properties": {
    "spec": {
      "type": "object",
      "properties": {
        "size": {"type": "integer", "default": 3},
        "name": {"type": "string"},
        "maybe": {"type": "string", "nullable": true, "default": "m"},
        "maybeNoDefault": {"type": "string", "nullable": true},
        "mode": {"type": "string", "default": "fast"},
        "template": {"type": "object", "default": {"a": 1, "b": [1, 2.5, {"c": "d"}]}, "properties": {"a": {"type": "integer"}, "b": {"type": "array", "items": {"x-kubernetes-preserve-unknown-fields": true}}}},
        "ports": {
          "type": "array",
          "items": {"type": "object", "default": {"port": 1}, "properties": {
            "port": {"type": "integer"},
            "protocol": {"type": "string", "default": "TCP"}
          }}
        },
        "labels": {"type": "object", "additionalProperties": {"type": "string", "default": "none"}},
        "groups": {"type": "object", "additionalProperties": {"type": "object", "properties": {"level": {"type": "number", "default": 0.5}}}}
      }
    }
  }
}`

func TestDefaultsMatchKubernetes(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal([]byte(defaultsSchema), &schema); err != nil {
		t.Fatal(err)
	}
	structural, err := structuralschema.NewStructural(internalSchema(t, schema))
	if err != nil {
		t.Fatal(err)
	}
	read, _ := shapeOf(t, schema)
	for _, spec := range []string{
		`{}`,
		`{"size": 5, "mode": "slow", "template": {"a": 2}}`,
		`{"size": null, "name": null, "maybe": null, "maybeNoDefault": null, "mode": null, "template": null}`,
		`{"ports": [{"port": 80}, {"port": 81, "protocol": "UDP"}, null, {}]}`,
		`{"labels": {"a": "b", "c": null}, "groups": {"g": {}, "h": {"level": 2}, "i": null}}`,
		`{"unknown": null, "other": {"x": null}}`,
	} {
		var want, got map[string]any
		for _, target := range []*map[string]any{&want, &got} {
			if err := json.Unmarshal([]byte(`{"spec": `+spec+`}`), target); err != nil {
				t.Fatal(err)
			}
		}
		structuraldefaulting.PruneNonNullableNullsWithoutDefaults(want, structural)
		structuraldefaulting.Default(want, structural)
		pruneNulls(got, read)
		fillDefaults(got, read)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("spec %s:\ngot  %v\nwant %v", spec, got, want)
		}
	}
}

// listsSchema has lists of type set and map, also in lists and as map values.
const listsSchema = `{
  "type": "object",
  "properties": {
    "spec": {
      "type": "object",
      "properties": {
        "tags": {"type": "array", "x-kubernetes-list-type": "set", "items": {"x-kubernetes-preserve-unknown-fields": true}},
        "ports": {"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": ["port"], "items": {"type": "object", "properties": {
          "port": {"x-kubernetes-preserve-unknown-fields": true},
          "names": {"type": "array", "x-kubernetes-list-type": "set", "items": {"type": "string"}}
        }}},
        "routes": {"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": ["host", "path"], "items": {"type": "object", "properties": {
          "host": {"type": "string"}, "path": {"type": "string"}, "weight": {"type": "integer"}
        }}},
        "byZone": {"type": "object", "additionalProperties": {"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": ["name"], "items": {"type": "object", "properties": {"name": {"type": "string"}}}}},
        "matrix": {"type": "array", "items": {"type": "array", "x-kubernetes-list-type": "set", "items": {"type": "integer"}}},
        "atomic": {"type": "array", "x-kubernetes-list-type": "atomic", "items": {"type": "string"}}
      }
    }
  }
}`

func TestListErrorsMatchKubernetes(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal([]byte(listsSchema), &schema); err != nil {
		t.Fatal(err)
	}
	structural, err := structuralschema.NewStructural(internalSchema(t, schema))
	if err != nil {
		t.Fatal(err)
	}
	read, _ := shapeOf(t, schema)
	rejected := 0
	for _, spec := range []string{
		`{}`,
		`{"tags": ["a", "b", "a", "a", 1, 1.0, 1, true, true, null, null, {"a": 1}, {"a": 1}, [1], [1], {"a": 1.5}]}`,
		`{"ports": [{"port": 80}, {"port": 81}, {"port": 80}, {"port": 80}, {"port": "80"}, {"port": 80.0}, {}, {}, null, {"port": {"a": 1}}, {"port": {"a": 1}}]}`,
		`{"ports": [{"port": 80}, "not an object"]}`,
		`{"ports": [{"port": 1, "names": ["a", "a"]}, {"port": 2, "names": ["b", "c", "b"]}]}`,
		`{"routes": [{"host": "a", "path": "/"}, {"host": "a", "path": "/x"}, {"host": "a", "path": "/", "weight": 2}, {"host": "a"}, {"host": "a"}, null, {}]}`,
		`{"byZone": {"z1": [{"name": "a"}, {"name": "a"}], "z2": [{"name": "a"}, {"name": "b"}]}}`,
		`{"matrix": [[1, 2, 1], [3, 3]]}`,
		`{"atomic": ["a", "a"]}`,
		`{"ports": "not a list", "routes": {"a": 1}}`,
	} {
		var object map[string]any
		if err := json.Unmarshal([]byte(`{"spec": `+spec+`}`), &object); err != nil {
			t.Fatal(err)
		}
		want := messages(structurallisttype.ValidateListSetsAndMaps(nil, structural, object))
		got := messages(listErrors(nil, read, object))
		if !slices.Equal(got, want) {
			t.Errorf("spec %s:\ngot  %q\nwant %q", spec, got, want)
		}
		rejected += len(want)
	}
	if rejected < 10 {
		t.Errorf("only %d problems; the cases do not test enough", rejected)
	}
}

// TestMustValidateAllSchemas checks the allOf message against kube-openapi, with a schema whose
// allOf fails.
func TestMustValidateAllSchemas(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"a": map[string]any{"type": "string", "allOf": []any{map[string]any{"format": "ipv4"}}},
	}}
	validator, _, err := apiservervalidation.NewSchemaValidator(internalSchema(t, schema))
	if err != nil {
		t.Fatal(err)
	}
	got := messages(apiservervalidation.ValidateCustomResource(nil, map[string]any{"a": "x"}, validator))
	want := fmt.Sprintf(mustValidateAllSchemas, "a", ". None validated")
	if !slices.ContainsFunc(got, func(message string) bool { return strings.HasSuffix(message, want) }) {
		t.Errorf("got %q, want a message that ends with %q", got, want)
	}
}
