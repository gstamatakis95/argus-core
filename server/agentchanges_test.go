// Tests of trying and undoing: every operation that says it can be undone is tried, done and undone, and the graph is
// compared with what it was before.

package server_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// graphState is every open version of what people see, as JSON by kind and id. Notes to people, the feed and the
// numbers of change sets stay when a change is undone.
func graphState(t *testing.T, d *core.Domains) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, st := range []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store(), d.Aligner.St} {
		rows, err := st.RawRows(t.Context(), store.Versions, store.Query{Where: expr.And(expr.IsNull("tx_to"),
			expr.Not(expr.In("kind", "team_notifications", "team_events", "change_sets", "change_ops")))})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if st == d.RegStore && r["kind"] != "class" && r["kind"] != "property" {
				continue
			}
			b, _ := json.Marshal([]any{r["data"], r["valid_from"], r["valid_to"]})
			out[fmt.Sprintf("%v %v %v", r["kind"], r["id"], r["valid_from"])] = string(b)
		}
	}
	return out
}

// differs lists what two states do not have in common.
func differs(a, b map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if a[k] != b[k] {
			out = append(out, fmt.Sprintf("%s\n  was %s\n  is  %s", k, a[k], b[k]))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[k]; !ok {
			out = append(out, k+" is new: "+b[k])
		}
	}
	return out
}

// undoing is a server with a small graph and an agent in it.
type undoing struct {
	agent
	d    *core.Domains
	ids  map[string]string
	seen map[string]bool
	told bool // a person told the agent what to do
}

// newUndoing makes the graph through the operations themselves.
func newUndoing(t *testing.T) *undoing {
	t.Helper()
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	s := server.Of(d, server.Options{})
	t.Cleanup(s.Close)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	u := &undoing{agent: connect(t, ts.URL, nil), d: d, ids: map[string]string{}, seen: map[string]bool{}}
	add := func(name, operation, key string, args map[string]any) {
		out, _ := u.does(changes, operation, "default", args).(map[string]any)
		id, _ := out[key].(string)
		if id == "" {
			t.Fatalf("%s gave no %s: %v", operation, key, out)
		}
		u.ids[name] = id
	}
	u.does(changes, "edit_ontology", "default", map[string]any{"ops": []any{
		map[string]any{"op": "add_class", "id": "cls_company", "label": "Company", "definition": "A firm."},
		map[string]any{"op": "add_class", "id": "cls_client", "label": "Client", "definition": "A firm that buys."},
		map[string]any{"op": "add_property", "id": "prp_seats", "label": "seats", "definition": "How many seats.",
			"kind": "data", "domain": "cls_company", "range": "integer"},
		map[string]any{"op": "add_property", "id": "prp_owns", "label": "owns", "definition": "Holds.",
			"kind": "object", "domain": "cls_company", "range": "cls_company"}}})
	for _, n := range []string{"Acme", "Acme Inc", "Globex", "Initech"} {
		add(n, "add_entity", "id", map[string]any{"name": n, "class_id": "cls_company"})
	}
	add("seats", "add_fact", "assertion_id", map[string]any{"subject_id": u.ids["Acme"],
		"property_id": "prp_seats", "value": 10})
	add("owns", "add_fact", "assertion_id", map[string]any{"subject_id": u.ids["Acme"], "property_id": "prp_owns",
		"object_id": u.ids["Globex"]})
	return u
}

// roundTrip tries an operation, does it and undoes it, and checks that trying left everything as it was and undoing
// brought it back.
func (u *undoing) roundTrip(operation string, args map[string]any) {
	u.t.Helper()
	u.seen[operation] = true
	before := graphState(u.t, u.d)
	in := map[string]any{"operation": operation, "arguments": args, "agent": "Hermes", "preview": true,
		"decided_by_person": u.told}
	tried, bad := u.call(changes, in)
	if bad {
		u.t.Errorf("trying %s: %v", operation, tried)
		return
	}
	would, _ := tried["would_change"].(map[string]any)
	if things, _ := would["things"].([]any); len(things) == 0 {
		u.t.Errorf("trying %s shows nothing: %v", operation, tried)
	}
	if ds := differs(before, graphState(u.t, u.d)); len(ds) > 0 {
		u.t.Fatalf("trying %s changed\n%s", operation, strings.Join(ds, "\n"))
	}
	delete(in, "preview")
	done, bad := u.call(changes, in)
	if bad {
		u.t.Errorf("%s: %v", operation, done)
		return
	}
	if len(differs(before, graphState(u.t, u.d))) == 0 {
		u.t.Errorf("%s changed nothing", operation)
	}
	undo, _ := done["undo"].(map[string]any)
	if undo == nil {
		u.t.Errorf("%s does not say how to undo it: %v", operation, done)
		return
	}
	undo["agent"] = "Hermes"
	if out, bad := u.call(changes, undo); bad {
		u.t.Errorf("undoing %s: %v", operation, out)
	}
	if ds := differs(before, graphState(u.t, u.d)); len(ds) > 0 {
		u.t.Errorf("undoing %s left\n%s", operation, strings.Join(ds, "\n"))
	}
}

// lastChange adds an entity and is the id of that change.
func (u *undoing) lastChange() string {
	u.t.Helper()
	out, _ := u.call(changes, map[string]any{"operation": "add_entity", "agent": "Hermes",
		"arguments": map[string]any{"name": "Hooli", "class_id": "cls_company"}})
	undo, _ := out["undo"].(map[string]any)
	args, _ := undo["arguments"].(map[string]any)
	return field(args, "change_id")
}

// TestEveryChangeCanBeUndone tries, does and undoes the operations that say so.
func TestEveryChangeCanBeUndone(t *testing.T) {
	u := newUndoing(t)
	acme, twin, globex, seats := u.ids["Acme"], u.ids["Acme Inc"], u.ids["Globex"], u.ids["seats"]
	op := func(m map[string]any) map[string]any { return map[string]any{"ops": []any{m}} }
	u.roundTrip("edit_ontology", addClass("Renewal"))
	u.roundTrip("edit_ontology", op(map[string]any{"op": "merge", "source": "cls_company", "target": "cls_client"}))
	u.roundTrip("edit_ontology", op(map[string]any{"op": "deprecate", "target": "prp_seats"}))
	u.told = true
	u.roundTrip("lock_ontology_element", map[string]any{"target": "cls_client"})
	u.told = false
	u.roundTrip("add_entity", map[string]any{"name": "Umbrella", "class_id": "cls_company"})
	u.roundTrip("edit_entity", map[string]any{"eid": acme, "name": "Acme Corp"})
	u.roundTrip("retype_entities", map[string]any{"ids": []any{acme, twin}, "class_id": "cls_client"})
	u.roundTrip("merge_entities", map[string]any{"sources": []any{twin}, "target": acme})
	u.roundTrip("merge_entities", map[string]any{"sources": []any{acme}, "target": globex})
	u.roundTrip("keep_entities_apart", map[string]any{"a": acme, "b": twin})
	u.roundTrip("set_entity_validity", map[string]any{"eid": acme, "valid_from": "2020-01-01"})
	u.roundTrip("write_entity_summary", map[string]any{"eid": acme, "text": "A firm."})
	u.roundTrip("add_fact", map[string]any{"subject_id": globex, "property_id": "prp_seats", "value": 5})
	u.roundTrip("edit_fact", map[string]any{"fid": seats, "edit": map[string]any{"value": 12}})
	u.roundTrip("set_fact_validity", map[string]any{"fid": seats, "valid_from": "2024-01-01", "valid_to": "2025-01-01"})
	u.told = true
	u.roundTrip("set_review_status", map[string]any{"kind": "fact", "id": seats, "review": "ACCEPTED"})
	u.roundTrip("set_review_status", map[string]any{"kind": "fact", "id": seats, "review": "REJECTED"})
	u.roundTrip("set_review_statuses", map[string]any{"items": []any{
		map[string]any{"kind": "fact", "id": seats, "review": "REVIEWED"},
		map[string]any{"kind": "entity", "id": acme, "review": "ACCEPTED"}}})
	u.told = false
	u.roundTrip("add_guidance", map[string]any{"kind": "forbid_entity", "payload": map[string]any{"name": "Nobody"}})
	u.roundTrip("add_comment", map[string]any{"target_kind": "entity", "target_id": acme, "body": "Is this right?"})
	u.roundTrip("undo_change", map[string]any{"change_id": u.lastChange()})
	u.roundTrip("propose_change", map[string]any{"title": "Add it", "ops": addClass("Offer")["ops"]})
}

// TestUndoAsksBeforeItGoesOverALaterChange refuses to undo what somebody changed since, unless it is forced.
func TestUndoAsksBeforeItGoesOverALaterChange(t *testing.T) {
	u := newUndoing(t)
	fact := u.ids["seats"]
	edit := func(v int) map[string]any {
		out, _ := u.call(changes, map[string]any{"operation": "edit_fact", "agent": "Hermes",
			"arguments": map[string]any{"fid": fact, "edit": map[string]any{"value": v}}})
		undo, _ := out["undo"].(map[string]any)
		if undo == nil {
			t.Fatalf("no way to undo: %v", out)
		}
		fact = field(out["result"], "assertion_id")
		return undo["arguments"].(map[string]any)
	}
	first, second := edit(11), edit(12)
	code, why := u.refused(changes, "undo_change", first)
	if code != http.StatusConflict || !strings.Contains(why, "Hermes") {
		t.Errorf("undoing under a later change answered %v %s", code, why)
	}
	u.does(changes, "undo_change", "default", second)
	u.does(changes, "undo_change", "default", first)
	if code, _ := u.refused(changes, "undo_change", first); code != http.StatusConflict {
		t.Errorf("a second undo answered %v", code)
	}
	if s := text(u.does(reads, "list_agent_changes", "default", nil)); !strings.Contains(s, `"undone_by":"Hermes"`) {
		t.Errorf("the list does not say who undid it: %s", s)
	}
}

// TestEveryOperationSaysHowToUndoIt fails for a change that can neither be tried nor says what to do instead.
func TestEveryOperationSaysHowToUndoIt(t *testing.T) {
	for _, a := range operations.Core().Areas {
		for _, o := range a.Operations {
			if o.Reads != (!o.Tries && o.Undo == "") {
				t.Errorf("%s: a change needs either tries or undo, and what only reads needs neither", o.Name)
			}
		}
	}
}
