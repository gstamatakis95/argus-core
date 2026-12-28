// A planned change wins over a later one that clashes with it, and an ontology can be read on every day.

package registry

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// change applies ops one change set each and returns the refusal codes, "" for an op that applied.
func change(ctx context.Context, s *Store, ops ...Op) []string {
	var out []string
	for _, op := range ops {
		dry, _, err := s.DryRun(ctx, []Op{cloneOp(op)}, "agent")
		if err != nil {
			panic(err)
		}
		res := must(s.Change(ctx, []Op{op}, "agent", "test", ""))
		code := ""
		if len(res.Failed) > 0 {
			code = res.Failed[0].Code
		}
		if len(dry.Failed) != len(res.Failed) {
			code += " (the dry run disagrees)"
		}
		out = append(out, code)
	}
	return out
}

// TestPlannedChangeWins refuses what would clash on the day a planned change takes effect, and nothing else.
func TestPlannedChangeWins(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	got := change(ctx, s,
		Op{"op": "rename", "target": "c_org", "label": "firm", "effective": "2098-01-01"},
		Op{"op": "add_class", "id": "c_firm", "label": "firm"},
		Op{"op": "add_class", "id": "c_other", "label": "other"},
		Op{"op": "deprecate", "target": "c_other", "effective": "2097-01-01"},
		Op{"op": "add_class", "id": "c_child", "label": "child", "parent": "c_other"},
		Op{"op": "rename", "target": "c_other", "label": "later", "effective": "2097-06-01"},
		Op{"op": "add_class", "id": "c_child", "label": "child"},
		Op{"op": "rename", "target": "c_child", "label": "firm", "effective": "2097-01-01"})
	want := []string{"", "planned", "", "", "planned", "planned", "", "planned"}
	check(t, fmt.Sprint(got) == fmt.Sprint(want), "refusals", got)
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2099-01-01"}), ""))
	check(t, o.Classes["c_org"].Label == "firm" && o.Classes["c_firm"] == nil, "2099", o.ToDict())
	_, _, err := s.DryRun(ctx, []Op{{"op": "add_class", "id": "c_firm", "label": "firm"}}, "agent")
	check(t, err == nil, "dry run", err)
	for _, day := range []string{"", "2097-01-01", "2097-07-01", "2099-01-01"} {
		agree(ctx, t, s, "", bitemporal.Point{ValidAt: day})
		agree(ctx, t, reopened(t, s), "", bitemporal.Point{ValidAt: day})
	}
}

// TestOpsMayWaitForAPlannedOne accepts a property on a class that exists only from a later day.
func TestOpsMayWaitForAPlannedOne(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	must(s.Change(ctx, []Op{{"op": "deprecate", "target": "c_plan", "effective": "2097-01-01"}}, "seed", "test", ""))
	res := must(s.Change(ctx, []Op{{"op": "add_class", "id": "c_new", "label": "new", "effective": "2098-01-01"},
		{"op": "add_property", "id": "p_new", "kind": "data", "range": "string", "label": "size", "domain": "c_new"}},
		"agent", "test", ""))
	check(t, len(res.Failed) == 0, "failed", res.Failed)
	at := func(day string) bool {
		o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: day}), ""))
		return o.Properties["p_new"] != nil
	}
	check(t, !at("2097-05-01") && at("2098-05-01"), "days of the property", nil)
}

// TestLogWithAClashStaysReadable reads a log from before clashes were refused.
func TestLogWithAClashStaysReadable(t *testing.T) {
	s, ctx := openStore(t)
	var rows []store.Row
	for i, op := range []Op{{"op": "add_class", "id": "a", "label": "a"},
		{"op": "rename", "target": "a", "label": "b", "effective": "2026-02-01"},
		{"op": "add_class", "id": "b", "label": "b"}, {"op": "add_class", "id": "c", "label": "c"}} {
		rows = append(rows, store.Row{"layer": "tbox", "op": op, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1)})
	}
	if err := s.St.InsertMany(ctx, OpLog, rows); err != nil {
		t.Fatal(err)
	}
	o := must(s.Ontology(ctx, ""))
	check(t, o.Classes["a"].Label == "b" && o.Classes["b"] == nil && o.Classes["c"] != nil, "today", o.ToDict())
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestMidnightIsItsDate plans a change for a midnight written as an instant, and reads and changes that day by date.
func TestMidnightIsItsDate(t *testing.T) {
	const midnight = "2097-06-01T00:00:00Z"
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	dry, _, err := s.DryRun(ctx, []Op{{"op": "deprecate", "target": "p_seats", "effective": midnight}}, "agent")
	require(t, err == nil && str(dry.Applied[0], "effective") == bitemporal.Micros(time.Date(2097, 6, 1, 0, 0, 0, 0,
		time.UTC)), "dry run", dry)
	got := change(ctx, s, Op{"op": "rename", "target": "c_org", "label": "firm", "effective": midnight},
		Op{"op": "rename", "target": "c_org", "label": "company", "effective": "2097-06-01"},
		Op{"op": "rename", "target": "c_plan", "label": "firm", "effective": "2097-06-02"})
	check(t, strings.Join(got, "") == "", "refusals", got)
	for day, want := range map[string]string{"2097-05-31": "organization", "2097-06-01": "company"} {
		p := bitemporal.Point{ValidAt: day}
		o := must(s.Ontology(store.WithView(ctx, p), ""))
		check(t, o.Classes["c_org"].Label == want, day, o.Classes["c_org"].Label)
		agree(ctx, t, s, "", p)
		agree(ctx, t, reopened(t, s), "", p)
	}
	must(s.Change(ctx, []Op{{"op": "set_validity", "target": "c_plan",
		"valid_from": "2097-06-01T00:00:00.000000+00:00"}}, "seed", "test", ""))
	o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: "2097-06-01"}), ""))
	check(t, o.Classes["c_plan"].Status == "accepted", "c_plan on its first day", o.Classes["c_plan"])
}
