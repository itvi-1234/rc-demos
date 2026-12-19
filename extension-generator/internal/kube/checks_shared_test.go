package kube

import (
	"slices"
	"testing"
)

// sharedSchema has formats and lists of type map, and no CEL rules, so that the normal build and
// the build with the tag slim find the same problems in a resource that has no unknown fields.
const sharedSchema = `{
  "type": "object",
  "properties": {
    "spec": {
      "type": "object",
      "properties": {
        "start": {"type": "string", "format": "date-time"},
        "address": {"type": "string", "format": "ipv4"},
        "name": {"type": "string", "format": "k8s-short-name"},
        "key": {"type": "string", "format": "byte"},
        "either": {"type": "string", "anyOf": [{"format": "ipv4"}, {"format": "ipv6"}]},
        "ports": {
          "type": "array",
          "x-kubernetes-list-type": "map",
          "x-kubernetes-list-map-keys": ["port", "protocol"],
          "items": {"type": "object", "required": ["port"], "properties": {
            "port": {"type": "integer"},
            "protocol": {"type": "string", "default": "TCP"}
          }}
        },
        "volumes": {
          "type": "array",
          "x-kubernetes-list-type": "map",
          "x-kubernetes-list-map-keys": ["name"],
          "items": {"type": "object", "required": ["name"], "properties": {
            "name": {"type": "string"},
            "since": {"type": "string", "format": "date"}
          }}
        }
      }
    }
  }
}`

// TestSharedChecks runs in the normal build and in the build with the tag slim. Both must find the
// same problems, with the same messages, for formats and the keys of lists of type map.
func TestSharedChecks(t *testing.T) {
	validator, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(sharedSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		spec string
		want []string
	}{
		{`{"start": "2026-01-01T10:00:00Z", "address": "192.0.2.1", "name": "web", "key": "ZXhhbXBsZQ==", "either": "2001:db8::1"}`, nil},
		{`{"start": "tomorrow"}`, []string{`spec.start: Invalid value: "tomorrow": spec.start in body must be of type date-time: "tomorrow"`}},
		{`{"address": "300.0.0.1", "name": "Web"}`, []string{
			`spec.address: Invalid value: "300.0.0.1": spec.address in body must be of type ipv4: "300.0.0.1"`,
			`spec.name: Invalid value: "Web": spec.name in body must be of type k8s-short-name: "Web"`,
		}},
		{`{"key": "not base64!"}`, []string{`spec.key: Invalid value: "not base64!": spec.key in body must be of type byte: "not base64!"`}},
		{`{"volumes": [{"name": "a", "since": "2026-01-01"}, {"name": "b", "since": "01/01/2026"}]}`, []string{
			`spec.volumes[1].since: Invalid value: "01/01/2026": spec.volumes[1].since in body must be of type date: "01/01/2026"`,
		}},
		{`{"ports": [{"port": 80}, {"port": 80, "protocol": "UDP"}, {"port": 443}]}`, nil},
		{`{"volumes": [{"name": "a"}, {"name": "b"}, {"name": "a"}]}`, []string{`spec.volumes[2]: Duplicate value: {"name":"a"}`}},
		// protocol takes its default, TCP, before the keys are compared.
		{`{"ports": [{"port": 80}, {"port": 80, "protocol": "TCP"}]}`, []string{`spec.ports[1]: Duplicate value: {"port":80,"protocol":"TCP"}`}},
	} {
		resource := `{"apiVersion": "test.example.com/v1", "kind": "Widget", "metadata": {"name": "w"}, "spec": ` + c.spec + `}`
		got, err := validator.Validate("v1", []byte(resource))
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("spec %s:\ngot  %q\nwant %q", c.spec, got, c.want)
		}
	}
}

// TestSharedUncheckedFormats checks the one difference: the slim build does not check a format
// inside anyOf, oneOf or not, and says so.
func TestSharedUncheckedFormats(t *testing.T) {
	validator, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(sharedSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	unchecked := validator.UncheckedFormats("v1")
	want := []FormatAt{{Path: "spec.either", Format: "ipv4"}, {Path: "spec.either", Format: "ipv6"}}
	if slim != slices.Equal(unchecked, want) || (!slim && len(unchecked) != 0) {
		t.Errorf("slim %v: UncheckedFormats %v", slim, unchecked)
	}
	resource := `{"apiVersion": "test.example.com/v1", "kind": "Widget", "metadata": {"name": "w"}, "spec": {"either": "example"}}`
	problems, err := validator.Validate("v1", []byte(resource))
	if err != nil {
		t.Fatal(err)
	}
	if slim == (len(problems) > 0) {
		t.Errorf("slim %v: problems %q", slim, problems)
	}
}
