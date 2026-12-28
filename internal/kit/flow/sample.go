// Examples of values, for a trial of a rule in which nothing is sent.

package flow

import "github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"

// Sample makes a value of a type.
func Sample(t *jq.Type) any {
	if t == nil {
		return nil
	}
	switch t.Kind {
	case jq.Bool:
		return false
	case jq.Number:
		return float64(1)
	case jq.String:
		if len(t.Words) > 0 {
			return t.Words[0]
		}
		return "example"
	case jq.Array:
		return []any{Sample(t.Item)}
	case jq.Object:
		out := map[string]any{}
		for k, f := range t.Fields {
			out[k] = Sample(f)
		}
		return out
	}
	return nil
}
