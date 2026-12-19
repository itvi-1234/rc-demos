package adapt

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// This file finds where things are in the Profile and in adapter.yaml, for source links: which
// lines each line of the written resources came from (Result.Links), and which lines each
// problem of an error is about (Error.Problems). It only adds data: every message stays the same.

// Problem is one problem of an Adapt error and the lines it is about.
type Problem struct {
	// Condition is the Condition as the message names it after "condition ": its name, or
	// conditions[<index>]. It is "" for a problem with the whole Profile or with several Conditions.
	Condition string
	// Field is the field that the message names first, such as interface.size, or "" when it names
	// none: the location of a schema problem with "." between the parts, or the field before ": "
	// of a problem that Kubernetes found.
	Field string
	To    []sourcemap.Target // lines of the Profile ("profile"), and sometimes of adapter.yaml ("adapter")
}

// Error is an Adapt error with the lines of each problem. Its message is the same text as an
// error without them.
type Error struct {
	text     string
	Problems []Problem
}

func (e *Error) Error() string { return e.text }

// placed is an error and the lines it is about. When to is empty, the trace of the Condition
// finds them: at path (and the keys under it, when keys is set) when located is set, or at the
// Kubernetes field path in field when kubernetes is set.
type placed struct {
	err        error
	field      string
	to         []sourcemap.Target
	path       []string
	keys       []string
	located    bool
	kubernetes bool
}

func (p *placed) Error() string { return p.err.Error() }
func (p *placed) Unwrap() error { return p.err }

// placedList is an error made of several problems.
type placedList struct {
	text  string
	items []*placed
}

func (p *placedList) Error() string { return p.text }

// trace knows where one Condition is in the Profile.
type trace struct {
	profile   *sourcemap.Text
	document  *yaml.Node // the Profile
	condition *yaml.Node // the item of conditions
	label     string     // the Condition as messages name it
	rec       *sourcemap.Recorder
	// references are the items of extensions in the Profile that are text.
	references []*yaml.Node
}

// find follows keys and list indexes from node and returns the place of the last one. deepest
// is the place of the last step that was found; ok is false when a step was not found.
func find(node *yaml.Node, steps ...string) (deepest sourcemap.Place, ok bool) {
	for _, step := range steps {
		switch {
		case node != nil && node.Kind == yaml.MappingNode:
			found := false
			for i := 0; i+1 < len(node.Content); i += 2 {
				if node.Content[i].Value == step {
					deepest, node, found = sourcemap.Place{Key: node.Content[i], Value: node.Content[i+1]}, node.Content[i+1], true
					break
				}
			}
			if !found {
				return deepest, false
			}
		case node != nil && node.Kind == yaml.SequenceNode:
			index, err := strconv.Atoi(step)
			if err != nil || index < 0 || index >= len(node.Content) {
				return deepest, false
			}
			node = node.Content[index]
			deepest = sourcemap.Place{Value: node, Item: true}
		default:
			return deepest, false
		}
	}
	return deepest, true
}

// aliases returns the places on the way from node to steps where the way goes on through a YAML
// alias or merge key (<<). generate.Plain copies what an alias points to with the lines of its
// anchor, and an anchor comes before its alias, so such a step starts before the step that holds
// it. The places returned are those that hold the alias, so that the lines of a Condition that uses
// an anchor of another Condition show too. root is the place of node.
func aliases(root sourcemap.Place, steps ...string) []sourcemap.Place {
	var found []sourcemap.Place
	at := root
	node := root.Value
	for _, step := range steps {
		next, ok := find(node, step)
		if !ok {
			break
		}
		if before(next, at) {
			found = append(found, at)
		}
		at, node = next, next.Value
	}
	return found
}

// before is true when place a starts before place b in the text.
func before(a, b sourcemap.Place) bool {
	start := func(place sourcemap.Place) *yaml.Node {
		if place.Key != nil {
			return place.Key
		}
		return place.Value
	}
	first, second := start(a), start(b)
	return first.Line < second.Line || first.Line == second.Line && first.Column < second.Column
}

// item is the whole Condition.
func (t *trace) item() []sourcemap.Target {
	return t.profile.Targets(sourcemap.Place{Value: t.condition, Item: true})
}

// field returns the lines of a field of the Condition, or nil when it is not there.
func (t *trace) field(steps ...string) []sourcemap.Target {
	place, ok := find(t.condition, steps...)
	if !ok {
		return nil
	}
	return t.targets(place, steps)
}

// targets returns the lines of a place of the Condition that is at steps, and the lines where the
// way to it goes through an alias.
func (t *trace) targets(place sourcemap.Place, steps []string) []sourcemap.Target {
	return t.profile.Targets(append([]sourcemap.Place{place}, aliases(sourcemap.Place{Value: t.condition, Item: true}, steps...)...)...)
}

// at returns the lines of the deepest part of path that the Condition has, or of the whole
// Condition when it has none of it.
func (t *trace) at(path ...string) []sourcemap.Target {
	place, _ := find(t.condition, path...)
	if place.Value == nil {
		return t.item()
	}
	return t.targets(place, path)
}

// name returns the lines of the name of the Condition, or of the whole Condition when it has none.
func (t *trace) name() []sourcemap.Target {
	if found := t.field("name"); found != nil {
		return found
	}
	return t.item()
}

// profileAt returns the lines of a field of the Profile, or nil.
func (t *trace) profileAt(steps ...string) []sourcemap.Target {
	return profileAt(t.profile, t.document, steps...)
}

func profileAt(text *sourcemap.Text, document *yaml.Node, steps ...string) []sourcemap.Target {
	place, ok := find(document, steps...)
	if !ok {
		return nil
	}
	return text.Targets(place)
}

// adapterAt returns the lines of a field of adapter.yaml, or nil.
func adapterAt(a *Adapter, steps ...string) []sourcemap.Target {
	if a == nil {
		return nil
	}
	place, ok := find(a.node, steps...)
	if !ok {
		return nil
	}
	return a.text.Targets(place)
}

// place returns err with the lines it is about. The message stays the same.
func place(err error, to ...[]sourcemap.Target) error {
	var all []sourcemap.Target
	for _, targets := range to {
		all = append(all, targets...)
	}
	return &placed{err: err, to: all}
}

// kubernetesField is the field at the start of a problem that Kubernetes found, after
// interfacePath, such as interface.ports[0].protocol in "interface.ports[0].protocol: Unsupported value".
var kubernetesField = regexp.MustCompile(`^([\w.\[\]<>*-]+): [A-Z]`)

// fieldSteps splits a Kubernetes field path such as interface.ports[0].protocol or
// interface.labels[key] into its parts. Brackets hold a list index or a mapping key.
func fieldSteps(path string) []string {
	var steps []string
	for path != "" {
		switch {
		case path[0] == '.':
			path = path[1:]
		case path[0] == '[':
			inside, rest, _ := strings.Cut(path[1:], "]")
			steps = append(steps, inside)
			path = rest
		default:
			end := strings.IndexAny(path, ".[")
			if end < 0 {
				end = len(path)
			}
			steps = append(steps, path[:end])
			path = path[end:]
		}
	}
	return steps
}

// resolve finds the lines of a problem whose lines were not set where it was made.
func (t *trace) resolve(problem *placed) []sourcemap.Target {
	switch {
	case len(problem.to) > 0:
		return problem.to
	case problem.located && len(problem.keys) > 0:
		var to []sourcemap.Target
		for _, key := range problem.keys {
			to = append(to, t.at(append(append([]string{}, problem.path...), key)...)...)
		}
		return to
	case problem.located:
		return t.at(problem.path...)
	case problem.kubernetes && (problem.field == "interface" || strings.HasPrefix(problem.field, "interface.") || strings.HasPrefix(problem.field, "interface[")):
		return t.at(fieldSteps(problem.field)...)
	case problem.kubernetes && strings.HasPrefix(problem.field, "metadata.name"):
		return append(t.profileAt("metadata", "name"), t.name()...)
	}
	return nil
}

// problems returns the Problems of one error of this Condition, in the order of its message.
func (t *trace) problems(err error) []Problem {
	var items []*placed
	var list *placedList
	var one *placed
	switch {
	case errors.As(err, &list):
		items = list.items
	case errors.As(err, &one):
		items = []*placed{one}
	default:
		items = []*placed{{err: err}}
	}
	var problems []Problem
	for _, item := range items {
		to := t.resolve(item)
		if len(to) == 0 {
			to = t.item()
		}
		problems = append(problems, Problem{Condition: t.label, Field: item.field, To: sourcemap.Tidy(to)})
	}
	return problems
}

// recordResource records where each part of the written resource of this Condition came from.
// document is the resource as generate.Plain returned it. Plain keeps the line and column of the
// values that came from the Profile, so the values below spec need no recorded origin.
func (t *trace) recordResource(document *yaml.Node, a *Adapter, interfaceType string) {
	if t.rec == nil {
		return
	}
	t.rec.Add(get(document, "apiVersion"), append(adapterAt(a, "resource", "group"), t.field("interface", "type")...)...)
	t.rec.Add(get(document, "kind"), adapterAt(a, "resource", "kind")...)
	metadata := get(document, "metadata")
	// A Condition without a name gets the resource kind in the resource name.
	conditionName := t.field("name")
	if conditionName == nil {
		conditionName = adapterAt(a, "resource", "kind")
	}
	t.rec.Add(get(metadata, "name"), append(t.profileAt("metadata", "name"), conditionName...)...)
	t.rec.AddOptions(get(metadata, "namespace"), "namespace")
	annotations := get(metadata, "annotations")
	t.rec.Add(get(annotations, AnnotationProfile), t.profileAt("metadata", "name")...)
	t.rec.Add(get(annotations, AnnotationCondition), t.name()...)
	extension := append(adapterAt(a, "extension"), t.field("extension")...)
	if t.field("extension") == nil {
		// The Profile lists the extension; the Condition does not name it.
		for _, reference := range t.references {
			if a.matches(reference.Value) {
				extension = append(extension, t.profile.Targets(sourcemap.Place{Value: reference, Item: true})...)
			}
		}
	}
	t.rec.Add(get(annotations, AnnotationExtension), extension...)
	t.rec.Add(get(annotations, AnnotationOptional), t.field("optional")...)
	spec := get(document, "spec")
	t.rec.Add(spec, t.field("interface")...)
	// spec has the fields of interface, in the same order, without type.
	iface := get(t.condition, "interface")
	j := 0
	for i := 0; i+1 < len(iface.Content) && j+1 < len(spec.Content); i += 2 {
		name := iface.Content[i].Value
		if name == "type" {
			continue
		}
		to := t.field("interface", name)
		if index := a.renameIndex(interfaceType, name); index >= 0 {
			to = append(to, adapterAt(a, "renames", strconv.Itoa(index))...)
		}
		t.rec.Add(spec.Content[j+1], to...)
		j += 2
	}
}
