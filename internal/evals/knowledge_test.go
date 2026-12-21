// eval-knowledge against the committed Python result (eval_results/knowledge-scenario.json).

package evals

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// TestKnowledgeScenarioMatchesPython runs the scenario and compares every metric, gate and pass count.
func TestKnowledgeScenarioMatchesPython(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	res, err := RunKnowledge(ctx, pe.KnowledgeDB())
	if err != nil {
		t.Fatal(err)
	}
	got, err := roundTrip(res)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("../../eval_results/knowledge-scenario.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "knowledge", got, want)
	checkSame(t, "knowledge", want, got)
}
