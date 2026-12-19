package kube

import (
	"slices"
	"testing"
)

// TestSkippedChecks checks that SkippedChecks and Runs agree, in the normal build and in the build
// with the tag slim: the normal build runs every check, the slim build only slimChecks.
func TestSkippedChecks(t *testing.T) {
	skipped := SkippedChecks()
	for _, check := range checks {
		if Runs(check) == slices.Contains(skipped, check) {
			t.Errorf("%s: Runs is %v, but SkippedChecks is %v", check, Runs(check), skipped)
		}
		if want := !slim || slices.Contains(slimChecks, check); Runs(check) != want {
			t.Errorf("%s: Runs is %v in the build with slim %v", check, Runs(check), slim)
		}
	}
	if slim && !slices.Equal(skipped, []Check{CheckSchema, CheckCEL, CheckEmbeddedMeta}) {
		t.Errorf("the slim build skips %q", skipped)
	}
	if Runs("something else") {
		t.Error("Runs is true for an unknown check")
	}
}

// TestUncheckedRules checks that the normal build leaves no CEL rule unchecked.
func TestUncheckedRules(t *testing.T) {
	validator, err := New(API{Group: "test.example.com", Kind: "Widget", Scope: "Namespaced", Versions: []Version{{Name: "v1", Schema: []byte(`{"type": "object", "x-kubernetes-validations": [{"rule": "self.metadata.name.size() <= 40"}]}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	got := validator.UncheckedRules("v1")
	if slim != (len(got) == 1) {
		t.Errorf("slim %v: got %v", slim, got)
	}
}
