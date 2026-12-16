package apply

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

// State says how far a resource is.
type State string

const (
	// Ready means the platform says the resource is done.
	Ready State = "ready"
	// Failed means the platform says the resource failed.
	Failed State = "failed"
	// Pending means the platform is still working on the resource.
	Pending State = "pending"
	// Unknown means the resource reports no status that the tool can read.
	Unknown State = "unknown"
)

// Status is the state of one resource, with the condition that shows it.
type Status struct {
	State   State
	Reason  string // the type and reason of the condition that decided the state, such as "Ready: Available"
	Message string
}

func (s Status) String() string {
	text := string(s.State)
	if s.Reason != "" {
		text += " (" + s.Reason + ")"
	}
	if s.Message != "" {
		text += ": " + s.Message
	}
	return text
}

// done reports whether waiting longer cannot change the state that the tool reads. Unknown is
// not done: right after the apply, a resource has no status yet, and its controller may still set
// Ready.
func (s Status) done() bool {
	return s.State == Ready || s.State == Failed
}

type condition struct {
	Type, Status, Reason, Message string
}

func (c condition) reason() string {
	if c.Reason == "" {
		return c.Type
	}
	return c.Type + ": " + c.Reason
}

func conditions(object *unstructured.Unstructured) map[string]condition {
	found := map[string]condition{}
	list, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
	for _, item := range list {
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var c condition
		c.Type, _ = fields["type"].(string)
		c.Status, _ = fields["status"].(string)
		c.Reason, _ = fields["reason"].(string)
		c.Message, _ = fields["message"].(string)
		if c.Type != "" {
			found[c.Type] = c
		}
	}
	return found
}

// ReadStatus reads the state of a resource from its status, by the rules of the tool that
// serves it: a Kratix resource request, a Crossplane composite resource, or any other resource.
func ReadStatus(source string, object *unstructured.Unstructured) Status {
	generation := object.GetGeneration()
	observed, found, _ := unstructured.NestedInt64(object.Object, "status", "observedGeneration")
	if found && generation > 0 && observed < generation {
		return Status{State: Pending, Message: fmt.Sprintf("the controller has not seen generation %d yet", generation)}
	}
	list := conditions(object)
	switch source {
	case generate.AdapterSourcePromise:
		return kratixStatus(object, list)
	case generate.AdapterSourceXRD:
		return crossplaneStatus(list)
	}
	return otherStatus(list)
}

// kratixStatus reads a Kratix resource request. Kratix sets ConfigureWorkflowCompleted,
// WorksSucceeded and Reconciled, and newer versions also Ready and Stalled.
func kratixStatus(object *unstructured.Unstructured, list map[string]condition) Status {
	if c, ok := list["Stalled"]; ok && c.Status == "True" {
		return Status{State: Failed, Reason: c.reason(), Message: c.Message}
	}
	if c, ok := list["ConfigureWorkflowCompleted"]; ok && c.Status == "False" && c.Reason == "ConfigureWorkflowFailed" {
		return Status{State: Failed, Reason: c.reason(), Message: c.Message}
	}
	for _, name := range []string{"WorksSucceeded", "Reconciled"} {
		if c, ok := list[name]; ok && c.Status == "False" {
			return Status{State: Failed, Reason: c.reason(), Message: c.Message}
		}
	}
	if c, ok := list["Ready"]; ok {
		if c.Status == "True" {
			return Status{State: Ready, Reason: c.reason(), Message: c.Message}
		}
		return Status{State: Pending, Reason: c.reason(), Message: c.Message}
	}
	if c, ok := list["Reconciled"]; ok && c.Status == "True" {
		return Status{State: Ready, Reason: c.reason(), Message: c.Message}
	}
	for _, name := range []string{"Reconciled", "ConfigureWorkflowCompleted", "WorksSucceeded"} {
		if c, ok := list[name]; ok && c.Status != "True" {
			return Status{State: Pending, Reason: c.reason(), Message: c.Message}
		}
	}
	message, _, _ := unstructured.NestedString(object.Object, "status", "message")
	if message == "" {
		message = "Kratix has not reported a status yet"
	}
	return Status{State: Pending, Message: message}
}

// crossplaneStatus reads a Crossplane composite resource. Synced False shows an error;
// Ready False only shows that Crossplane is still working.
func crossplaneStatus(list map[string]condition) Status {
	synced, hasSynced := list["Synced"]
	if hasSynced && synced.Reason == "ReconcilePaused" {
		return Status{State: Pending, Reason: synced.reason(), Message: "Crossplane does not reconcile the resource while it is paused"}
	}
	if hasSynced && synced.Status == "False" {
		return Status{State: Failed, Reason: synced.reason(), Message: synced.Message}
	}
	ready, hasReady := list["Ready"]
	switch {
	case hasReady && ready.Status == "True" && (!hasSynced || synced.Status == "True"):
		return Status{State: Ready, Reason: ready.reason(), Message: ready.Message}
	case hasReady && ready.Status == "True":
		return Status{State: Pending, Reason: synced.reason(), Message: synced.Message}
	case hasReady:
		return Status{State: Pending, Reason: ready.reason(), Message: ready.Message}
	}
	return Status{State: Pending, Message: "Crossplane has not reported a status yet"}
}

// otherStatus reads a resource of a plain CRD. Many controllers set Ready, and some set Stalled.
// Without Ready the tool cannot tell, so the state is Unknown.
func otherStatus(list map[string]condition) Status {
	if c, ok := list["Stalled"]; ok && c.Status == "True" {
		return Status{State: Failed, Reason: c.reason(), Message: c.Message}
	}
	c, ok := list["Ready"]
	switch {
	case !ok:
		var types []string
		for name := range list {
			types = append(types, name)
		}
		message := "the resource has no Ready condition, so the tool cannot tell whether it is ready"
		if len(types) > 0 {
			slices.Sort(types)
			message += " (it has " + strings.Join(types, ", ") + ")"
		}
		return Status{State: Unknown, Message: message}
	case c.Status == "True":
		return Status{State: Ready, Reason: c.reason(), Message: c.Message}
	}
	return Status{State: Pending, Reason: c.reason(), Message: c.Message}
}
