//go:build js && wasm

// Command wasm is the browser build of extension-generator and extension-adapter. It registers
// the global object runtimeConditionsExtensionPlayground with:
//
//   - version: the build version, set with -ldflags "-X main.version=..."
//   - skippedChecks: the Kubernetes API server checks that this build does not run
//   - generate(inputs, options): runs extension-generator
//   - adapt(profile, files, options): runs extension-adapter
//
// Both functions are synchronous, never throw and return {error} on any problem; adapt returns
// {error, problems} for a problem with the Profile. The results also hold source links: which
// lines of the input, the Profile and adapter.yaml each written line came from. build.sh builds
// it with the tag slim; see README.md.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"syscall/js"

	// Named adapter here, because adapt is a function of this file.
	adapter "github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/playground"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/sourcemap"
)

// version is set at build time.
var version = "dev"

func main() {
	js.Global().Set("runtimeConditionsExtensionPlayground", js.ValueOf(map[string]any{
		"version":       version,
		"skippedChecks": list(playground.SkippedChecks()),
		"generate":      js.FuncOf(safe(generate)),
		"adapt":         js.FuncOf(safe(adapt)),
	}))
	select {}
}

// safe turns a panic, such as a call with arguments of the wrong type, into {error}.
func safe(call func(args []js.Value) (any, error)) func(js.Value, []js.Value) any {
	return func(_ js.Value, args []js.Value) (result any) {
		defer func() {
			if recovered := recover(); recovered != nil {
				result = failure(fmt.Errorf("internal error: %v", recovered))
			}
		}()
		value, err := call(args)
		if err != nil {
			return failure(err)
		}
		return value
	}
}

func failure(err error) map[string]any {
	return map[string]any{"error": err.Error()}
}

// generate(inputs: {name, data}[], options: {idPrefix, kind?, version?, renames?})
func generate(args []js.Value) (any, error) {
	values, err := decode(args, 2)
	if err != nil {
		return nil, fmt.Errorf("generate: %w", err)
	}
	inputs, ok := values[0].([]any)
	if !ok {
		return nil, errors.New("generate: inputs must be an array of {name, data}")
	}
	var read []playground.Input
	for i, value := range inputs {
		item, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("generate: inputs[%d] must be an object {name, data}", i)
		}
		name, err := text(item, "name", false)
		if err != nil {
			return nil, fmt.Errorf("generate: inputs[%d]: %w", i, err)
		}
		data, err := text(item, "data", true)
		if err != nil {
			return nil, fmt.Errorf("generate: inputs[%d]: %w", i, err)
		}
		if name == "" {
			name = fmt.Sprintf("input %d", i+1)
		}
		read = append(read, playground.Input{Name: name, Data: data})
	}
	options, ok := values[1].(map[string]any)
	if !ok {
		return nil, errors.New("generate: options must be an object {idPrefix, kind?, version?, renames?}")
	}
	var generateOptions playground.GenerateOptions
	if generateOptions.IDPrefix, err = text(options, "idPrefix", false); err != nil {
		return nil, fmt.Errorf("generate: options: %w", err)
	}
	if generateOptions.Kind, err = text(options, "kind", false); err != nil {
		return nil, fmt.Errorf("generate: options: %w", err)
	}
	if generateOptions.Version, err = text(options, "version", false); err != nil {
		return nil, fmt.Errorf("generate: options: %w", err)
	}
	if renames, found := options["renames"]; found && renames != nil {
		list, ok := renames.([]any)
		if !ok {
			return nil, errors.New("generate: options: renames must be an array of strings such as type=networkType")
		}
		for i, value := range list {
			rename, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("generate: options: renames[%d] must be a string such as type=networkType", i)
			}
			generateOptions.Renames = append(generateOptions.Renames, rename)
		}
	}
	result, err := playground.Generate(read, generateOptions)
	if err != nil {
		return nil, err
	}
	extensions := []any{}
	for _, extension := range result.Extensions {
		extensions = append(extensions, map[string]any{
			"id":             extension.ID,
			"kind":           extension.Kind,
			"version":        extension.Version,
			"interfaceTypes": list(extension.InterfaceTypes),
			"files":          files(extension.Files),
			"starterProfile": extension.StarterProfile,
			"links":          fileLinks(extension.Links),
		})
	}
	return map[string]any{"extensions": extensions, "files": files(result.Files), "warnings": list(result.Warnings)}, nil
}

// adapt(profile: string, files: {[path]: string}, options?: {namespace?})
func adapt(args []js.Value) (any, error) {
	values, err := decode(args, 3)
	if err != nil {
		return nil, fmt.Errorf("adapt: %w", err)
	}
	profile, ok := values[0].(string)
	if !ok {
		return nil, errors.New("adapt: profile must be a string with the Profile YAML")
	}
	catalog, ok := values[1].(map[string]any)
	if !ok {
		return nil, errors.New("adapt: files must be an object that maps each path to its text, as generate returns it")
	}
	read := map[string]string{}
	for name, value := range catalog {
		data, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("adapt: files[%q] must be a string", name)
		}
		read[name] = data
	}
	var adaptOptions playground.AdaptOptions
	switch options := values[2].(type) {
	case nil:
	case map[string]any:
		if adaptOptions.Namespace, err = text(options, "namespace", false); err != nil {
			return nil, fmt.Errorf("adapt: options: %w", err)
		}
	default:
		return nil, errors.New("adapt: options must be an object {namespace?}")
	}
	result, err := playground.Adapt(profile, read, adaptOptions)
	if err != nil {
		// The problems say which lines of the Profile each problem is about.
		return map[string]any{"error": err.Error(), "problems": jsProblems(result.Problems)}, nil
	}
	written := []any{}
	for _, resource := range result.Written {
		written = append(written, map[string]any{
			"condition": resource.Condition, "apiVersion": resource.APIVersion, "kind": resource.Kind, "name": resource.Name,
		})
	}
	return map[string]any{
		"resources": result.Resources, "written": written, "skipped": list(result.Skipped), "notes": list(result.Notes),
		"links": jsLinks(result.Links),
	}, nil
}

// jsLinks writes source links as {from: {start, end}, to: [...], options?: [...]}.
func jsLinks(links []sourcemap.Link) []any {
	out := make([]any, 0, len(links))
	for _, link := range links {
		item := map[string]any{
			"from": map[string]any{"start": link.From.Start, "end": link.From.End},
			"to":   jsTargets(link.To),
		}
		if len(link.Options) > 0 {
			item["options"] = list(link.Options)
		}
		out = append(out, item)
	}
	return out
}

// jsTargets writes targets as {source, start, end}, with input only for "input" and path only
// for "adapter".
func jsTargets(targets []sourcemap.Target) []any {
	out := make([]any, 0, len(targets))
	for _, target := range targets {
		item := map[string]any{"source": target.Source, "start": target.Start, "end": target.End}
		switch target.Source {
		case "input":
			item["input"] = target.Input
		case "adapter":
			item["path"] = target.Path
		}
		out = append(out, item)
	}
	return out
}

// jsProblems writes the problems of an Adapt error as {condition, field, to}.
func jsProblems(problems []adapter.Problem) []any {
	out := make([]any, 0, len(problems))
	for _, problem := range problems {
		out = append(out, map[string]any{"condition": problem.Condition, "field": problem.Field, "to": jsTargets(problem.To)})
	}
	return out
}

// fileLinks writes the source links of each file, by its path.
func fileLinks(links map[string][]sourcemap.Link) map[string]any {
	out := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(links)) {
		out[name] = jsLinks(links[name])
	}
	return out
}

// decode reads the first count arguments as JSON values; a missing or undefined argument is nil.
// It goes through JSON.stringify, because a JavaScript error inside Value.Get, such as from a
// getter, cannot be recovered in Go, while one inside Value.Call becomes a panic that safe turns
// into {error}.
func decode(args []js.Value, count int) ([]any, error) {
	stringify := js.Global().Get("JSON").Get("stringify")
	values := make([]any, count)
	for i := 0; i < count && i < len(args); i++ {
		encoded := stringify.Invoke(args[i])
		if encoded.Type() != js.TypeString {
			continue // undefined, a function or a symbol
		}
		if err := json.Unmarshal([]byte(encoded.String()), &values[i]); err != nil {
			return nil, fmt.Errorf("argument %d: %w", i+1, err)
		}
	}
	return values, nil
}

// text reads a string field of an object. A missing or null field is "", unless it is required.
func text(object map[string]any, key string, required bool) (string, error) {
	switch value := object[key].(type) {
	case string:
		return value, nil
	case nil:
		if !required {
			return "", nil
		}
	}
	return "", fmt.Errorf("%s must be a string", key)
}

func list(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func files(values map[string]string) map[string]any {
	out := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		out[name] = values[name]
	}
	return out
}
