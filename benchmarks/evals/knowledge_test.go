// eval-knowledge against the committed result (benchmarks/results/knowledge-scenario.json).

package evals

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// TestKnowledgeScenarioMatchesTheRecording runs the scenario and compares every metric, gate and pass count.
func TestKnowledgeScenarioMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	res, err := RunKnowledge(ctx, pe)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Plain(res)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("../results/knowledge-scenario.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "knowledge", got, want)
	checkSame(t, "knowledge", want, got)
}
