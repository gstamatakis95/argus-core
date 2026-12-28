// The persisted registry against Postgres: folding the log, old versions, locks, revert, and the ontology on both
// time axes (ported from tests/test_core.py and tests/test_bitemporal.py).

package registry

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// openStore makes a registry over a fresh schema.
func openStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	d := dbtest.Schema(t, store.Migrations(), Migrations())
	ctx := context.Background()
	st, err := store.Open(ctx, d, scope.Default, Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(st), ctx
}

// must panics on an error, which fails the test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestStoreFoldsTheLogAndKeepsOldVersionsReadable ports test_store_folds_the_log_and_keeps_old_versions_readable.
func TestStoreFoldsTheLogAndKeepsOldVersionsReadable(t *testing.T) {
	s, ctx := openStore(t)
	_, failed, v1, err := s.ApplyOps(ctx, baseOps(), "seed", "test", "")
	if err != nil || len(failed) > 0 || v1 != "0.1.0" {
		t.Fatalf("seed: %v %v %s", err, failed, v1)
	}
	res := must(s.Change(ctx, []Op{{"op": "rename", "target": "c_acc", "label": "customer"}}, "human", "george", ""))
	if res.Version != "0.1.1" || len(res.Applied) != 1 {
		t.Fatalf("human change: %+v", res)
	}
	if o := must(s.Ontology(ctx, "")); o.Classes["c_acc"].Label != "customer" {
		t.Error("the rename is not in the latest version")
	}
	if o := must(s.Ontology(ctx, v1)); o.Classes["c_acc"].Label != "account" {
		t.Error("version 0.1.0 is not readable")
	}
	applied, failed, _, err := s.ApplyOps(ctx, []Op{{"op": "rename", "target": "c_acc", "label": "acct"}}, "agent",
		"pipeline", "")
	if err != nil || len(applied) > 0 || len(failed) != 1 || failed[0].Code != "locked" {
		t.Fatalf("agent rename of a locked class: %v %v %v", err, applied, failed)
	}
	checkStoreReads(ctx, t, s, res)
}

// checkStoreReads checks validation, versions, change ops and class history after the folds test's changes.
func checkStoreReads(ctx context.Context, t *testing.T, s *Store, res *Result) {
	t.Helper()
	v := must(s.Validate(ctx, nil, true))
	if v.Total != 0 {
		t.Errorf("validate: %+v", v)
	}
	if _, err := s.Ontology(ctx, "9.9.9"); err == nil || err.Error() != "'unknown ontology version 9.9.9'" {
		t.Errorf("unknown version: %v", err)
	}
	vs := must(s.Versions(ctx))
	if len(vs) != 2 || vs[0].Ops != 5 || vs[1].ChangesetID != res.ChangesetID {
		t.Errorf("versions: %+v", vs)
	}
	ops := must(s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID)}))
	check(t, len(ops) == 1 && store.Str(ops[0], "status") == "accepted", "change ops", ops)
	hist := must(s.St.History(ctx, "class", "c_acc"))
	if len(hist) != 2 {
		t.Errorf("class versions: %d", len(hist))
	}
}

// TestRevertRestoresThePreviousOntology ports test_revert_restores_the_previous_ontology.
func TestRevertRestoresThePreviousOntology(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	r := must(s.Change(ctx, []Op{{"op": "merge", "source": "c_plan", "target": "c_org"}}, "human", "george", ""))
	if o := must(s.Ontology(ctx, "")); o.Resolve("c_plan") != "c_org" {
		t.Fatal("merge did not redirect")
	}
	later := must(s.Change(ctx, []Op{{"op": "set_definition", "target": "c_org", "definition": "x"}}, "human", "g", ""))
	if c := must(s.Revert(ctx, r.ChangesetID, "george", false)); len(c.Conflicts) != 1 {
		t.Fatalf("conflicts: %+v", c)
	}
	if later.Version != "1.0.1" {
		t.Errorf("later: %+v", later)
	}
	rv := must(s.Revert(ctx, r.ChangesetID, "george", true))
	if o := must(s.Ontology(ctx, "")); o.Resolve("c_plan") != "c_plan" || rv.Version != "1.0.2" {
		t.Fatalf("revert: %s %+v", o.Resolve("c_plan"), rv)
	}
	cs := must(s.St.Get(ctx, ChangeSets, r.ChangesetID))
	if store.Str(cs, "status") != "reverted" {
		t.Errorf("status %v", cs)
	}
	if _, err := s.Revert(ctx, "cha_nope", "george", false); err == nil {
		t.Error("revert of an unknown change set")
	}
}

// TestSchemaHasBothAxes ports the schema part of test_schema_has_both_axes.
func TestSchemaHasBothAxes(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "Account", "label": "account"},
		{"op": "add_class", "id": "Plan", "label": "plan"}, {"op": "add_class", "id": "Region", "label": "region"},
		{"op": "add_property", "id": "evaluates", "kind": "object", "label": "evaluates", "domain": "Account",
			"range": "Plan"}}, "seed", "seed", ""))
	time.Sleep(2 * time.Millisecond)
	t0 := bitemporal.Today()
	time.Sleep(2 * time.Millisecond)
	must(s.Change(ctx, []Op{{"op": "rename", "target": "Plan", "label": "tier", "effective": "2026-05-01"},
		{"op": "add_class", "id": "Partner", "label": "partner", "valid_from": "2026-02-01"},
		{"op": "deprecate", "target": "evaluates", "effective": "2026-09-01"}}, "human", "dana", "restructure"))
	at := func(validAt, txAt string) (string, bool, string) {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: validAt, TxAt: txAt}), ""))
		partner := false
		for _, c := range o.ActiveClasses() {
			partner = partner || c.ID == "Partner"
		}
		return o.Classes["Plan"].Label, partner, o.Properties["evaluates"].Status
	}
	axis := func(name, validAt, txAt, label string, partner bool, status string) {
		l, p, st := at(validAt, txAt)
		if l != label || p != partner || st != status {
			t.Errorf("%s: %s %v %s", name, l, p, st)
		}
	}
	axis("now", "", "", "tier", true, "deprecated")
	axis("before the rename", "2026-04-01", "", "plan", true, "accepted")
	axis("before partners", "2026-01-15", "", "plan", false, "accepted")
	axis("before we knew", "", t0, "plan", false, "accepted")
	var open [][3]string
	for _, v := range must(s.St.History(ctx, "class", "Plan")) {
		if store.Str(v, "tx_to") == "" {
			open = append(open, [3]string{store.Str(store.Map(v, "data"), "label"), store.Str(v, "valid_from"),
				store.Str(v, "valid_to")})
		}
	}
	check(t, len(open) == 2 && open[0] == [3]string{"plan", "", "2026-05-01"} &&
		open[1] == [3]string{"tier", "2026-05-01", ""}, "open slices of Plan", open)
	must(s.Change(ctx, []Op{{"op": "set_validity", "target": "Region", "valid_to": "2026-03-01"}}, "human", "dana", ""))
	feb := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-02-01"}), ""))
	check(t, feb.Classes["Region"].Status == "accepted", "Region in February", feb.Classes["Region"].Status)
	apr := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-04-01"}), ""))
	check(t, apr.Classes["Region"].Status == "deprecated", "Region in April", apr.Classes["Region"].Status)
}

// TestSeededIDsMatchTheRecording makes the same two change sets as testdata/ids.json under seed 7 and compares every
// id drawn: new classes, change sets, change ops and the versions of each. The first version's human_ops then tags
// each applied op for review (one version each), which is the review domain's part, the test draws those ids itself.
func TestSeededIDsMatchTheRecording(t *testing.T) {
	var want struct {
		Changesets []string `json:"changesets"`
		ChangeOps  [][]any  `json:"change_ops"`
		Versions   [][]any  `json:"versions"`
		Ontology   any      `json:"ontology"`
	}
	golden(t, "ids.json", &want)
	s, ctx := openStore(t)
	ctx = textutil.WithIDs(ctx, 7)
	r1 := must(s.Change(ctx, []Op{{"op": "add_class", "id": "c_org", "label": "organization"},
		{"op": "add_class", "id": "c_acc", "label": "account", "parent": "c_org", "aliases": []any{"client"}},
		{"op": "add_class", "label": "plan"},
		{"op": "add_property", "id": "p_sub", "kind": "object", "label": "subscribes to", "domain": "c_acc",
			"range": "c_org", "cardinality": "one"}}, "human", "dana", ""))
	for range r1.Applied {
		textutil.NewIDIn(ctx, "v")
	}
	r2 := must(s.Change(ctx, []Op{{"op": "split", "source": "c_acc", "into": []any{map[string]any{"label": "a1"},
		map[string]any{"label": "a2"}}, "keep_source": true}, {"op": "rename", "target": "nope", "label": "x"}},
		"human", "dana", ""))
	if r1.ChangesetID != want.Changesets[0] || r2.ChangesetID != want.Changesets[1] {
		t.Errorf("change sets %s %s, want %v", r1.ChangesetID, r2.ChangesetID, want.Changesets)
	}
	var ops [][]any
	for _, r := range must(s.St.Rows(ctx, ChangeOps, store.Query{})) {
		ops = append(ops, []any{store.Str(r, "changeset_id"), float64(store.Int(r, "idx")), store.Str(r, "id"),
			store.Str(r, "status"), r["note"]})
	}
	sortRows(ops)
	if !reflect.DeepEqual(roundJSON(t, ops), roundJSON(t, want.ChangeOps)) {
		t.Errorf("change ops\n got %v\nwant %v", ops, want.ChangeOps)
	}
	var vs [][]any
	for _, r := range must(s.St.RawRows(ctx, store.Versions, store.Query{})) {
		switch store.Str(r, "kind") {
		case "class", "property", "change_sets", "change_ops":
			vs = append(vs, []any{store.Str(r, "kind"), store.Str(r, "id"), store.Str(r, "vid")})
		}
	}
	sortRows(vs)
	if !reflect.DeepEqual(roundJSON(t, vs), roundJSON(t, want.Versions)) {
		t.Errorf("versions\n got %v\nwant %v", vs, want.Versions)
	}
	if got := roundJSON(t, must(s.Ontology(ctx, "")).ToDict()); !reflect.DeepEqual(got, want.Ontology) {
		t.Errorf("ontology\n got %v\nwant %v", got, want.Ontology)
	}
}

// sortRows sorts rows by their printed form, as the first version's sorted() orders these tuples.
func sortRows(rows [][]any) {
	sort.Slice(rows, func(i, j int) bool { return fmt.Sprint(rows[i]) < fmt.Sprint(rows[j]) })
}

// one applies a single op as the seed and returns its change set.
func one(ctx context.Context, s *Store, op Op) string {
	return must(s.Change(ctx, []Op{op}, "seed", "test", "")).ChangesetID
}

// TestRevertSeesEveryLaterChange reverts without force where a later op changed what only an inverse names, on either
// side, and where the later op is itself a revert.
func TestRevertSeesEveryLaterChange(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, append(baseOps(),
		Op{"op": "add_class", "id": "c_ent", "label": "enterprise", "parent": "c_acc"}), "seed", "test", ""))
	named := one(ctx, s, Op{"op": "set_definition", "target": "c_ent", "definition": "large"})
	merged := one(ctx, s, Op{"op": "merge", "source": "c_acc", "target": "c_org"})
	c := must(s.Revert(ctx, named, "rev", false))
	check(t, len(c.Conflicts) == 1, "the merge moved c_ent", c)
	one(ctx, s, Op{"op": "rename", "target": "c_ent", "label": "big account"})
	c = must(s.Revert(ctx, merged, "rev", false))
	check(t, len(c.Conflicts) == 1, "the rename changed a child of the merged class", c)
	check(t, must(s.Ontology(ctx, "")).Classes["c_ent"].Label == "big account", "label", nil)

	first := one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "tariff"})
	second := one(ctx, s, Op{"op": "set_definition", "target": "c_plan", "definition": "x"})
	must(s.Revert(ctx, first, "rev", true))
	c = must(s.Revert(ctx, second, "rev", false))
	check(t, len(c.Conflicts) == 1, "the first revert changed c_plan", c)
	check(t, must(s.Ontology(ctx, "")).Classes["c_plan"].Label == "plan", "label", nil)
}

// TestRevertOnlyOnce refuses to revert a change set again, with force too.
func TestRevertOnlyOnce(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	cs := one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "tariff"})
	must(s.Revert(ctx, cs, "rev", false))
	one(ctx, s, Op{"op": "rename", "target": "c_plan", "label": "offer"})
	for _, force := range []bool{false, true} {
		_, err := s.Revert(ctx, cs, "rev", force)
		var oe *OpError
		check(t, errors.As(err, &oe) && oe.Code == "reverted", "second revert", err)
	}
	check(t, must(s.Ontology(ctx, "")).Classes["c_plan"].Label == "offer", "label", nil)
}

// TestRevertIgnoresASharedDatatype reverts a range while a later op gave another property the same datatype.
func TestRevertIgnoresASharedDatatype(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, append(baseOps(), Op{"op": "add_property", "id": "p_code", "kind": "data", "label": "code",
		"domain": "c_plan", "range": "integer"}), "seed", "test", ""))
	cs := one(ctx, s, Op{"op": "set_domain_range", "target": "p_seats", "range": "string"})
	one(ctx, s, Op{"op": "set_domain_range", "target": "p_code", "range": "string"})
	c := must(s.Revert(ctx, cs, "rev", false))
	check(t, len(c.Conflicts) == 0, "conflicts", c.Conflicts)
}

// TestChangeOpsSayWhatHappened checks the recorded status, note and op of planned, repeated and refused ops.
func TestChangeOpsSayWhatHappened(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	res := must(s.Change(ctx, []Op{{"op": "deprecate", "target": "p_seats", "effective": "2031-05"},
		{"op": "add_class", "id": "d1", "label": "d1"}, {"op": "add_class", "id": "d1", "label": "d1"},
		{"op": "deprecate", "target": "nope", "effective": "2031"}}, "seed", "test", ""))
	require(t, len(res.Applied) == 2 && len(res.Failed) == 2, "result", res)
	rows := must(s.St.Rows(ctx, ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID),
		Order: []expr.Order{expr.Asc("idx")}}))
	var got []string
	for _, r := range rows {
		got = append(got, store.Str(r, "status")+" "+str(store.Map(r, "op"), "effective")+" "+store.Str(r, "note"))
	}
	want := []string{"accepted 2031-05-01 ", "accepted  ", "skipped  duplicate: id d1 exists",
		"skipped 2031-01-01 missing: unknown class or property 'nope'"}
	check(t, reflect.DeepEqual(got, want), "rows", got)
}

// TestNewIDsMustFitAnIRI refuses new ids that an IRI cannot hold or a property has, and still reads and exports one
// that is in the log.
func TestNewIDsMustFitAnIRI(t *testing.T) {
	s, ctx := openStore(t)
	row := store.Row{"layer": "tbox", "op": Op{"op": "add_class", "id": "my class", "label": "old"},
		"author_kind": "seed", "version": "0.1.0"}
	require(t, s.St.InsertMany(ctx, OpLog, []store.Row{row}) == nil, "log", row)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	ops := []Op{{"op": "add_class", "id": "a b", "label": "x"}, splitPlan(true, "ok", "x", "x>", "y"),
		splitPlan(true, "ok", "x", "p_sub", "y"), {"op": "add_property", "id": "p\"", "kind": "data", "label": "x",
			"domain": "c_org", "range": "string"}, {"op": "add_class", "id": "caf\u00e9/1", "label": "caf\u00e9"},
		{"op": "add_class", "id": "a%20b", "label": "y"}}
	res := must(s.Change(ctx, ops, "seed", "test", ""))
	check(t, len(res.Failed) == 5 && len(res.Applied) == 1, "result", res)
	o := must(s.Ontology(ctx, ""))
	check(t, o.Classes["my class"] != nil && o.Properties["p_sub"] != nil, "ontology", o.ToDict())
}
