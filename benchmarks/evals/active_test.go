// eval-active against the first version. The first version's worlds are not reproducible from run to run (the fact
// names that give the ids include the random property ids), so the test pins what is: given one world, the first
// version's own extraction of insurance_claims seed 14 with noise, every strategy's session, curve and score match
// run_world exactly.

package evals

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// TestActiveWorldMatchesTheRecording runs every strategy on a world the first version extracted and compares with
// run_world.
func TestActiveWorldMatchesTheRecording(t *testing.T) {
	b, err := os.ReadFile("testdata/active-world.json")
	if err != nil {
		t.Fatal(err)
	}
	var w AWorld
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	world := runWorld(&w, Strategies, review.DefaultWeights(), 5)
	got, err := Plain(world)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("testdata/active-world-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "world", got, want)
	checkSame(t, "world", want, got)
	sum, err := Plain(summarise([]M{world, world}, Strategies))
	if err != nil {
		t.Fatal(err)
	}
	wantSum, err := Load("testdata/active-summary-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "summary", sum, wantSum)
	checkSame(t, "summary", wantSum, sum)
}

// TestActiveGates checks the gate arithmetic on the committed summary: the same values and verdicts.
func TestActiveGates(t *testing.T) {
	want, err := Load("../results/active-test.json")
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := want["summary"].(M)
	got, err := Plain(M{"gates": activeGates(summary)})
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "gates", got["gates"], want["gates"])
}
