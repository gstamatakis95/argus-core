// Tests of the last step of a search: one order over all kinds, scores that fall along it, and a reranker that fails.

package search

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// backwards is a reranker that turns the order around, or fails.
type backwards struct{ err error }

// Info names it.
func (backwards) Info() rerank.Info { return rerank.Info{Name: "backwards"} }

// Rerank gives the last candidate the best score.
func (b backwards) Rerank(_ context.Context, r rerank.Request) ([]rerank.Score, error) {
	var out []rerank.Score
	for i, c := range r.Candidates {
		out = append(out, rerank.Score{ID: c.ID, Relevance: float64(i)})
	}
	return out, b.err
}

// threeKinds are candidates of different kinds, two of them with the same id.
func threeKinds() []candidate {
	made := func(kind, id string, score float64) candidate {
		return candidate{Fused: Fused{ID: id, Score: score, Explain: &Explain{}}, kind: kind, doc: Doc{"text": id}}
	}
	return []candidate{made("facts", "x", 0.2), made("chunks", "x", 0.9), made("entities", "y", 0.5)}
}

// TestReorder checks that the reranker orders the candidates of all kinds as one list, that the scores stay those of
// the fusion and fall, and that a reranker that fails leaves the order of the fusion.
func TestReorder(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	for _, c := range []struct {
		name  string
		order rerank.Reranker
		by    string
		want  []string
	}{
		{"turned around", backwards{}, "backwards", []string{"facts", "entities", "chunks"}},
		{"failed", backwards{err: errors.New("away")}, "none", []string{"chunks", "entities", "facts"}},
	} {
		got, by := reorder(t.Context(), &plan{order: c.order}, threeKinds())
		var kinds []string
		var scores []float64
		for _, g := range got {
			kinds, scores = append(kinds, g.kind), append(scores, g.Score)
			if g.Explain.Reranker != c.by {
				t.Errorf("%s: %s says it was ranked by %q", c.name, g.kind, g.Explain.Reranker)
			}
		}
		if by != c.by || !slices.Equal(kinds, c.want) || !slices.Equal(scores, []float64{0.9, 0.5, 0.2}) {
			t.Errorf("%s: %v %v by %s", c.name, kinds, scores, by)
		}
	}
	for _, outcome := range []string{"ok", "failed"} {
		tags := map[string]string{"reranker": "backwards", "outcome": outcome}
		if n := mem.Total("argus.search.reranks", tags); n != 1 {
			t.Errorf("counted %v rerankers %s, want 1", n, outcome)
		}
	}
}
