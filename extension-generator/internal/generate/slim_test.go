//go:build slim

package generate

import (
	"strings"
	"testing"
)

// TestSlimRuleNote checks that, without the Kubernetes API server code, the warning about a CEL
// rule does not say that this build checks it.
func TestSlimRuleNote(t *testing.T) {
	for _, c := range []struct {
		rule     string
		optional bool
		want     string
	}{
		{"self.size < 10", false, "the description says it, and the normal build of extension-adapter checks it, but this build does not run CEL rules"},
		{"oldSelf.hasValue() || self < 10", true, "when the resource is created, and the normal build of extension-adapter checks it, but this build does not run CEL rules"},
		{"self == oldSelf", false, "and extension-adapter does not check it"},
	} {
		if got := ruleNote(c.rule, c.optional); !strings.HasSuffix(got, c.want) {
			t.Errorf("%s: got %q, want it to end with %q", c.rule, got, c.want)
		}
	}
}
