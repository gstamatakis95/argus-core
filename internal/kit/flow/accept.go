// Whether a value fits what a tool asks for, on types while a rule is checked and on JSON Schema for what a tool of
// another server says of itself.

package flow

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

// keysOf are the names of the fields of a type.
func keysOf(m map[string]*jq.Type) iter.Seq[string] {
	return maps.Keys(m)
}

// accepts tells why a value of one type cannot be given where another is wanted, or nothing when it can.
func accepts(want, got *jq.Type) error {
	if want.Kind == jq.Any || got.Kind == jq.Any {
		return nil
	}
	if (got.Maybe || got.Kind == jq.Null) && !want.Maybe {
		return errors.New("may be missing, say what to use then with (value // other)")
	}
	if got.Kind == jq.Null {
		return nil
	}
	if want.Kind != got.Kind {
		return fmt.Errorf("has to be %s, this is %s", want.Kind, got.Kind)
	}
	switch want.Kind {
	case jq.String:
		return acceptsWords(want.Words, got.Words)
	case jq.Array:
		if want.Item != nil && got.Item != nil {
			return accepts(want.Item, got.Item)
		}
	case jq.Object:
		return acceptsFields(want, got)
	}
	return nil
}

// acceptsWords compares the words two texts can be. A text that can be anything passes.
func acceptsWords(want, got []string) error {
	for _, w := range got {
		if len(want) > 0 && !slices.Contains(want, w) {
			return fmt.Errorf("cannot be %q, it is one of %s", w, strings.Join(want, ", "))
		}
	}
	return nil
}

// acceptsFields compares two objects.
func acceptsFields(want, got *jq.Type) error {
	for _, k := range slices.Sorted(maps.Keys(want.Fields)) {
		t, ok := got.Fields[k]
		if !ok {
			if want.Fields[k].Maybe || want.Fields[k].Kind == jq.Any || got.Open {
				continue
			}
			return fmt.Errorf("needs %s", k)
		}
		if err := accepts(want.Fields[k], t); err != nil {
			return fmt.Errorf("%s %w", k, err)
		}
	}
	return nil
}

// FromSchema reads what a JSON Schema says of a value. What it does not understand passes every check.
func FromSchema(s map[string]any) *jq.Type {
	kinds := map[string]jq.Kind{"string": jq.String, "number": jq.Number, "integer": jq.Number, "boolean": jq.Bool,
		"array": jq.Array, "object": jq.Object, "null": jq.Null}
	name, _ := s["type"].(string)
	kind, ok := kinds[name]
	if !ok {
		return jq.AnyType
	}
	out := &jq.Type{Kind: kind}
	if words, ok := s["enum"].([]any); ok && kind == jq.String {
		for _, w := range words {
			if t, ok := w.(string); ok {
				out.Words = append(out.Words, t)
			}
		}
	}
	if items, ok := s["items"].(map[string]any); ok && kind == jq.Array {
		out.Item = FromSchema(items)
	}
	if kind == jq.Object {
		objectSchema(s, out)
	}
	return out
}

// objectSchema reads the fields of an object.
func objectSchema(s map[string]any, out *jq.Type) {
	out.Fields = map[string]*jq.Type{}
	out.Open = s["additionalProperties"] != false
	required, _ := s["required"].([]any)
	props, _ := s["properties"].(map[string]any)
	for k, v := range props {
		p, _ := v.(map[string]any)
		t := FromSchema(p)
		if !slices.Contains(required, any(k)) {
			t = t.Optional()
		}
		out.Fields[k] = t
	}
}

// Fits tells why a value cannot be given where a type is wanted, or nothing when it can. It is the check of the real
// arguments, right before a call.
func Fits(want *jq.Type, v any) error {
	return accepts(want, typeOf(v))
}

// typeOf is the type of a JSON value.
func typeOf(v any) *jq.Type {
	switch x := v.(type) {
	case map[string]any:
		out := jq.Record(make(map[string]*jq.Type, len(x)))
		for k, y := range x {
			out.Fields[k] = typeOf(y)
		}
		return out
	case []any:
		out := &jq.Type{Kind: jq.Array, Least: len(x)}
		for _, y := range x {
			out.Item = jq.Union(out.Item, typeOf(y))
		}
		return out
	}
	return literal(v)
}
