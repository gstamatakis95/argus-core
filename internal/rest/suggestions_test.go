// Tests of the routes a person uses to accept or reject what agents suggest, from the agent's call to the facts list.

package rest

import (
	"testing"
)

// waiting reads the summary's count of waiting suggestions.
func (l client) waiting() float64 {
	l.t.Helper()
	return l.obj("GET", "/ui/summary", nil, nil)["suggestions"].(float64)
}

// TestSuggestionRoutes suggests a fact and reports one as wrong, then accepts the first and rejects the second.
func TestSuggestionRoutes(t *testing.T) {
	l := loaded(t)
	const list, args = "/review/suggestions", `{"subject": "Acme Corp", "property": "subscribes to", "object": "Launch",
		"why": "their order form says Launch", "agent": "Scout"}`
	made := l.tool("suggest_fact", args)["out"].(map[string]any)
	l.want(made["status"] == "waiting", "made %v", made)
	id := l.items("/ui/entities", map[string]string{"q": "Borealis"})[0]["id"].(string)
	e := l.tool("get_entity", `{"entity_id": "`+id+`"}`)["out"].(map[string]any)
	fact := e["facts"].([]any)[0].(map[string]any)["id"].(string)
	wrong := l.tool("report_wrong_answer", `{"fact_id": "`+fact+`", "why": "never so"}`)["out"].(map[string]any)
	l.want(wrong["status"] == "waiting", "wrong %v", wrong)
	l.want(l.waiting() == 2, "two wait, not %v", l.waiting())

	page := l.obj("GET", list, map[string]string{"limit": "0"}, nil)
	l.want(page["total"] == 2.0 && len(page["items"].([]any)) == 0, "count only %v", page)
	l.do(400, "GET", list, map[string]string{"state": "lost"}, nil)
	decide := func(id any) string { return list + "/" + id.(string) + "/decision" }
	l.do(400, "POST", decide(made["id"]), nil, map[string]any{"action": "maybe"})
	l.do(404, "POST", decide("sug_nope"), nil, map[string]any{"action": "accept"})

	yes := l.obj("POST", decide(made["id"]), nil, map[string]any{"action": "accept", "reviewer": "Dana"})
	l.want(yes["status"] == "accepted" && yes["fact_id"] != nil, "accepted %v", yes)
	l.want(l.suggestedBy("Acme", yes["fact_id"]) == "Scout", "the fact names the agent")
	no := l.obj("POST", decide(wrong["id"]), nil, map[string]any{"action": "reject", "note": "it is right"})
	l.want(no["status"] == "rejected", "rejected %v", no)
	l.want(l.suggestedBy("Borealis", fact) == nil, "the reported fact stays")
	l.want(l.waiting() == 0, "none waits, not %v", l.waiting())
	past := l.obj("GET", list, map[string]string{"state": "rejected"}, nil)["items"].([]any)
	l.want(len(past) == 1 && past[0].(map[string]any)["note"] == "it is right", "rejected list %v", past)
}

// suggestedBy finds a live fact in the facts list and returns the agent that suggested it.
func (l client) suggestedBy(q string, id any) any {
	l.t.Helper()
	page := l.obj("GET", "/ui/facts", map[string]string{"q": q, "limit": "100"}, nil)
	for _, f := range page["items"].([]any) {
		if m := f.(map[string]any); m["id"] == id {
			l.want(m["state"] == "committed", "state %v", m["state"])
			return m["suggested_by"]
		}
	}
	l.t.Fatalf("fact %v is not in the list", id)
	return nil
}
