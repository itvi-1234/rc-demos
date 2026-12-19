//go:build !slim

package kube

import (
	"strings"
	"testing"
)

const testSchema = `{
  "type": "object",
  "properties": {
    "spec": {
      "type": "object",
      "x-kubernetes-validations": [{"rule": "self.size <= self.maxSize", "message": "size must not be larger than maxSize"}],
      "properties": {
        "size": {"type": "integer"},
        "maxSize": {"type": "integer", "default": 10},
        "key": {"type": "string", "format": "byte"},
        "template": {"type": "object", "x-kubernetes-embedded-resource": true, "x-kubernetes-preserve-unknown-fields": true},
        "zone": {"type": "string", "x-kubernetes-validations": [
          {"rule": "self == oldSelf", "message": "zone cannot change."},
          {"rule": "oldSelf.hasValue() || self != 'none'", "message": "a new widget needs a zone", "optionalOldSelf": true}
        ]}
      }
    }
  }
}`

func testValidator(t *testing.T) *Validator {
	t.Helper()
	validator, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(testSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	return validator
}

func TestValidate(t *testing.T) {
	validator := testValidator(t)
	for _, c := range []struct {
		spec string
		want string // "" when the resource is valid
	}{
		// maxSize takes its default, 10, before the CEL rule is checked.
		{`{"size": 5}`, ""},
		{`{"size": 11}`, "spec: Invalid value: size must not be larger than maxSize"},
		{`{"size": 11, "maxSize": 20}`, ""},
		{`{"size": 1, "key": "bm90IHNlY3JldA=="}`, ""},
		{`{"size": 1, "key": "not base64!"}`, `spec.key: Invalid value: "not base64!": spec.key in body must be of type byte`},
		{`{"size": 1, "colour": "red"}`, `unknown field "spec.colour"`},
		// The metadata of an embedded object can only hold the fields of Kubernetes metadata.
		{`{"size": 1, "template": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c", "labels": {"a": "b"}}}}`, ""},
		{`{"size": 1, "template": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c", "colour": "red"}}}`, `unknown field "spec.template.metadata.colour"`},
		{`{"size": 1, "template": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": 5}}}`, "spec.template.metadata"},
		// A transition rule is not checked when a resource is created.
		{`{"size": 1, "zone": "a"}`, ""},
		// A rule with optionalOldSelf is checked when a resource is created.
		{`{"size": 1, "zone": "none"}`, "spec.zone: Invalid value: \"none\": a new widget needs a zone"},
	} {
		resource := `{"apiVersion": "test.example.com/v1", "kind": "Widget", "metadata": {"name": "w"}, "spec": ` + c.spec + `}`
		problems, err := validator.Validate("v1", []byte(resource))
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(problems, "; ")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("spec %s: got %q, want %q", c.spec, got, c.want)
		}
	}
}

func TestUnknownMetadataField(t *testing.T) {
	resource := `{"apiVersion": "test.example.com/v1", "kind": "Widget", "metadata": {"name": "w", "colour": "red"}, "spec": {"size": 1}}`
	problems, err := testValidator(t).Validate("v1", []byte(resource))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(problems, "; "); got != `unknown field "metadata.colour"` {
		t.Errorf("got %q", got)
	}
}

func TestTransitionRules(t *testing.T) {
	got := testValidator(t).TransitionRules("v1")
	if len(got) != 1 || got[0] != (TransitionRule{Path: "spec.zone", Rule: "self == oldSelf", Message: "zone cannot change."}) {
		t.Errorf("got %v", got)
	}
}

func TestRejectedSchema(t *testing.T) {
	schema := strings.Replace(testSchema, "self.size <= self.maxSize", "self.nope > 1", 1)
	_, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(schema)}}})
	if err == nil || !strings.Contains(err.Error(), "Kubernetes rejects the schema: ") || !strings.Contains(err.Error(), "undefined field 'nope'") {
		t.Errorf("got %v", err)
	}
}
