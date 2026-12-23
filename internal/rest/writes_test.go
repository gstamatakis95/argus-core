// Tests of what people write over the REST routes: facts on a one-valued property, renames, validity, merges that can
// be undone, drafts of the curator, reviews of a schema change, and the reading of a document that is queued already.

package rest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// wb loads the workbench of the default scope.
func (l client) wb() *wb {
	l.t.Helper()
	w, err := New(l.d, nil).load(scope.With(context.Background(), scope.Default))
	if err != nil {
		l.t.Fatal(err)
	}
	return w
}

// ops applies ops to the ontology.
func (l client) ops(ops ...any) map[string]any {
	l.t.Helper()
	out := l.obj("POST", "/ontology/ops", nil, map[string]any{"ops": ops})
	l.want(len(out["failed"].([]any)) == 0, "ops failed: %v", out["failed"])
	return out
}

// seats is a served API with one account and a one-valued property of accounts, both by id.
func seats(t *testing.T) (client, string) {
	t.Helper()
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.ops(map[string]any{"op": "add_class", "id": "cls_account", "label": "account"},
		map[string]any{"op": "add_property", "id": "prp_seats", "label": "seats", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "one"})
	return l, l.entity("Acme Corp")
}

// entity adds an account.
func (l client) entity(name string) string {
	l.t.Helper()
	raw := string(l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": name, "class_id": "cls_account"}))
	return idRe.FindString(raw)
}

// state adds a value of the property.
func (l client) state(want int, id, value, from, to string) {
	l.t.Helper()
	l.do(want, "POST", "/ui/facts", nil, map[string]any{"subject_id": id, "property_id": "prp_seats", "value": value,
		"valid_from": from, "valid_to": to})
}

// line lists the values of the property with their intervals and states.
func (l client) line(id string) string {
	l.t.Helper()
	rows, err := l.wb().rows(knowledge.Assertions, expr.Eq("subject_id", id), expr.Asc("value_norm"))
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%v [%s,%s) %s", r["value"], store.Str(r, "valid_from"), store.Str(r, "valid_to"),
			store.Str(r, "status")))
	}
	return strings.Join(out, "; ")
}

// TestFactsTakeTheirPlace adds values of a one-valued property before, after and at the start of others.
func TestFactsTakeTheirPlace(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2024-01-01", "")
	l.state(201, id, "30", "2026-01-01", "")
	l.state(201, id, "20", "2025-01-01", "")
	want := "10 [2024-01-01,2025-01-01) superseded; 20 [2025-01-01,2026-01-01) superseded; 30 [2026-01-01,) committed"
	l.want(l.line(id) == want, "got  %s\nwant %s", l.line(id), want)
	other := l.entity("Borealis Ltd")
	l.state(201, other, "10", "2026-01-01", "")
	l.state(201, other, "20", "2026-01-01T00:00:00Z", "")
	want = "10 [2026-01-01,2026-01-01) superseded; 20 [2026-01-01,) committed"
	l.want(l.line(other) == want, "got  %s\nwant %s", l.line(other), want)
	l.state(400, other, "9", "2024-03-01", "2024-03-01T00:00:00+00:00")
	l.state(400, other, "9", "2024-03-02", "2024-03-01")
}

// TestFactsAddedAtOnce adds values of a one-valued property at the same time. One is current in the end.
func TestFactsAddedAtOnce(t *testing.T) {
	l, id := seats(t)
	var all sync.WaitGroup
	for i := range 6 {
		all.Go(func() {
			fact := map[string]any{"subject_id": id, "property_id": "prp_seats", "value": fmt.Sprint(i),
				"valid_from": fmt.Sprintf("2026-01-0%d", i+1)}
			send(t, l.srv.URL, step{Method: "POST", Path: "/ui/facts", JSON: fact}, nil)
		})
	}
	all.Wait()
	line := l.line(id)
	l.want(strings.Count(line, "committed") == 1 && strings.Count(line, ";") == 5, "timeline %s", line)
}

// TestRenameChecksItsDayFirst renames with a day that is none, and one to come. Nothing may be left behind.
func TestRenameChecksItsDayFirst(t *testing.T) {
	l, id := seats(t)
	path := "/ui/entities/" + id
	for _, day := range []string{"garbage", "2999-01-01"} {
		l.do(400, "PATCH", path, nil, map[string]any{"name": "Renamed", "effective": day})
	}
	w := l.wb()
	rules, err := w.r.ActiveRules(w.ctx, "must_link")
	l.want(err == nil && len(rules) == 0, "rules %v %v", rules, err)
	log, err := w.rows(knowledge.Oplog, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range log {
		l.want(store.Map(r, "op")["op"] != "rename_entity", "logged %v", r["op"])
	}
	out := l.obj("PATCH", path, nil, map[string]any{"name": "Renamed", "effective": "now"})
	w = l.wb()
	rules, err = w.r.ActiveRules(w.ctx, "must_link")
	l.want(err == nil && out["changed"] == true && len(rules) == 1 && w.label(id) == "Renamed", "%v %v", out, rules)
	l.want(l.obj("PATCH", path, nil, map[string]any{"name": "Renamed"})["changed"] == false, "changed again")
}

// TestValidityOfAnEntity refuses an interval that holds at no point.
func TestValidityOfAnEntity(t *testing.T) {
	l, id := seats(t)
	path := "/temporal/entities/" + id + "/validity"
	for _, to := range []string{"2020-01-01", "2025-01-01", "2025-01-01T00:00:00Z"} {
		l.do(400, "POST", path, nil, map[string]any{"valid_from": "2025-01-01", "valid_to": to})
		l.do(400, "POST", "/ui/entities", nil, map[string]any{"name": "New " + to, "class_id": "cls_account",
			"valid_from": "2025-01-01", "valid_to": to})
	}
	l.do(200, "POST", path, nil, map[string]any{"valid_from": "2025-01-01", "valid_to": "2025-01-02"})
	l.do(404, "POST", "/temporal/entities/ent_nope/validity", nil, map[string]any{})
}

// TestMergesCanBeUndone merges over both routes and takes the merges back.
func TestMergesCanBeUndone(t *testing.T) {
	l, a := seats(t)
	b, c := l.entity("Beta"), l.entity("Gamma")
	l.do(404, "POST", "/ui/entities/merge", nil, map[string]any{"target": a, "sources": []string{b, "ent_nope"}})
	l.want(l.wb().label(b) == "Beta" && len(l.list("/resolution/merges", nil)) == 0, "half a merge")
	out := l.obj("POST", "/ui/entities/merge", nil, map[string]any{"target": a, "sources": []string{a, b}})
	l.want(fmt.Sprint(out["merged"]) == "["+b+"]" && out["into"] == a, "merged %v", out)
	l.do(200, "POST", "/entities/merge", nil, map[string]any{"target": a, "source": c})
	ms := l.list("/resolution/merges", nil)
	l.want(len(ms) == 2, "merges %v", ms)
	for _, m := range slices.Backward(ms) {
		l.do(200, "POST", "/resolution/merges/"+m["id"].(string)+"/undo", nil, map[string]any{})
	}
	w := l.wb()
	for _, id := range []string{b, c} {
		e, err := w.k.Entity(w.ctx, id)
		l.want(err == nil && store.Str(e, "id") == id && store.Str(e, "status") == "active", "%v %v", e, err)
	}
}

// changeSet reads a change set.
func (l client) changeSet(id string) map[string]any {
	l.t.Helper()
	return l.obj("GET", "/changesets/"+id, nil, nil)
}

// TestDraftsApplyOnce applies a draft of the curator twice, and things that are no such draft.
func TestDraftsApplyOnce(t *testing.T) {
	l, _ := seats(t)
	draft := func(says string) string {
		return l.obj("POST", "/curator", nil, map[string]any{"message": says})["changeset_id"].(string)
	}
	id := draft("rename account to customer")
	apply := "/curator/" + id + "/apply"
	l.want(l.obj("POST", apply, nil, nil)["applied"] == 1.0, "not applied")
	before := l.changeSet(id)
	l.want(before["status"] == "accepted" && before["version_after"] != nil, "applied as %v", before)
	l.do(409, "POST", apply, nil, nil)
	l.want(fmt.Sprint(l.changeSet(id)) == fmt.Sprint(before), "changed to %v", l.changeSet(id))
	l.do(404, "POST", "/curator/cha_0000000000000000/apply", nil, nil)
	sets := l.list("/changesets", nil)
	for _, cs := range sets {
		if cs["kind"] != "curator" {
			l.do(409, "POST", "/curator/"+cs["id"].(string)+"/apply", nil, nil)
			l.want(l.changeSet(cs["id"].(string))["status"] == cs["status"], "changed %v", cs)
		}
	}
	l.want(len(sets) == 2, "change sets %v", sets)
	var codes [4]int
	next, all := draft("add class partner"), sync.WaitGroup{}
	for i := range codes {
		all.Go(func() {
			codes[i], _, _ = send(t, l.srv.URL, step{Method: "POST", Path: "/curator/" + next + "/apply"}, nil)
		})
	}
	all.Wait()
	n := 0
	for _, c := range codes {
		n += map[int]int{200: 1, 409: 100}[c]
	}
	l.want(n == 301, "answers %v", codes)
}

// TestFailedCorrectionsLandOnTheirOp rejects a class, which is retired last, and renames another to a name that is
// taken. The note goes to the rename.
func TestFailedCorrectionsLandOnTheirOp(t *testing.T) {
	l, _ := seats(t)
	ctx := context.Background()
	reg, err := l.d.Reg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := reg.St.Insert(ctx, registry.ChangeSets, store.Row{"status": "applied", "kind": "discovery",
		"author": "agents", "created_at": store.Now()})
	if err != nil {
		t.Fatal(err)
	}
	ops := []registry.Op{{"op": "add_class", "id": "cls_one", "label": "one"},
		{"op": "add_class", "id": "cls_two", "label": "two"}}
	if _, failed, _, err := reg.ApplyOps(ctx, ops, "agent", "agents", cs); err != nil || len(failed) > 0 {
		t.Fatal(failed, err)
	}
	ids := make([]string, len(ops))
	for i, op := range ops {
		if ids[i], err = reg.St.Insert(ctx, registry.ChangeOps, store.Row{"changeset_id": cs, "idx": i, "op": op,
			"status": "applied", "confidence": 1.0, "support": 0, "evidence": []any{}}); err != nil {
			t.Fatal(err)
		}
	}
	path := "/changesets/" + cs + "/decisions"
	reject := map[string]any{"op_id": ids[0], "action": "reject", "reason": "wrong_type"}
	l.do(400, "POST", path, nil, map[string]any{"decisions": []any{reject,
		map[string]any{"op_id": ids[1], "action": "shrug"}}})
	rules, err := l.wb().r.ActiveRules(ctx, "")
	l.want(err == nil && len(rules) == 1 && l.changeSet(cs)["status"] == "applied", "half a review: %v", rules)
	out := l.obj("POST", path, nil, map[string]any{"decisions": []any{reject,
		map[string]any{"op_id": ids[1], "action": "edit", "op": map[string]any{"label": "account"}}}})
	l.want(len(out["failed"].([]any)) == 1 && out["applied"] == 1.0, "review %v", out)
	for i, op := range l.changeSet(cs)["ops"].([]any) {
		note := loose.String(op.(map[string]any)["note"])
		l.want(strings.HasPrefix(note, "correction failed") == (i == 1), "op %d has the note %q", i, note)
	}
}

// TestCompareNamesWhoChangedWhat compares two versions with a third after them.
func TestCompareNamesWhoChangedWhat(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	version := func(who string, op map[string]any) string {
		return loose.String(l.obj("POST", "/ontology/ops", nil,
			map[string]any{"ops": []any{op}, "reviewer": who})["version"])
	}
	v := []string{version("zed", map[string]any{"op": "add_class", "id": "cls_a", "label": "a"}),
		version("ann", map[string]any{"op": "deprecate", "target": "cls_a"}),
		version("bob", map[string]any{"op": "add_class", "id": "cls_b", "label": "b"})}
	for _, c := range []struct{ from, to, want string }{{v[0], v[1], "map[ann:1]"}, {v[0], v[2], "map[ann:1 bob:1]"},
		{v[1], v[2], "map[bob:1]"}, {"0.0.0", v[0], "map[zed:1]"}, {v[2], v[0], "map[]"}, {v[0], "0.0.0", "map[]"}} {
		out := l.obj("GET", "/ui/team/compare", map[string]string{"frm": c.from, "to": c.to}, nil)
		l.want(fmt.Sprint(out["people"]) == c.want, "%s to %s: %v, want %s", c.from, c.to, out["people"], c.want)
	}
}

// TestLearnFromTwice queues the reading of one document twice.
func TestLearnFromTwice(t *testing.T) {
	t.Setenv("ARGUS_READ_NEW", "all")
	l, _ := seats(t)
	raw := l.do(201, "POST", "/documents", nil, map[string]any{"format": "transcript_text",
		"content": calls["call-1"], "ref": "call-1"})
	id, ctx := idRe.FindString(string(raw)), scope.With(context.Background(), scope.Default)
	for range 2 {
		ps, err := l.d.Extraction.Progress(ctx, []string{id})
		l.want(err == nil && ps[id].Unread(), "the document is %v %v", ps[id], err)
		if err := l.d.learnFrom(ctx, id, ""); err != nil {
			t.Error(err)
		}
	}
}

// TestContradictionKeepsItsSides describes a contradiction whose newer fact is gone.
func TestContradictionKeepsItsSides(t *testing.T) {
	l, id := seats(t)
	l.state(201, id, "10", "2026-01-01", "")
	w := l.wb()
	rows, err := w.rows(knowledge.Assertions, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	d, err := w.describeItem("contradiction", map[string]any{"pair": []any{"ast_nope", rows[0]["id"]}})
	l.want(err == nil && d["newer"] == nil && d["older"].(map[string]any)["id"] == rows[0]["id"], "%v %v", d, err)
}

// TestFilmShowsApprovals tells what approving a held back fact did.
func TestFilmShowsApprovals(t *testing.T) {
	version := func(status, stance string) store.Row {
		return store.Row{"data": map[string]any{"status": status, "assertion_status": stance}}
	}
	for stance, want := range map[string]string{"asserted": "learned", "negated": "denied"} {
		if got := what(version("pending", stance), version("committed", stance)); got != want {
			t.Errorf("approving a fact that is %s is %q", stance, got)
		}
	}
	if got := what(version("committed", "asserted"), version("committed", "asserted")); got != "support" {
		t.Errorf("no change is %q", got)
	}
}
