// A test that a benchmark world runs the algorithms its environment chooses, and that the worlds of another
// environment do not.

package evals

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// propertiesFound is how many properties discovery finds in a gold set with some algorithms.
func propertiesFound(t *testing.T, choices algo.Choices) int {
	t.Helper()
	e, err := pipeline.OpenEnv(context.Background(), dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.Algorithms = choices
	w, err := e.NewWorld(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	g, err := LoadGold("saas_support", "")
	if err != nil {
		t.Fatal(err)
	}
	loc, err := pipeline.IngestGold(w, g, g.Docs("train"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range loc.All() {
		ids = append(ids, v.DocID)
	}
	if _, err := w.Discover(extraction.NewHeuristic(), extraction.DefaultParams(), ids); err != nil {
		t.Fatal(err)
	}
	o, err := w.Ontology()
	if err != nil {
		t.Fatal(err)
	}
	return len(o.ActiveProperties(""))
}

// TestWorldRunsTheChosenAlgorithms compares the standard discovery with a much stricter one.
func TestWorldRunsTheChosenAlgorithms(t *testing.T) {
	c, err := algo.Parse("discovery=:min_docs=15,min_pairs=40")
	if err != nil {
		t.Fatal(err)
	}
	strict, standard := propertiesFound(t, c), propertiesFound(t, nil)
	if strict >= standard {
		t.Fatalf("the strict discovery found %d properties and the standard one %d", strict, standard)
	}
}
