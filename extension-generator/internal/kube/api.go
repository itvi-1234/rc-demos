package kube

import "slices"

// Version is one served version of an API and its openAPIV3Schema as JSON.
type Version struct {
	Name   string
	Schema []byte
}

// API is the group, kind and scope of an API, and its served versions.
type API struct {
	Group    string
	Kind     string
	Scope    string // Namespaced or Cluster
	Versions []Version
}

// TransitionRule is a CEL rule that compares a value with its old value (oldSelf). Kubernetes
// checks such a rule only when a resource changes, not when it is created. UncheckedRules uses
// it for any CEL rule.
type TransitionRule struct {
	Path    string // such as spec.replicas
	Rule    string
	Message string // the message of the rule, if it has one
}

// Check is a check of the Kubernetes API server that the JSON Schema of an extension cannot do.
// Its value says what it checks, in plain English.
type Check string

// The checks that only the Kubernetes API server code runs. The JSON Schema of an extension
// already checks types, enum, required fields, lengths, bounds, patterns and unknown fields.
const (
	CheckSchema       Check = "the Kubernetes rules for the schema itself, when an extension is generated"
	CheckCEL          Check = "CEL rules (x-kubernetes-validations)"
	CheckFormat       Check = "formats, such as date-time or byte (format)"
	CheckListMapKeys  Check = "unique keys in lists of type map (x-kubernetes-list-map-keys)"
	CheckEmbeddedMeta Check = "the metadata of embedded Kubernetes objects (x-kubernetes-embedded-resource)"
	CheckDefaults     Check = "default values filled in before the other checks (default)"
)

// checks lists every Check, in the order SkippedChecks returns them. It is kept by hand: when
// kube.go gets a check that kube_slim.go leaves out, add it here.
var checks = []Check{CheckSchema, CheckCEL, CheckFormat, CheckListMapKeys, CheckEmbeddedMeta, CheckDefaults}

// slimChecks are the checks that the build with the tag slim runs too, with the code in
// checks.go. It does not check formats inside anyOf, oneOf or not; Validator.UncheckedFormats
// lists them.
var slimChecks = []Check{CheckFormat, CheckListMapKeys, CheckDefaults}

// Runs reports whether this build runs a check. The normal build runs every check; the build
// with the tag slim runs only slimChecks.
func Runs(check Check) bool {
	return slices.Contains(checks, check) && (!slim || slices.Contains(slimChecks, check))
}

// SkippedChecks returns the checks that this build does not run. It is empty in the normal build.
func SkippedChecks() []Check {
	var skipped []Check
	for _, check := range checks {
		if !Runs(check) {
			skipped = append(skipped, check)
		}
	}
	return skipped
}
