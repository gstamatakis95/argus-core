// Tests that what an agent gets wrong is answered with how to put it right.

package server_test

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// said is the whole answer of a tool as it was sent.
func (a agent) said(name string, args map[string]any) string {
	a.t.Helper()
	res, err := a.s.CallTool(a.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		a.t.Fatalf("%s %v: %v", name, args, err)
	}
	b := strings.Builder{}
	for _, c := range res.Content {
		b.WriteString(c.(*mcp.TextContent).Text)
	}
	return strings.ReplaceAll(b.String(), `\"`, `"`)
}

// TestErrorsSayHowToFixThem makes the usual mistakes and looks for the way out in the answer.
func TestErrorsSayHowToFixThem(t *testing.T) {
	u := newUndoing(t)
	add := func(class, name string) map[string]any {
		return map[string]any{"operation": "add_entity", "arguments": map[string]any{"name": name, "class_id": class}}
	}
	for _, c := range []struct {
		tool string
		in   map[string]any
		want string
	}{
		{"search_facts", map[string]any{"query": "seats", "class_id": "Cliant"}, "Did you mean Client (cls_client)?"},
		{"facts_as_of", map[string]any{"subject_id": "Globx"}, "Did you mean Globex (" + u.ids["Globex"] + ")?"},
		{"facts_as_of", map[string]any{"subject_id": "Zzz"}, "search_entities finds entities"},
		{"facts_as_of", map[string]any{"property_id": "colour"}, "There is owns (prp_owns), seats (prp_seats)."},
		{"fact_history", map[string]any{"fact_id": "a_1"}, "give the ids of facts"},
		{"entity_timeline", map[string]any{"entity": "Acme"}, `Did you mean entity_id?`},
		{"entity_timeline", map[string]any{}, `entity_timeline needs "entity_id"`},
		{"search", map[string]any{"query": "x", "limit": "ten"}, "limit of search must be a whole number"},
		{"get_entity", map[string]any{"entity_id": "Acmee"}, "Did you mean Acme"},
		{"read_operation", map[string]any{"operation": "list_entity"}, "Did you mean list_entities"},
		{"find_operations", map[string]any{"area": "facts and stuff"}, "The areas are "},
		{"find_operations", map[string]any{"words": "x"}, "It takes "},
		{changes, add("Cliant", "Hooli"), "Did you mean Client (cls_client)?"},
		{changes, map[string]any{"operation": "add_entity", "arguments": map[string]any{"nam": "x"}},
			"Did you mean name?"},
		{changes, map[string]any{"operation": "edit_ontology", "arguments": map[string]any{"ops": []any{
			map[string]any{"op": "rename", "target": "cls_companyy", "label": "Firm"}}}},
			"Did you mean Company (cls_company)?"},
		{changes, map[string]any{"operation": "edit_ontology", "arguments": map[string]any{"ops": []any{
			map[string]any{"op": "add_property", "id": "prp_x", "label": "x"}}}}, `add_property needs`},
		{"suggest_fact", map[string]any{"subject": "Globx", "property": "seats", "object": 3, "why": "x"}, "Globex"},
		{"suggest_fact", map[string]any{"subject": "Hooli", "subject_class": "Compny", "property": "seats", "object": 3,
			"why": "x"}, "Did you mean Company (cls_company)?"},
	} {
		if text := u.said(c.tool, c.in); !strings.Contains(text, c.want) {
			t.Errorf("%s %v\n got  %s\n want %s", c.tool, c.in, text, c.want)
		}
	}
}

// TestNamesStandForIDs gives the names of things where the tools take ids.
func TestNamesStandForIDs(t *testing.T) {
	u := newUndoing(t)
	for tool, in := range map[string]map[string]any{
		"facts_as_of":     {"subject_id": "acme", "property_id": "Seats"},
		"get_entity":      {"entity_id": "Acme"},
		"entity_timeline": {"entity_id": "Acme"},
		"neighbours":      {"entity_id": "Acme"},
	} {
		text := u.said(tool, in)
		if strings.Contains(text, `"error"`) || !strings.Contains(text, "seats") && !strings.Contains(text, "Globex") {
			t.Errorf("%s %v: %s", tool, in, text)
		}
	}
}
