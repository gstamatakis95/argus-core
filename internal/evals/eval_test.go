// The CI check of the gold-set evaluation: the saas_support test split with the heuristic backend, scored against
// the committed Python baseline (eval_results/saas_support-test-heuristic.json).

package evals

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// baselineFile is the committed Python result.
const baselineFile = "../../eval_results/saas_support-test-heuristic.json"

// loose are gate inputs that vary from run to run in Python too (ties among review items broken by random ids
// move the refitted calibrator); they are held to a wider tolerance.
var loose = map[string]float64{"ece": 0.01}

// TestSaaSSupportBaseline runs every setting but the ablations and compares the gate inputs with the baseline.
func TestSaaSSupportBaseline(t *testing.T) {
	if testing.Short() {
		t.Skip("the full evaluation takes about a minute")
	}
	u := dbtest.URL(t)
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	be, err := heuristic("heuristic")
	if err != nil {
		t.Fatal(err)
	}
	g, err := LoadGold("saas_support", "")
	if err != nil {
		t.Fatal(err)
	}
	h := &pipeline.Harness{Env: pe, Ctx: ctx, Backend: be, Cfg: pipeline.DefaultConfig()}
	res, err := RunAll(h, g, Options{Runs: 1})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := roundTrip(res)
	if err != nil {
		t.Fatal(err)
	}
	base, err := Load(baselineFile)
	if err != nil {
		t.Fatal(err)
	}
	checkInputs(t, fresh["gate_inputs"].(M), base["gate_inputs"].(M))
	if s := fresh["summary"].(M); s["hard_gates_passed"] != true || len(s["failed"].([]any)) > 0 {
		t.Errorf("gates failed: %v\n%s", s["failed"], SummaryMarkdown(fresh))
	}
	if reg := Regression(fresh, base, 1000); reg["regressed"] != false || reg["same_gold"] != true {
		t.Errorf("regression against the baseline: %v", reg)
	}
	checkSame(t, "end_to_end.t2_instances.triples", path(fresh, "end_to_end", "t2_instances", "triples"),
		path(base, "end_to_end", "t2_instances", "triples"))
	checkSame(t, "gold_schema.t2_instances.triples", path(fresh, "gold_schema", "t2_instances", "triples"),
		path(base, "gold_schema", "t2_instances", "triples"))
	checkSame(t, "end_to_end.t1_schema", path(fresh, "end_to_end", "t1_schema"), path(base, "end_to_end", "t1_schema"))
}

// checkInputs compares every baseline gate input within float tolerance.
func checkInputs(t *testing.T, got, want M) {
	t.Helper()
	for k, w := range want {
		tol := 1e-9
		if x, ok := loose[k]; ok {
			tol = x
		}
		a, okA := num(got[k])
		b, okB := num(w)
		if okA != okB || math.Abs(a-b) > tol {
			t.Errorf("gate input %s = %v, baseline %v", k, got[k], w)
		}
	}
}

// checkSame compares two decoded JSON values, numbers within float tolerance.
func checkSame(t *testing.T, where string, got, want any) {
	t.Helper()
	switch w := want.(type) {
	case M:
		g, ok := got.(M)
		if !ok {
			t.Errorf("%s: got %T, want an object", where, got)
			return
		}
		for k, v := range w {
			checkSame(t, where+"."+k, g[k], v)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: got %v, want %v", where, got, want)
			return
		}
		for i := range w {
			checkSame(t, where, g[i], w[i])
		}
	case float64:
		if g, ok := got.(float64); !ok || math.Abs(g-w) > 1e-9 {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	default:
		if got != want && !strings.HasSuffix(where, "_id") {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	}
}
