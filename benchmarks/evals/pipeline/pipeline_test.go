// A test that the day on which the evaluations ask what holds is after everything the gold sets say.

package pipeline

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestEvalDayIsAfterTheGoldSets checks every document and every end of a fact, and that the day itself decides.
func TestEvalDayIsAfterTheGoldSets(t *testing.T) {
	for _, domain := range []string{"saas_support", "insurance_claims"} {
		s, err := gold.Generate(domain, 7)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range s.Documents {
			if d.Date >= evalDay {
				t.Errorf("%s is dated %s", d.ID, d.Date)
			}
		}
		for _, f := range s.Facts {
			if f.ValidTo >= evalDay || f.ValidFrom >= evalDay {
				t.Errorf("a fact holds from %s to %s", f.ValidFrom, f.ValidTo)
			}
		}
	}
	if holdsNow(store.Row{"valid_to": evalDay}) || !holdsNow(store.Row{"valid_to": "2027-01-01"}) {
		t.Error("what holds does not depend on evalDay")
	}
}
