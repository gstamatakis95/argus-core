// Answers over MCP are short unless the agent asks for all of them. Only here: rules and services that call the same
// tools get every field.

package mcp

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
)

// wordy are the tools whose answers hold more than an agent needs most of the time.
var wordy = []string{"diff_points", "facts_in_range", "get_entity", "get_ontology", "review_queue", "search",
	"search_facts", "what_changed"}

// listed is the schema of a tool as agents see it, small because every session reads it: without titles, which say the
// name of an argument again, and without saying that what may be left out may also be null. A wordy tool also takes how
// much of its answer the agent wants.
func listed(t tool.Tool) map[string]any {
	schema := maps.Clone(t.InputSchema)
	delete(schema, "title")
	own, _ := schema["properties"].(map[string]any)
	props := make(map[string]any, len(own)+1)
	for name, p := range own {
		props[name] = plain(p)
	}
	if slices.Contains(wordy, t.Name) {
		props["detail"] = map[string]any{"type": "string", "enum": []any{"short", tool.Full}}
	}
	schema["properties"] = props
	return schema
}

// plain is the schema of one argument without its title and without null.
func plain(p any) any {
	m, ok := p.(map[string]any)
	if !ok {
		return p
	}
	out := maps.Clone(m)
	delete(out, "title")
	if v, ok := out["default"]; ok && v == nil {
		delete(out, "default")
	}
	kinds, _ := m["anyOf"].([]any)
	kinds = slices.DeleteFunc(slices.Clone(kinds), func(k any) bool {
		one, _ := k.(map[string]any)
		return one["type"] == "null"
	})
	if len(kinds) != 1 {
		return out
	}
	delete(out, "anyOf")
	if one, ok := kinds[0].(map[string]any); ok {
		maps.Copy(out, one)
	}
	return out
}

// asked takes the detail out of the arguments of a wordy tool, and reads how many entries the agent wants. The first
// result says whether the answer is to be cut.
func asked(name string, raw []byte) (bool, int, []byte) {
	in := map[string]any{}
	if !slices.Contains(wordy, name) || len(raw) > 0 && json.Unmarshal(raw, &in) != nil {
		return false, 0, raw
	}
	limit, _ := in["limit"].(float64)
	detail, given := in["detail"]
	if given {
		delete(in, "detail")
		if b, err := json.Marshal(in); err == nil {
			raw = b
		}
	}
	return detail != tool.Full, int(limit), raw
}

// short cuts an answer. A list stays a list when nothing was cut from it.
func short(out any, rows int) (any, error) {
	if m, ok := out.(map[string]any); ok && m["error"] != nil {
		return out, nil
	}
	v, cuts, err := tool.Short(out, rows)
	if err != nil || len(cuts) == 0 {
		return v, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		m = map[string]any{"items": v}
	}
	m["cut"] = cuts
	m["note"] = `Narrow the question, give a limit, or ask again with detail "full".`
	return m, nil
}
