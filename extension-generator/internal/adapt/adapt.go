package adapt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// Annotations that every written resource carries.
const (
	AnnotationProfile   = "runtimeconditions.io/profile"
	AnnotationCondition = "runtimeconditions.io/condition"
	AnnotationExtension = "runtimeconditions.io/extension"
	// AnnotationOptional is "true" on a resource from a Condition with optional: true.
	AnnotationOptional = "runtimeconditions.io/optional"
)

// Options control the written resources.
type Options struct {
	// Namespace goes into metadata.namespace of each Namespaced resource. When empty, the
	// resources have no namespace, so "kubectl apply -n" decides.
	Namespace string
	// Links asks for the source links of Data: which lines of the Profile and of adapter.yaml each
	// line came from. The playground uses them.
	Links bool
}

// Written is one written platform resource.
type Written struct {
	Condition  string // the Condition name, or conditions[<index>] when it has none
	APIVersion string
	Kind       string
	Name       string
	Extension  string
	// Optional is true for a Condition with optional: true. The Profile spec leaves the meaning
	// to the platform. The resource is written and checked like any other; a step that applies
	// the resources can use this to go on when an optional resource fails.
	Optional bool
	// ConditionName is the name of the Condition, or "" when it has none.
	ConditionName string
	Source        string // kratix-promise, crossplane-xrd or crd, from adapter.yaml
	Scope         string // Namespaced or Cluster
	Namespace     string // metadata.namespace of the resource, or "" when it has none
	// Object is the resource as JSON values, with whole numbers as int64, ready to send to the
	// Kubernetes API server.
	Object map[string]any
}

// Result is what Adapt produced.
type Result struct {
	Profile          string // metadata.name of the Profile
	ProfileNamespace string // metadata.namespace of the Profile, or "" when it has none
	Resources        []Written
	Data             []byte   // every resource as one multi-document YAML stream
	Skipped          []string // Conditions with a kind that no adapter in the catalog knows
	Notes            []string // what the adapter could not check, such as CEL rules that use oldSelf
	// Links are the source links of Data when Options.Links is set. Their targets are lines of
	// the Profile ("profile") and of adapter.yaml ("adapter", with its path in the catalog).
	Links []sourcemap.Link

	linkError error // why Links could not be made, for tests
}

// Adapt turns each Condition of the Profile whose kind has an adapter in the catalog into the
// platform resource. It writes nothing. Any problem with any Condition is an error, so it either
// returns every resource or none. A Profile with no Condition of a kind from the catalog gives no
// resources and empty Data: that is not an error.
//
// An error about the Profile is an *Error, which also says which lines each problem is about.
func Adapt(name string, profile []byte, catalog *Catalog, options Options) (Result, error) {
	if options.Namespace != "" && !isDNS1123Label(options.Namespace) {
		return Result{}, fmt.Errorf("--namespace %q is not a valid namespace name: lower case letters, digits and '-', at most 63 characters", options.Namespace)
	}
	profileText := sourcemap.NewText("profile", 0, "", profile)
	document, err := readProfile(name, profile)
	if err != nil {
		return Result{}, profileError(err, append(syntaxLine(profileText, err), notProfile(profileText, document)...))
	}
	// at returns the lines of a field of the Profile.
	at := func(steps ...string) []sourcemap.Target { return profileAt(profileText, document, steps...) }
	profileName, err := text(get(document, "metadata"), "name")
	if err != nil {
		return Result{}, profileError(fmt.Errorf("%s: metadata.%w", name, err), at("metadata", "name"))
	}
	if profileName == "" {
		return Result{}, profileError(fmt.Errorf("%s: the Profile has no metadata.name", name), at("metadata"))
	}
	profileNamespace, err := text(get(document, "metadata"), "namespace")
	if err != nil {
		return Result{}, profileError(fmt.Errorf("%s: metadata.%w", name, err), at("metadata", "namespace"))
	}
	var references []string
	var referenceNodes []*yaml.Node
	if list := get(document, "extensions"); list != nil && list.Kind == yaml.SequenceNode {
		for _, item := range list.Content {
			if item.Kind == yaml.ScalarNode {
				references = append(references, item.Value)
				referenceNodes = append(referenceNodes, item)
			}
		}
	}
	conditions := get(document, "conditions")
	if conditions != nil && conditions.Kind != yaml.SequenceNode {
		return Result{}, profileError(fmt.Errorf("%s: conditions must be a list", name), at("conditions"))
	}

	result := Result{Profile: profileName, ProfileNamespace: profileNamespace}
	var rec *sourcemap.Recorder
	if options.Links {
		rec = sourcemap.NewRecorder()
	}
	var documents []*yaml.Node
	names := map[string]string{}
	traces := map[string]*trace{} // the Condition of each resource name, for source links
	// Each Condition is checked, also after one has a problem, so that one run reports them all.
	var problems []string
	var found []Problem
	for index, condition := range conditionList(conditions) {
		t := &trace{profile: profileText, document: document, condition: condition, label: fmt.Sprintf("conditions[%d]", index), rec: rec, references: referenceNodes}
		resource, built, notes, err := adaptCondition(name, index, condition, catalog, references, profileName, options, &result, t)
		if err != nil {
			problems = append(problems, err.Error())
			found = append(found, t.problems(err)...)
			continue
		}
		if built == nil {
			continue
		}
		for _, note := range notes {
			if !slices.Contains(result.Notes, note) {
				result.Notes = append(result.Notes, note)
			}
		}
		if other, ok := names[resource.Name]; ok {
			problems = append(problems, fmt.Sprintf("%s: conditions %s and %s both become a resource named %s; give the Conditions names that differ in letters or digits", name, other, resource.Condition, resource.Name))
			found = append(found, Problem{To: sourcemap.Tidy(append(traces[resource.Name].name(), t.name()...))})
			continue
		}
		names[resource.Name] = resource.Condition
		traces[resource.Name] = t
		result.Resources = append(result.Resources, resource)
		documents = append(documents, built)
	}
	if len(problems) > 0 {
		return Result{}, &Error{text: strings.Join(problems, "; "), Problems: found}
	}
	result.Data = []byte{}
	if len(documents) == 0 {
		return result, nil
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	for _, built := range documents {
		if err := encoder.Encode(built); err != nil {
			return Result{}, err
		}
	}
	if err := encoder.Close(); err != nil {
		return Result{}, err
	}
	result.Data = buffer.Bytes()
	if rec != nil {
		// Only nodes copied from the Profile have a line, so the implicit text is the Profile.
		// Resources whose links cannot be made get none, rather than wrong ones.
		result.Links, result.linkError = rec.Links(documents, result.Data, profileText)
	}
	return result, nil
}

// profileError is an error about the whole Profile, with the lines it is about.
func profileError(err error, to []sourcemap.Target) error {
	return &Error{text: err.Error(), Problems: []Problem{{To: to}}}
}

// yamlLine is the line in a YAML syntax error, such as "yaml: line 4: could not find expected ':'",
// and the problem after it.
var yamlLine = regexp.MustCompile(`yaml: line (\d+): (.*)`)

// parserProblems are the problems that the parser of yaml.v3 finds, after its scanner. For them,
// yaml.v3 writes the line counted from 0, so the right line is one more than its message says. It
// is the line where the block or flow collection with the problem starts. The scanner counts lines
// from 1. The error has no other way to tell them apart.
var parserProblems = []string{
	"did not find expected <stream-start>",
	"did not find expected <document start>",
	"did not find expected node content",
	"did not find expected key",
	"did not find expected '-' indicator",
	"did not find expected ',' or ']'",
	"did not find expected ',' or '}'",
	"found duplicate %YAML directive",
	"found duplicate %TAG directive",
	"found incompatible YAML document",
	"found undefined tag handle",
}

// yamlError returns a YAML syntax error with the line counted from 1, also for a parser problem,
// so that the message names the same line that the page marks. Any other error stays as it is.
func yamlError(err error) error {
	message := err.Error()
	match := yamlLine.FindStringSubmatchIndex(message)
	if match == nil {
		return err
	}
	problem := message[match[4]:match[5]]
	for _, parser := range parserProblems {
		if strings.HasPrefix(problem, parser) {
			line, _ := strconv.Atoi(message[match[2]:match[3]])
			return errors.New(message[:match[2]] + strconv.Itoa(line+1) + message[match[3]:])
		}
	}
	return err
}

// syntaxLine returns the line that a YAML syntax error is about, or nil. The error must have
// passed through yamlError, so its line is counted from 1.
func syntaxLine(text *sourcemap.Text, err error) []sourcemap.Target {
	match := yamlLine.FindStringSubmatch(err.Error())
	if match == nil {
		return nil
	}
	line, _ := strconv.Atoi(match[1])
	target, ok := text.LineTarget(line)
	if !ok {
		return nil
	}
	return []sourcemap.Target{target}
}

// adaptCondition turns one Condition into its resource. A Condition of a kind that no adapter
// knows is added to result.Skipped and gives no resource. Notes start with the Condition.
// t is where the Condition is in the Profile, for source links.
func adaptCondition(name string, index int, condition *yaml.Node, catalog *Catalog, references []string, profileName string, options Options, result *Result, t *trace) (Written, *yaml.Node, []string, error) {
	label := fmt.Sprintf("conditions[%d]", index)
	if condition.Kind != yaml.MappingNode {
		return Written{}, nil, nil, fmt.Errorf("%s: condition %s: expected a mapping", name, label)
	}
	conditionName, err := text(condition, "name")
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("%s: condition %s: %w", name, label, place(err, t.field("name")))
	}
	if conditionName != "" {
		label = conditionName
	}
	t.label = label
	where := fmt.Sprintf("%s: condition %s", name, label)
	kind, err := text(condition, "kind")
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("%s: %w", where, place(err, t.field("kind")))
	}
	if kind == "" {
		return Written{}, nil, nil, fmt.Errorf("%s has no kind", where)
	}
	extension, err := text(condition, "extension")
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("%s: %w", where, place(err, t.field("extension")))
	}
	adapter, err := catalog.pick(kind, extension, references)
	if err != nil {
		// The problem is in the extension of the Condition, or else in the extensions that the
		// Profile lists for its kind.
		to := t.field("extension")
		if to == nil {
			to = append(t.profileAt("extensions"), t.field("kind")...)
		}
		for _, other := range catalog.adapters {
			if extension != "" && other.matches(extension) && other.Kind != kind {
				to = append(to, adapterAt(other, "kind")...)
			}
		}
		return Written{}, nil, nil, fmt.Errorf("%s: %w", where, place(err, to))
	}
	if adapter == nil {
		result.Skipped = append(result.Skipped, fmt.Sprintf("condition %s: kind %s has no adapter in %s", label, kind, catalog.where()))
		return Written{}, nil, nil, nil
	}
	resource, built, notes, err := build(condition, adapter, profileName, conditionName, label, options, t)
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("%s: %w", where, err)
	}
	for i, note := range notes {
		notes[i] = fmt.Sprintf("condition %s: %s", label, note)
	}
	return resource, built, notes, nil
}

// readProfile reads the one Profile document, with aliases and merge keys resolved.
func readProfile(name string, data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var found *yaml.Node
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, yamlError(err))
		}
		if len(document.Content) == 0 || document.Content[0].Tag == "!!null" {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s: expected one Profile, found more than one YAML document", name)
		}
		found = document.Content[0]
	}
	if found == nil {
		return nil, fmt.Errorf("%s: the file is empty", name)
	}
	plain, err := generate.Plain(found)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if plain.Kind != yaml.MappingNode || scalar(plain, "apiVersion") != profileAPIVersion || scalar(plain, "kind") != profileKind {
		// The document comes back too, so that the error can point at its apiVersion and kind.
		return plain, fmt.Errorf("%s: expected a RuntimeConditionsProfile (runtimeconditions.io/v1alpha1)", name)
	}
	return plain, nil
}

// The apiVersion and kind of a Profile.
const (
	profileAPIVersion = "runtimeconditions.io/v1alpha1"
	profileKind       = "RuntimeConditionsProfile"
)

// notProfile returns the lines that make a document other than a Profile: its apiVersion and kind
// when they are wrong, or the whole document when it is not a mapping or has neither. It returns
// nil for no document.
func notProfile(text *sourcemap.Text, document *yaml.Node) []sourcemap.Target {
	if document == nil {
		return nil
	}
	if document.Kind != yaml.MappingNode {
		return text.Targets(sourcemap.Place{Value: document})
	}
	var to []sourcemap.Target
	for _, want := range []struct{ key, value string }{{"apiVersion", profileAPIVersion}, {"kind", profileKind}} {
		if scalar(document, want.key) != want.value {
			to = append(to, profileAt(text, document, want.key)...)
		}
	}
	if len(to) == 0 {
		return text.Targets(sourcemap.Place{Value: document})
	}
	return to
}

func conditionList(conditions *yaml.Node) []*yaml.Node {
	if conditions == nil {
		return nil
	}
	return conditions.Content
}

// pick returns the adapter for a Condition, or nil when no adapter in the catalog has its kind.
// As for rc, the extension must be listed under extensions in the Profile: a kind only has a
// meaning through an extension that the Profile lists.
func (c *Catalog) pick(kind, extension string, references []string) (*Adapter, error) {
	var candidates, listed []*Adapter
	for _, adapter := range c.adapters {
		if adapter.Kind == kind {
			candidates = append(candidates, adapter)
			if slices.ContainsFunc(references, adapter.matches) {
				listed = append(listed, adapter)
			}
		}
	}
	if extension != "" {
		for _, adapter := range c.adapters {
			if !adapter.matches(extension) {
				continue
			}
			if adapter.Kind != kind {
				return nil, fmt.Errorf("extension %s is for kind %s, not %s", extension, adapter.Kind, kind)
			}
			if !slices.Contains(listed, adapter) {
				return nil, fmt.Errorf("extension %s is not listed under extensions in the Profile; add it there", extension)
			}
			return adapter, nil
		}
		if len(candidates) == 0 {
			// The extension and the kind come from another catalog.
			return nil, nil
		}
		return nil, fmt.Errorf("extension %s is not in %s; for kind %s it has %s", extension, c.named(), kind, extensionList(candidates))
	}
	switch {
	case len(candidates) == 0:
		return nil, nil
	case len(listed) == 1:
		return listed[0], nil
	case len(listed) == 0:
		return nil, fmt.Errorf("the Profile lists no extension of kind %s that is in %s; the catalog has %s; list it under extensions in the Profile", kind, c.named(), extensionList(candidates))
	default:
		return nil, fmt.Errorf("the Profile lists more than one extension of kind %s: %s; list only one of them under extensions in the Profile, or set extension in the Condition", kind, extensionList(listed))
	}
}

func extensionList(adapters []*Adapter) string {
	var ids []string
	for _, adapter := range adapters {
		ids = append(ids, adapter.Extension)
	}
	slices.Sort(ids)
	return strings.Join(ids, ", ")
}

// build checks one Condition and writes the platform resource for it. It first checks the
// Condition against the JSON Schema of the extension, as rc does, because those messages are easy
// to read. Then it checks the resource as the Kubernetes API server does, with the CEL rules.
// t is where the Condition is in the Profile, for source links.
func build(condition *yaml.Node, adapter *Adapter, profileName, conditionName, label string, options Options, t *trace) (Written, *yaml.Node, []string, error) {
	iface := get(condition, "interface")
	if iface == nil || iface.Kind != yaml.MappingNode {
		return Written{}, nil, nil, place(errors.New("interface must be a mapping with type and the fields of the resource"), t.at("interface"))
	}
	versions := adapterAt(adapter, "resource", "versions")
	interfaceType, err := text(iface, "type")
	if err != nil {
		return Written{}, nil, nil, place(fmt.Errorf("interface.%w", err), t.field("interface", "type"), versions)
	}
	if interfaceType == "" {
		return Written{}, nil, nil, place(fmt.Errorf("interface.type is missing; use %s", strings.Join(adapter.Resource.Versions, " or ")), t.field("interface"), versions)
	}
	if !slices.Contains(adapter.Resource.Versions, interfaceType) {
		return Written{}, nil, nil, place(fmt.Errorf("interface.type %q is not a version of %s (%s); use %s", interfaceType, adapter.Resource.Kind, adapter.Resource.Group, strings.Join(adapter.Resource.Versions, " or ")), t.field("interface", "type"), versions)
	}
	optional := false
	if value := get(condition, "optional"); value != nil {
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!bool" {
			return Written{}, nil, nil, place(fmt.Errorf("optional must be true or false, not %s", describe(value)), t.field("optional"))
		}
		optional = value.Value == "true"
	}
	var decoded any
	if err := condition.Decode(&decoded); err != nil {
		return Written{}, nil, nil, err
	}
	value, err := jsonValue(decoded)
	if err != nil {
		return Written{}, nil, nil, fmt.Errorf("cannot be checked: %w", err)
	}
	if err := adapter.validate(interfaceType, value); err != nil {
		return Written{}, nil, nil, fmt.Errorf("interface does not match the schema of kind %s, interface type %s: %w", adapter.Kind, interfaceType, err)
	}

	named := conditionName
	if conditionName == "" {
		// A Condition may leave out its name. The resource kind stands in for it.
		conditionName = adapter.Resource.Kind
	}
	resourceName, err := resourceName(profileName, conditionName)
	if err != nil {
		return Written{}, nil, nil, place(err, t.profileAt("metadata", "name"), t.name())
	}

	spec := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(iface.Content); i += 2 {
		if name := iface.Content[i].Value; name != "type" {
			spec.Content = append(spec.Content, str(adapter.specField(interfaceType, name)), iface.Content[i+1])
		}
	}
	metadata := mapping("name", str(resourceName))
	if options.Namespace != "" && adapter.Resource.Scope == "Namespaced" {
		metadata.Content = append(metadata.Content, str("namespace"), str(options.Namespace))
	}
	annotations := mapping(
		AnnotationProfile, str(profileName),
		AnnotationCondition, str(label),
		AnnotationExtension, str(adapter.Extension),
	)
	if optional {
		annotations.Content = append(annotations.Content, str(AnnotationOptional), str("true"))
	}
	metadata.Content = append(metadata.Content, str("annotations"), annotations)
	apiVersion := adapter.Resource.Group + "/" + interfaceType
	document, err := generate.Plain(mapping(
		"apiVersion", str(apiVersion),
		"kind", str(adapter.Resource.Kind),
		"metadata", metadata,
		"spec", spec,
	))
	if err != nil {
		return Written{}, nil, nil, err
	}
	if err := adapter.validateResource(interfaceType, document); err != nil {
		return Written{}, nil, nil, err
	}
	t.recordResource(document, adapter, interfaceType)
	var notes []string
	for _, rule := range adapter.kubernetes.TransitionRules(interfaceType) {
		notes = append(notes, fmt.Sprintf("did not check the rule %s on %s of %s %s: it uses oldSelf, so Kubernetes checks it only when the resource changes, not when it is created", ruleText(rule), rule.Path, adapter.Resource.Kind, interfaceType))
	}
	// Only a build without the Kubernetes API server code (the build tag slim) has such rules.
	for _, rule := range adapter.kubernetes.UncheckedRules(interfaceType) {
		notes = append(notes, fmt.Sprintf("did not check the rule %s on %s of %s %s: this build does not run CEL rules", ruleText(rule), rule.Path, adapter.Resource.Kind, interfaceType))
	}
	// A build without the Kubernetes API server code does not check a format inside anyOf, oneOf or
	// not on the resource (kube.Validator.UncheckedFormats), but the schema check above has
	// already checked every format of the interface as Kubernetes does, so no note is needed.
	object, err := jsonObject(document)
	if err != nil {
		return Written{}, nil, nil, err
	}
	written := Written{
		Condition: label, APIVersion: apiVersion, Kind: adapter.Resource.Kind, Name: resourceName,
		Extension: adapter.Extension, Optional: optional, ConditionName: named,
		Source: adapter.Source, Scope: adapter.Resource.Scope, Object: object,
	}
	if adapter.Resource.Scope == "Namespaced" {
		written.Namespace = options.Namespace
	}
	return written, document, notes, nil
}

// Most characters of a rule message or a name that a message repeats, so that it stays short.
const (
	maxMessage = 100
	maxName    = 40
)

// ruleText writes a CEL rule for a note. A rule with a message shows the message first, because
// it says in words what the rule wants, and then the rule itself. A messageExpression is CEL too,
// so it says nothing more than the rule here.
func ruleText(rule kube.TransitionRule) string {
	message := strings.TrimSuffix(strings.TrimSpace(rule.Message), ".")
	// A rule can span several lines; a note is one line.
	ruleLine := strings.Join(strings.Fields(rule.Rule), " ")
	if message == "" {
		return strconv.Quote(ruleLine)
	}
	return fmt.Sprintf("%q (%s)", shorten(message, maxMessage), ruleLine)
}

// shorten cuts text after limit characters and ends it with an ellipsis.
func shorten(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// validateResource checks the written resource as the Kubernetes API server checks it when it is
// created: the schema, formats, list types, embedded objects and the CEL rules. The check fills
// in defaults on a copy, as the API server does; the written resource keeps no default. A build
// with the tag slim runs only some of these checks; see kube.SkippedChecks.
func (a *Adapter) validateResource(version string, document *yaml.Node) error {
	var decoded any
	if err := document.Decode(&decoded); err != nil {
		return err
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return err
	}
	problems, err := a.kubernetes.Validate(version, data)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		list := &placedList{}
		for i, problem := range problems {
			problems[i] = a.interfacePath(version, problem)
			item := &placed{err: errors.New(problems[i]), kubernetes: true}
			if match := kubernetesField.FindStringSubmatch(problems[i]); match != nil {
				item.field = match[1]
			}
			list.items = append(list.items, item)
		}
		list.text = fmt.Sprintf("the Kubernetes API server would reject the %s resource: %s", a.Resource.Kind, strings.Join(problems, "; "))
		return list
	}
	return nil
}

// specPath is a field path under spec at the start of a Kubernetes message, such as
// "spec.tls.mode: Invalid value: ...".
var specPath = regexp.MustCompile(`^spec(?:\.([\w-]+)([^\s:]*))?: `)

// interfacePath writes the field of a Kubernetes message as the field of the Condition that the
// user wrote, such as interface.tls.mode for spec.tls.mode, with the renames undone. Kubernetes
// may repeat the path as "<path> in body"; that one changes too.
func (a *Adapter) interfacePath(version, problem string) string {
	match := specPath.FindStringSubmatchIndex(problem)
	if match == nil {
		return problem
	}
	path := problem[:match[1]-2]
	written := "interface"
	if match[2] >= 0 {
		written += "." + a.interfaceField(version, problem[match[2]:match[3]]) + problem[match[4]:match[5]]
	}
	rest := strings.ReplaceAll(problem[match[1]:], path+" in body", written+" in body")
	return written + ": " + rest
}

// jsonObject turns a written resource into JSON values. Whole numbers become int64, as the
// Kubernetes client libraries expect.
func jsonObject(document *yaml.Node) (map[string]any, error) {
	var decoded any
	if err := document.Decode(&decoded); err != nil {
		return nil, err
	}
	data, err := json.Marshal(decoded)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := utiljson.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	return object, nil
}

// describe writes a YAML value for a message.
func describe(value *yaml.Node) string {
	switch {
	case value.Kind == yaml.MappingNode:
		return "a mapping"
	case value.Kind == yaml.SequenceNode:
		return "a list"
	case value.ShortTag() == "!!str":
		return fmt.Sprintf("the text %q", value.Value)
	}
	return value.Value
}

var notNameCharacters = regexp.MustCompile(`[^a-z0-9-]+`)
var dashes = regexp.MustCompile(`-{2,}`)
var dns1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func isDNS1123Label(value string) bool {
	return len(value) <= 63 && dns1123Label.MatchString(value)
}

// resourceName makes the resource name from the Profile name and the Condition name: lower case,
// every other character becomes '-', no repeated '-' and none at the ends.
func resourceName(profileName, conditionName string) (string, error) {
	name := notNameCharacters.ReplaceAllString(strings.ToLower(profileName+"-"+conditionName), "-")
	name = strings.Trim(dashes.ReplaceAllString(name, "-"), "-")
	switch {
	case name == "":
		return "", fmt.Errorf("the Profile name %q and the Condition name %q give no resource name; use names with letters or digits", profileName, conditionName)
	case len(name) > 63:
		return "", fmt.Errorf("the resource name %s has %d characters, but at most 63 are allowed, because the name is used in label values; use a shorter Profile or Condition name", shorten(name, maxName), len(name))
	case !isDNS1123Label(name):
		return "", fmt.Errorf("the resource name %s is not a valid name: lower case letters, digits and '-'", name)
	}
	return name, nil
}

// mapping makes a mapping node from key and value pairs, in order.
func mapping(pairs ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(pairs); i += 2 {
		node.Content = append(node.Content, str(pairs[i].(string)), pairs[i+1].(*yaml.Node))
	}
	return node
}

// str is a string scalar. generate.Plain quotes it where YAML 1.1 readers would take it for a boolean.
func str(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

// get returns the value of key in a mapping node, or nil.
func get(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// text returns the string value of key in a mapping node, or "" when the key is not there. A
// value that is not a string, such as a number, null or a list, is an error.
func text(node *yaml.Node, key string) (string, error) {
	value := get(node, key)
	switch {
	case value == nil:
		return "", nil
	case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str":
		return value.Value, nil
	case value.Kind == yaml.MappingNode:
		return "", fmt.Errorf("%s must be a string, not a mapping", key)
	case value.Kind == yaml.SequenceNode:
		return "", fmt.Errorf("%s must be a string, not a list", key)
	case value.ShortTag() == "!!null":
		return "", fmt.Errorf("%s must be a string, not null", key)
	default:
		return "", fmt.Errorf("%s must be a string, not %s; put it in quotes to use it as text", key, value.Value)
	}
}

// scalar returns the scalar value of key in a mapping node, or "".
func scalar(node *yaml.Node, key string) string {
	value := get(node, key)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}
