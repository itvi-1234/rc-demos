//go:build slim

package kube

import (
	"strings"
	"testing"
)

const slimSchema = `{
  "type": "object",
  "x-kubernetes-validations": [{"rule": "self.metadata.name.size() <= 40"}],
  "properties": {
    "spec": {
      "type": "object",
      "x-kubernetes-validations": [{"rule": "self.size <= self.maxSize"}],
      "properties": {
        "size": {"type": "integer"},
        "maxSize": {"type": "integer", "default": 10},
        "key": {"type": "string", "format": "byte"},
        "zones": {"type": "array", "items": {"type": "string", "x-kubernetes-validations": [{"rule": "self != 'none'", "message": "none is not a zone"}]}},
        "labels": {"type": "object", "additionalProperties": {"type": "string", "x-kubernetes-validations": [{"rule": "self.size() < 10"}]}}
      }
    }
  }
}`

func slimValidator(t *testing.T) *Validator {
	t.Helper()
	validator, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(slimSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	return validator
}

// TestSlimValidateSkips checks that the slim build does not run the other API server checks: a
// resource that breaks a CEL rule and has unknown fields has no problems. checks_shared_test.go
// tests the checks that it runs.
func TestSlimValidateSkips(t *testing.T) {
	validator := slimValidator(t)
	if !validator.Has("v1") || validator.Has("v2") {
		t.Errorf("Has: v1 %v, v2 %v", validator.Has("v1"), validator.Has("v2"))
	}
	resource := `{"apiVersion": "test.example.com/v1", "kind": "Widget", "metadata": {"name": "w", "colour": "red"}, "spec": {"size": 11, "key": "bm90IHNlY3JldA==", "colour": "red"}}`
	problems, err := validator.Validate("v1", []byte(resource))
	if err != nil || len(problems) != 0 {
		t.Errorf("got %v, %v", problems, err)
	}
	if _, err := validator.Validate("v2", []byte(resource)); err == nil || err.Error() != "no schema for version v2" {
		t.Errorf("unknown version: got %v", err)
	}
	if _, err := validator.Validate("v1", []byte("{")); err == nil {
		t.Error("a resource that is not JSON gave no error")
	}
}

func TestSlimRules(t *testing.T) {
	validator := slimValidator(t)
	if got := validator.TransitionRules("v1"); got != nil {
		t.Errorf("TransitionRules: got %v", got)
	}
	want := []TransitionRule{
		{Path: "(root)", Rule: "self.metadata.name.size() <= 40"},
		{Path: "spec", Rule: "self.size <= self.maxSize"},
		{Path: "spec.labels[*]", Rule: "self.size() < 10"},
		{Path: "spec.zones[*]", Rule: "self != 'none'", Message: "none is not a zone"},
	}
	got := validator.UncheckedRules("v1")
	if len(got) != len(want) {
		t.Fatalf("UncheckedRules: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("UncheckedRules[%d]: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestSlimNew(t *testing.T) {
	for _, c := range []struct {
		schema, want string
	}{
		{`{"type": `, "version v1: openAPIV3Schema: "},
		{`null`, "version v1 has no schema"},
	} {
		_, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(c.schema)}}})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("schema %s: got %v, want %q", c.schema, err, c.want)
		}
	}
}
