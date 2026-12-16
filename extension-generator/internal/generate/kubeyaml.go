package generate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Kubernetes reads a manifest as YAML 1.1 and turns it into JSON before it looks at it. So an
// unquoted yes is the boolean true, 012 is the number 10, 2024-01-02 is a date that becomes the
// text 2024-01-02T00:00:00Z, and a mapping key such as y becomes the text "true". The YAML library
// of this tool reads some of these words in another way. readAsKubernetes rewrites a document so
// that each value is what Kubernetes sees, written in plain JSON form, such as 16 for 0x10.

// yamlFloat is how a YAML 1.1 float looks, once the _ separators are removed.
var yamlFloat = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)

// yamlDateFormats are the YAML 1.1 timestamps that Kubernetes reads as dates.
var yamlDateFormats = []string{
	"2006-1-2T15:4:5.999999999Z07:00",
	"2006-1-2t15:4:5.999999999Z07:00",
	"2006-1-2 15:4:5.999999999",
	"2006-1-2",
}

// isPlain is true for a scalar that is written without quotes, block style or an explicit tag.
// Only such a scalar can mean something other than text.
func isPlain(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode &&
		node.Style&(yaml.TaggedStyle|yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
}

// kubernetesScalar says how Kubernetes reads a plain scalar: its tag and its value as JSON writes
// it. ok is false when the value is text, or when JSON cannot hold it (such as .nan), so the
// scalar stays as it is.
func kubernetesScalar(value string) (tag, text string, ok bool) {
	if result, found := yaml11Bools[value]; found {
		return "!!bool", strconv.FormatBool(result), true
	}
	switch value {
	case "", "~", "null", "Null", "NULL":
		return "!!null", "null", true
	}
	if value == "" || !strings.ContainsRune("+-.0123456789", rune(value[0])) {
		return "", "", false
	}
	if value[0] == '.' {
		if number, err := strconv.ParseFloat(value, 64); err == nil {
			return jsonNumber(number)
		}
		return "", "", false
	}
	if date, found := yamlDate(value); found {
		return "!!str", date.Format(time.RFC3339Nano), true
	}
	plain := strings.ReplaceAll(value, "_", "")
	if number, err := strconv.ParseInt(plain, 0, 64); err == nil {
		return "!!int", strconv.FormatInt(number, 10), true
	}
	if number, err := strconv.ParseUint(plain, 0, 64); err == nil {
		return "!!int", strconv.FormatUint(number, 10), true
	}
	if yamlFloat.MatchString(plain) {
		if number, err := strconv.ParseFloat(plain, 64); err == nil {
			return jsonNumber(number)
		}
	}
	if digits, negative := strings.CutPrefix(plain, "-0b"); negative {
		if number, err := strconv.ParseInt("-"+digits, 2, 64); err == nil {
			return "!!int", strconv.FormatInt(number, 10), true
		}
	}
	return "", "", false
}

// jsonNumber writes a number as JSON does. A whole number, such as 1e3, becomes 1000.
func jsonNumber(number float64) (string, string, bool) {
	data, err := json.Marshal(number)
	if err != nil {
		return "", "", false
	}
	text := string(data)
	if strings.ContainsAny(text, ".eE") {
		return "!!float", text, true
	}
	return "!!int", text, true
}

func yamlDate(value string) (time.Time, bool) {
	digits := 0
	for digits < len(value) && value[digits] >= '0' && value[digits] <= '9' {
		digits++
	}
	if digits != 4 || digits == len(value) || value[digits] != '-' {
		return time.Time{}, false
	}
	for _, format := range yamlDateFormats {
		if date, err := time.Parse(format, value); err == nil {
			return date, true
		}
	}
	return time.Time{}, false
}

// readAsKubernetes rewrites node in place, as Kubernetes reads it. It returns a note for each
// mapping key that Kubernetes reads as another word, such as y, which becomes true.
func readAsKubernetes(node *yaml.Node) ([]string, error) {
	var notes []string
	var walk func(node *yaml.Node) error
	walk = func(node *yaml.Node) error {
		switch node.Kind {
		case yaml.ScalarNode:
			if isPlain(node) {
				if tag, text, ok := kubernetesScalar(node.Value); ok {
					node.Tag, node.Value = tag, text
				}
			}
		case yaml.SequenceNode:
			for _, child := range node.Content {
				if err := walk(child); err != nil {
					return err
				}
			}
		case yaml.MappingNode:
			seen := map[string]bool{}
			for i := 0; i+1 < len(node.Content); i += 2 {
				key := node.Content[i]
				name, err := kubernetesKey(key)
				if err != nil {
					return err
				}
				if name != key.Value {
					notes = append(notes, fmt.Sprintf("line %d: Kubernetes reads the key %s as %s, so this tool uses %s too; put the key in quotes, such as %q, if you mean %s", key.Line, key.Value, name, name, key.Value, key.Value))
				}
				if seen[name] {
					return fmt.Errorf("line %d: the key %s is in the mapping twice, as Kubernetes reads it", key.Line, name)
				}
				seen[name] = true
				key.Tag, key.Value = "!!str", name
				if err := walk(node.Content[i+1]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return notes, walk(node)
}

// kubernetesKey returns the text that Kubernetes uses for a mapping key. JSON keys are text, so
// Kubernetes writes a boolean or number key as text, such as true or 16.
func kubernetesKey(key *yaml.Node) (string, error) {
	if key.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("line %d: a mapping key must be a plain value, not a list or a mapping", key.Line)
	}
	if !isPlain(key) {
		return key.Value, nil
	}
	tag, text, ok := kubernetesScalar(key.Value)
	switch {
	case !ok:
		return key.Value, nil
	case tag == "!!null":
		return "", fmt.Errorf("line %d: the key %q is null for Kubernetes; put it in quotes", key.Line, key.Value)
	case tag == "!!str":
		return "", fmt.Errorf("line %d: the key %s is a date for Kubernetes, which it cannot use as a key; put it in quotes", key.Line, key.Value)
	case tag == "!!float":
		number, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return "", err
		}
		return strconv.FormatFloat(number, 'g', -1, 32), nil
	}
	return text, nil
}
