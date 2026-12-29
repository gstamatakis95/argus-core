// Tests of the examples from the training data, on the fixtures.

package public

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// TestExamplesLeaveOutWhatIsScored gives no sentence away that is asked about.
func TestExamplesLeaveOutWhatIsScored(t *testing.T) {
	ctx := context.Background()
	parts, err := LoadText2KG(ctx, "dev", 1, 13)
	if err != nil {
		t.Fatal(err)
	}
	some := 0
	for _, part := range parts {
		got, err := Text2KGExamples(ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		some += len(got)
		for _, ex := range got {
			if ex.Doc == part.Gold[0].ID || NK(ex.Text) == NK(part.Gold[0].Sent) || len(ex.Facts) == 0 {
				t.Errorf("%s: the examples hold %+v", part.Ontology, ex)
			}
		}
	}
	if some == 0 {
		t.Error("no examples at all")
	}
}

// TestExamplesAreASettingOfTheirOwn runs the setting with examples by the rules, which show none to anybody.
func TestExamplesAreASettingOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	env, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	dir := t.TempDir()
	res, _, err := Run(ctx, env, "text2kg", HeuristicFactory, "heuristic", Options{Split: "dev", N: 1, Seed: 13,
		Setting: "ontology_and_examples"}, dir, dir, "")
	if err != nil || res["setting"] != "ontology_and_examples" {
		t.Fatalf("%v, %v", res["setting"], err)
	}
}
