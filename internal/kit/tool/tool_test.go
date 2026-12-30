// Tool is what the agent tools of the domains have in common. A domain embeds its tools' names, descriptions
// and input schemas as JSON and implements Set, the MCP server and AskService offer the tools of every domain.

package tool_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
)

// Tests of what tools have in common: checking arguments and shortening answers.

// TestCheck gives arguments that do not fit, and some that do.
func TestCheck(t *testing.T) {
	x := tool.Parse([]byte(`[{"name": "look", "input_schema": {"type": "object", "required": ["query"], "properties": {
		"query": {"type": "string", "description": "What to look for."}, "limit": {"type": "integer"},
		"mode": {"type": "string", "enum": ["fast", "slow"]}, "value": {"type": ["string", "number"]},
		"at": {"anyOf": [{"type": "string"}, {"type": "null"}]}}}}]`))[0]
	for in, want := range map[string]string{
		`{"query": "a", "limit": 3, "mode": "fast", "value": 1.5, "at": null, "agent": "Hermes"}`: "",
		`{"query": "a", "mode": null}`:    "",
		`{"query": "a", "limit": 2.5}`:    "limit of look must be a whole number.",
		`{"query": "a", "mode": "quick"}`: "mode of look must be one of fast, slow.",
		`{"query": "a", "value": true}`:   "value of look must be a text or a number.",
		`{"querry": "a"}`:                 `look has no argument "querry". Did you mean query?`,
		`{"zzz": "a"}`:                    `look has no argument "zzz". It takes query, at (optional), `,
		`{}`:                              `look needs "query". query: What to look for.`,
		``:                                `look needs "query"`,
		`[1]`:                             "The arguments must be a JSON object. It takes query",
	} {
		got := x.Check([]byte(in))
		if want == "" && got != "" || !strings.HasPrefix(got, want) {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// TestShort leaves out what says nothing, cuts long lists and says so.
func TestShort(t *testing.T) {
	long := make([]any, 40)
	for i := range long {
		long[i] = map[string]any{"id": i, "none": nil, "off": false, "zero": 0, "explain": "x", "tags": []any{},
			"evidence": []any{map[string]any{"quote": "q", "start": 1, "doc_id": "d"}}}
	}
	in := map[string]any{"none": nil, "score": 1, "body": strings.Repeat("ä", 900), "items": long,
		"rows": []any{map[string]any{"text": strings.Repeat("ä", 900)}}}
	v, cuts, err := tool.Short(in, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	first, _ := json.Marshal(m["items"].([]any)[0])
	if want := `{"evidence":[{"doc_id":"d","quote":"q"}],"id":0,"off":false,"zero":0}`; string(first) != want {
		t.Errorf("an entry is %s, want %s", first, want)
	}
	if _, ok := m["none"]; !ok || m["score"] != nil || m["body"] != in["body"] {
		t.Errorf("the answer itself lost or kept the wrong fields: %v", m)
	}
	if text := m["rows"].([]any)[0].(map[string]any)["text"].(string); !strings.HasSuffix(text, "ä …") {
		t.Errorf("a long text in a list ends with %q", text[len(text)-8:])
	}
	if len(cuts) != 1 || cuts[0] != "items: 25 of 40 are shown" {
		t.Errorf("what was cut is given as %v", cuts)
	}
	if v, cuts, _ = tool.Short(in, 40); len(v.(map[string]any)["items"].([]any)) != 40 || len(cuts) != 0 {
		t.Errorf("a list as long as asked for was cut: %v", cuts)
	}
}
