// A refused op changes nothing: not what later ops of its call see, not the ontology a dry run returns, not the version
// table and not what the log folds into.

package registry

import (
	"context"
	"fmt"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// splitPlan is a split of c_plan into parts with the ids and labels given in turn.
func splitPlan(keep bool, idsAndLabels ...string) Op {
	var parts []any
	for i := 0; i < len(idsAndLabels); i += 2 {
		parts = append(parts, map[string]any{"id": idsAndLabels[i], "label": idsAndLabels[i+1]})
	}
	return Op{"op": "split", "source": "c_plan", "into": parts, "keep_source": keep}
}

// seeded is a registry with baseOps.
func seeded(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	return s, ctx
}

// TestRefusedOpsChangeNothing applies ops that fail after their first change and compares the ontology.
func TestRefusedOpsChangeNothing(t *testing.T) {
	for _, op := range []Op{splitPlan(false, "x1", "tier", "x2", "bundle"),
		splitPlan(true, "z1", "tier", "z2", "account"), splitPlan(true, "z1", "tier", "c_org", "firm"),
		{"op": "set_domain_range", "target": "p_seats", "domain": "c_org", "range": "bogus"},
		{"op": "_restore", "remove": []any{"c_plan"}, "elements": []any{map[string]any{"id": 7}}}} {
		o := onto(t)
		before := o.Copy()
		_, err := o.Apply(op, "human")
		check(t, err != nil, "refusal of", op)
		check(t, sameOntology(before, o), "changed by a refused op", o.ToDict())
	}
}

// TestOpsAfterARefusedOneSeeNoneOfIt renames a class that a refused split had already retired.
func TestOpsAfterARefusedOneSeeNoneOfIt(t *testing.T) {
	s, ctx := seeded(t)
	res, o, err := s.DryRun(ctx, []Op{splitPlan(false, "x1", "tier", "x2", "bundle"),
		{"op": "rename", "target": "c_plan", "label": "tariff"}}, "seed")
	require(t, err == nil && len(res.Failed) == 1 && res.Failed[0].Index == 0, "failed", res)
	check(t, o.Classes["c_plan"].Label == "tariff" && o.Classes["c_plan"].Status == "accepted" &&
		o.Classes["x1"] == nil, "dry run", o.ToDict())
}

// TestRefusedDomainAndRangeAreBothRefused gives a property a good domain with a bad range.
func TestRefusedDomainAndRangeAreBothRefused(t *testing.T) {
	s, ctx := seeded(t)
	res, o, err := s.DryRun(ctx, []Op{{"op": "set_domain_range", "target": "p_seats", "domain": "c_org",
		"range": "bogus"}}, "seed")
	require(t, err == nil && len(res.Failed) == 1, "failed", res)
	check(t, o.Properties["p_seats"].Domain == "c_acc", "domain", o.Properties["p_seats"].Domain)
}

// TestRefusedSplitWritesNoVersions looks for the first part of a refused split in the version table.
func TestRefusedSplitWritesNoVersions(t *testing.T) {
	s, ctx := seeded(t)
	res := must(s.Change(ctx, []Op{splitPlan(true, "z1", "tier", "z2", "account"),
		{"op": "add_class", "id": "z3", "label": "z3"}}, "seed", "test", ""))
	require(t, len(res.Failed) == 1 && len(res.Applied) == 1, "result", res)
	check(t, len(must(s.St.History(ctx, "class", "z1"))) == 0, "versions of a class that never was", nil)
	check(t, len(must(s.St.History(ctx, "class", "z3"))) == 1, "versions of z3", nil)
}

// TestOpsOnAPhantomAreRefusedAlone adds a class below a part of a refused split: both are refused, the call is not.
func TestOpsOnAPhantomAreRefusedAlone(t *testing.T) {
	s, ctx := seeded(t)
	res, err := s.Change(ctx, []Op{splitPlan(true, "y1", "tier", "y2", "account"),
		{"op": "add_class", "id": "y3", "label": "y3", "parent": "y1"}}, "seed", "test", "")
	require(t, err == nil, "error", err)
	check(t, len(res.Failed) == 2 && res.Failed[1].Code == "missing", "failed", res.Failed)
}

// TestFoldLeavesNoResidue folds a log in which an op no longer applies because of one that names its day.
func TestFoldLeavesNoResidue(t *testing.T) {
	s, ctx := openStore(t)
	var rows []store.Row
	for i, op := range append(baseOps(),
		Op{"op": "rename", "target": "c_org", "label": "firm", "effective": "2026-02-01"},
		splitPlan(true, "x1", "tier", "x2", "firm")) {
		rows = append(rows, store.Row{"layer": "tbox", "op": op, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1)})
	}
	require(t, s.St.InsertMany(ctx, OpLog, rows) == nil, "log", rows)
	for _, day := range []string{"", "2026-03-01"} {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: day}), ""))
		check(t, o.Classes["c_org"].Label == "firm" && o.Classes["x1"] == nil, "fold on day "+day, o.ToDict())
	}
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2026-01-01"}), ""))
	check(t, o.Classes["x1"] != nil && o.Classes["x2"] != nil, "before the rename", o.ToDict())
}
