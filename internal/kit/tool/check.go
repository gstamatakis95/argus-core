// Checking the arguments of a tool against its schema, with an answer that says how to put them right.

package tool

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Check says what is wrong with the arguments of a call and what to pass instead, empty when they fit. An agent may
// give its name to every tool, also to those that have no use for it.
func (t Tool) Check(raw []byte) string {
	in := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "The arguments must be a JSON object. " + t.takes()
		}
	}
	props, _ := t.InputSchema["properties"].(map[string]any)
	for _, name := range basic.SortedKeys(in) {
		p, ok := props[name].(map[string]any)
		if !ok && name == "agent" {
			continue
		}
		if !ok {
			hint := cmp.Or(textutil.Meant(name, textutil.Names(basic.SortedKeys(props))), t.takes())
			return fmt.Sprintf("%s has no argument %q. %s", t.Name, name, hint)
		}
		if want := misfit(p, in[name]); want != "" {
			return fmt.Sprintf("%s of %s must be %s.", name, t.Name, want)
		}
	}
	for _, name := range t.required() {
		if in[name] == nil || in[name] == "" {
			about := ""
			if p, _ := props[name].(map[string]any); p["description"] != nil {
				about = fmt.Sprintf(" %s: %v", name, p["description"])
			}
			return fmt.Sprintf("%s needs %q.%s", t.Name, name, about)
		}
	}
	return ""
}

// required are the names of the arguments that must be there.
func (t Tool) required() []string {
	list, _ := t.InputSchema["required"].([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// takes lists the arguments of a tool, the ones that must be there first.
func (t Tool) takes() string {
	props, _ := t.InputSchema["properties"].(map[string]any)
	if len(props) == 0 {
		return "It takes no arguments."
	}
	must := t.required()
	names := slices.Clone(must)
	for _, n := range basic.SortedKeys(props) {
		if !slices.Contains(must, n) {
			names = append(names, n+" (optional)")
		}
	}
	return "It takes " + strings.Join(names, ", ") + "."
}

// kinds are the types of a schema, in words.
var kinds = map[string]string{"string": "a text", "integer": "a whole number", "number": "a number",
	"boolean": "true or false", "array": "a list", "object": "an object"}

// misfit says what a value should be, empty when it fits or the schema does not say. Null counts as left out.
func misfit(p map[string]any, v any) string {
	if v == nil {
		return ""
	}
	if list, ok := p["enum"].([]any); ok && !slices.Contains(list, v) {
		words := make([]string, 0, len(list))
		for _, x := range list {
			words = append(words, fmt.Sprint(x))
		}
		return "one of " + strings.Join(words, ", ")
	}
	var types []string
	switch x := p["type"].(type) {
	case string:
		types = []string{x}
	case []any:
		for _, one := range x {
			types = append(types, fmt.Sprint(one))
		}
	default:
		return ""
	}
	words := make([]string, 0, len(types))
	for _, one := range types {
		if isA(one, v) {
			return ""
		}
		if kinds[one] != "" {
			words = append(words, kinds[one])
		}
	}
	return strings.Join(words, " or ")
}

// isA tells whether a JSON value has a type of a schema.
func isA(kind string, v any) bool {
	switch x := v.(type) {
	case string:
		return kind == "string"
	case bool:
		return kind == "boolean"
	case float64:
		return kind == "number" || kind == "integer" && x == float64(int64(x))
	case []any:
		return kind == "array"
	case map[string]any:
		return kind == "object"
	}
	return true
}
