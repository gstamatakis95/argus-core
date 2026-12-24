// Tests of the news for an agent: everything that changed since it last looked, once, in one call.

package server_test

import (
	"testing"
)

// kindOf reads the counts of one kind from the news.
func kindOf(t *testing.T, news map[string]any, kind string) [3]float64 {
	t.Helper()
	all, _ := news["changed"].(map[string]any)
	k, _ := all[kind].(map[string]any)
	if k == nil {
		t.Fatalf("no %s in %v", kind, news)
	}
	n := func(name string) float64 { x, _ := k[name].(float64); return x }
	return [3]float64{n("new"), n("changed"), n("ended")}
}

// TestNewsSinceTheLastLook looks, changes things, and looks again.
func TestNewsSinceTheLastLook(t *testing.T) {
	u := newUndoing(t)
	look := func(in map[string]any) map[string]any {
		out, bad := u.call("what_changed", in)
		if bad {
			t.Fatal(out)
		}
		return out
	}
	me := map[string]any{"agent": "Hermes"}
	first := firstLooks(t, look, me)
	u.does(changes, "add_fact", "default", map[string]any{"subject_id": u.ids["Globex"], "property_id": "prp_seats",
		"value": 5})
	u.does(changes, "edit_ontology", "default", map[string]any{"ops": []any{
		map[string]any{"op": "rename", "target": "cls_client", "label": "Buyer"}}})
	u.does(changes, "edit_fact", "default", map[string]any{"fid": u.ids["seats"], "edit": map[string]any{"value": 12}})
	u.does(changes, "merge_entities", "default", map[string]any{"sources": []any{u.ids["Acme Inc"]},
		"target": u.ids["Acme"]})
	sug, bad := u.call("suggest_fact", map[string]any{"subject": "Initech", "property": "owns", "object": "Globex",
		"why": "They said so.", "agent": "Hermes"})
	if bad {
		t.Fatal(sug)
	}
	other := look(map[string]any{"agent": "Iris", "since": first["until"]})
	news := look(me)
	for who, n := range map[string]map[string]any{"another agent": other, "the agent": news} {
		if kindOf(t, n, "facts") != [3]float64{2, 0, 1} || kindOf(t, n, "classes") != [3]float64{0, 1, 0} {
			t.Errorf("%s is told %v", who, n)
		}
	}
	if w, _ := news["waiting_for_a_person"].(map[string]any); w["suggestions"] != 1.0 {
		t.Errorf("a suggestion waits, and the news say %v", w)
	}
	if out, bad := u.call(changes, map[string]any{"operation": "decide_suggestion", "decided_by_person": true,
		"arguments": map[string]any{"suggestion_id": sug["id"], "action": "reject", "note": "No."}}); bad {
		t.Fatal(out)
	}
	mine, _ := look(me)["your_suggestions"].([]any)
	if len(mine) != 1 || field(mine[0], "status") != "rejected" || field(mine[0], "note") != "No." {
		t.Errorf("the suggestion of the agent was rejected, and it is told %v", mine)
	}
}

// firstLooks looks for the first time and once more, and returns the first news.
func firstLooks(t *testing.T, look func(map[string]any) map[string]any, me map[string]any) map[string]any {
	t.Helper()
	first := look(me)
	if first["note"] == nil || kindOf(t, first, "facts") != [3]float64{2, 0, 0} ||
		kindOf(t, first, "entities") != [3]float64{4, 0, 0} || kindOf(t, first, "classes") != [3]float64{2, 0, 0} {
		t.Errorf("the first look: %v", first)
	}
	if again := look(me); again["note"] != nil || again["since"] != first["until"] ||
		kindOf(t, again, "facts") != [3]float64{} {
		t.Errorf("nothing changed, and yet: %v", again)
	}
	return first
}
