// Tests that a gate fails when what it needs to measure anything was not there.

package evals

import (
	"maps"
	"testing"
)

// gateNamed is the row of the gate whose name starts with a text.
func gateNamed(t *testing.T, gates []M, start string) M {
	t.Helper()
	for _, g := range gates {
		if s := g["gate"].(string); len(s) >= len(start) && s[:len(start)] == start {
			return g
		}
	}
	t.Fatalf("no gate %q", start)
	return nil
}

// TestGoldGatesWithoutAValueFail fails a gate without a value, except those a quick run leaves out, which it marks.
func TestGoldGatesWithoutAValueFail(t *testing.T) {
	known := map[string]bool{}
	for _, quick := range []bool{false, true} {
		for _, g := range EvaluateGates(M{}, quick) {
			k := g["metric"].(string)
			known[k] = true
			if out := quick && quickLeavesOut[k]; (g["left_out"] == true) != out || (g["passed"] == nil) != out {
				t.Errorf("quick %v: %v", quick, g)
			}
		}
	}
	for k := range quickLeavesOut {
		if !known[k] {
			t.Errorf("a quick run leaves out %q, which is no gate", k)
		}
	}
	if g := EvaluateGates(M{"ece": 0.01}, true); gateNamed(t, g, "Calibration error")["passed"] != true {
		t.Error("a value that is there was left out")
	}
	if s := summary(EvaluateGates(M{}, false), 0, nil); len(s["failed"].([]any)) != len(Gates) {
		t.Errorf("summary %v", s)
	}
}

// temporalResult is a result in which every hard temporal gate measured something and passes.
func temporalResult() M {
	return M{"invariants": M{"date_order": M{"tx_chain": 0}, "with_people": M{"tx_chain": 0}},
		"append_only": M{"versions": 40, "violations": 0}, "diff_consistent": M{"pairs": 25, "mismatches": 0},
		"source_deletion": M{"cascade": M{"evidence": 1}, "derived_rows_left": 0, "facts_without_source": 0,
			"append_only_violations": 0, "belief_before_deletion_intact": true},
		"effective_dated_change": M{"ok": true}, "past_reproducible": M{"steps": 3, "mismatches": 0},
		"order_invariance": M{"orders": 2, "different": 0}, "human_edits_kept": M{"facts_edited": 13,
			"overwritten_by_agent": 0}, "as_of_valid": M{"probes": 9, "accuracy": 1.0}, "one_value_at_a_time": M{
			"violations": 0}, "duplicates": M{"accounts": 2, "left_after_merge": 0}}
}

// TestTemporalGatesNeedSomethingToMeasure takes away what each gate tries, one at a time.
func TestTemporalGatesNeedSomethingToMeasure(t *testing.T) {
	for _, c := range []struct{ gate, part, key string }{{"B1 ", "append_only", "versions"},
		{"B1 ", "source_deletion", "cascade"}, {"B2 ", "invariants", "with_people"},
		{"B7 ", "diff_consistent", "pairs"}, {"B8 ", "source_deletion", "cascade"},
		{"B10 ", "effective_dated_change", "ok"}, {"B3 ", "past_reproducible", "steps"},
		{"B4 ", "order_invariance", "orders"}, {"B5 ", "human_edits_kept", "facts_edited"},
		{"B6 ", "as_of_valid", "probes"}, {"B9 ", "duplicates", "accounts"}} {
		r := temporalResult()
		if g := gateNamed(t, temporalGates(r), c.gate); g["passed"] != true || g["value"] != 0 {
			t.Errorf("measured: %v", g)
		}
		part := maps.Clone(r[c.part].(M))
		part[c.key], r[c.part] = 0, part
		if g := gateNamed(t, temporalGates(r), c.gate); g["passed"] != false || g["value"] != nil {
			t.Errorf("without %s: %v", c.key, g)
		}
	}
}

// TestKnowledgeGatesNeedSomethingToMeasure scores passes that did nothing: nothing was merged right, retired right,
// undone or kept out.
func TestKnowledgeGatesNeedSomethingToMeasure(t *testing.T) {
	m := M{}
	scorePairs(m, nil, nil, func([2]string) bool { return true })
	scoreRetired(m, nil, nil, make([]string, len(scenarioFacts)))
	m["undo_exact"] = undoExact(check{}, check{})
	admitted, _, err := (&kworld{}).inventing(nil)
	if err != nil {
		t.Fatal(err)
	}
	m["unsupported_admitted"] = admitted
	gates := knowledgeResult(m, nil, nil)["gates"].([]M)
	for _, name := range []string{"Automatic merges", "Suggestions that", "Retired facts that", "Undo restores",
		"Unsupported sentences"} {
		if g := gateNamed(t, gates, name); g["passed"] != false || g["value"] != nil {
			t.Errorf("%v", g)
		}
	}
	yes, no := check{tried: true, ok: true}, check{tried: true}
	if undoExact(yes, yes) != 1.0 || undoExact(yes, no) != 0.0 || undoExact(yes, check{}) != nil ||
		undoExact(check{}, no) != 0.0 {
		t.Error("undoing is scored wrong")
	}
}
