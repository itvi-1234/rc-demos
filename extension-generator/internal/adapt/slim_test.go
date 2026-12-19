//go:build slim

package adapt

import (
	"strings"
	"testing"
)

// TestSlimNotes checks that, without the Kubernetes API server code, a resource that breaks a CEL
// rule is written, and that the notes name every CEL rule that was not checked.
func TestSlimNotes(t *testing.T) {
	catalog, err := LoadCatalogFS(memoryCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	conditions := "  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1, retention: 30m}\n"
	result, err := Adapt("profile.yaml", profile("demo", queueExtension, conditions), catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(result.Notes, "\n")
	// A rule with a message shows the message first and the rule after it.
	for _, rule := range []string{`"self.metadata.name.size() <= 40"`, `"self.endsWith('h') || self.endsWith('d')"`, `"region cannot change" (self == oldSelf)`} {
		if !strings.Contains(notes, "did not check the rule "+rule+" on ") {
			t.Errorf("no note for %s in:\n%s", rule, notes)
		}
	}
	if !strings.Contains(notes, "this build does not run CEL rules") || strings.Contains(notes, "it uses oldSelf") {
		t.Errorf("notes:\n%s", notes)
	}
	// The JSON Schema of the extension still checks the Condition.
	conditions = "  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1, colour: red}\n"
	if _, err := Adapt("profile.yaml", profile("demo", queueExtension, conditions), catalog, Options{}); err == nil || !strings.Contains(err.Error(), "colour") {
		t.Errorf("unknown field: got %v", err)
	}
}
