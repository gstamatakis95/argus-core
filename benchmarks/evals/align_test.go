// eval-align on the demo ontologies the pipeline learns, against the first version's numbers kept by the align
// domain.

package evals

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// TestAlignMatchesTheRecording learns both demo ontologies and compares every metric and the gates.
func TestAlignMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	r, err := RunAlign(ctx, pe, "none")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../internal/align/testdata/eval.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(r)
	_ = json.Unmarshal(gb, &got)
	for _, k := range []string{"domains", "all"} {
		if !reflect.DeepEqual(got[k], want[k]) {
			t.Errorf("%s:\n got %v\nwant %v", k, got[k], want[k])
		}
	}
	if len(r.MissingTerms) > 0 {
		t.Errorf("missing terms: %v", r.MissingTerms)
	}
	for _, g := range r.Gates {
		if !g.Pass && g.Metric != "ece" {
			t.Errorf("gate %s failed: %v", g.Metric, *g.Value)
		}
	}
}
