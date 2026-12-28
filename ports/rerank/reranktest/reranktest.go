// Package reranktest is the contract of a reranker (ports/rerank.Reranker) as tests. Every reranker passes Run.
package reranktest

import (
	"context"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
)

// Candidates are a few of each kind, best first, as a search hands them over. All have a vector and two have no path.
func Candidates() []rerank.Candidate {
	return []rerank.Candidate{
		{ID: "e1", Kind: "entities", Title: "Acme Corp", Text: "Acme Corp is an account.", Score: 0.05,
			Vector: []float32{1, 0}},
		{ID: "f1", Kind: "facts", Title: "Acme Corp uses Bulk Export", Text: "Acme Corp uses Bulk Export", Score: 0.04,
			Hops: 1, Vector: []float32{0.8, 0.6}},
		{ID: "f2", Kind: "facts", Title: "Acme Corp subscribes to Summit", Text: "Acme Corp subscribes to Summit",
			Score: 0.03, Hops: 1, Vector: []float32{0, 1}},
		{ID: "c1", Kind: "chunks", Title: "Call with Globex", Text: "Globex asked about seats.", Score: 0.02, Hops: -1,
			Vector: []float32{0.6, 0.8}},
		{ID: "c2", Kind: "chunks", Title: "", Text: "", Score: 0.02, Hops: -1, Vector: []float32{1, 0}},
	}
}

// Run checks what every search relies on. The reranker must be able to answer, a model or a service behind it is faked.
func Run(t *testing.T, r rerank.Reranker) {
	t.Helper()
	if r.Info().Name == "" {
		t.Error("a reranker has a name")
	}
	for name, cs := range map[string][]rerank.Candidate{"none": nil, "one": Candidates()[:1], "all": Candidates()} {
		t.Run(name, func(t *testing.T) { check(t, r, cs) })
	}
}

// check asks twice about some candidates and looks at the scores.
func check(t *testing.T, r rerank.Reranker, cs []rerank.Candidate) {
	req := rerank.Request{Query: "Which plan does Acme Corp subscribe to?", Candidates: slices.Clone(cs)}
	first, err := r.Rerank(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Candidates, slices.Clone(cs)) {
		t.Error("the request was changed")
	}
	again, err := r.Rerank(context.Background(), req)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Errorf("the same question gave %v and then %v (%v)", first, again, err)
	}
	seen := map[string]bool{}
	for _, s := range first {
		known := slices.ContainsFunc(cs, func(c rerank.Candidate) bool { return c.ID == s.ID })
		if !known || seen[s.ID] || math.IsNaN(s.Relevance) || math.IsInf(s.Relevance, 0) {
			t.Errorf("%+v is not one score of one candidate", s)
		}
		seen[s.ID] = true
	}
	if got := rerank.Order(cs, first); len(got) != len(cs) {
		t.Errorf("%d candidates became %d", len(cs), len(got))
	}
}
