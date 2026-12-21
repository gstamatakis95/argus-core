// eval-temporal against the committed Python result (eval_results/temporal-heuristic.json).

package evals

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// TestTemporalWorldMatchesPython checks the calls and the knowable timeline against the Python world's sizes.
func TestTemporalWorldMatchesPython(t *testing.T) {
	calls, accs, err := BuildTemporalWorld(11, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 80 || len(accs) != 8 || calls[0].Text == "" {
		t.Fatalf("%d calls, %d accounts", len(calls), len(accs))
	}
	n := 0
	for _, xs := range Knowable(calls) {
		n += len(xs)
	}
	if n != 54 {
		t.Errorf("%d gold intervals, want 54", n)
	}
}

// TestTemporalMatchesPython runs every phase and compares every figure but the version counts, which depend on how
// the stores split their tables.
func TestTemporalMatchesPython(t *testing.T) {
	if testing.Short() {
		t.Skip("reads the 80 calls six times")
	}
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	be, _ := heuristic("heuristic")
	h := &pipeline.Harness{Env: pe, Ctx: ctx, Backend: be, Cfg: pipeline.DefaultConfig()}
	res, err := RunTemporal(pe, h, 11, 4, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	got, err := roundTrip(res)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("../../eval_results/temporal-heuristic.json")
	if err != nil {
		t.Fatal(err)
	}
	delete(got, "versions")
	delete(want, "versions")
	checkSame(t, "temporal", got, want)
	checkSame(t, "temporal", want, got)
}
