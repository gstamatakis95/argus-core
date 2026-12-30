// Package rerank is the port of the last step of a search: what the search methods found, already joined into one list,
// is put in a better order for the question. Core's own rerankers are in internal/answers/search, and most of them need
// no model. A host plugs in another one with server.Options.Reranker.
package rerank

import (
	"cmp"
	"context"
	"slices"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
)

// Candidate is one thing a search found.
type Candidate struct {
	// ID is unique within a request.
	ID string
	// Kind is entities, facts, chunks, schema or documents.
	Kind string
	// Title is a name, a label or the title of a source, and Text what it says.
	Title, Text string
	// Score is what the search gave it. The candidates of a request come best first.
	Score float64
	// Hops is how many links lie between it and what the question names, -1 when no path was found.
	Hops int
	// Vector is set for a reranker that asks for vectors, when the candidate has one.
	Vector []float32
}

// Request is a question with the candidates to put in order.
type Request struct {
	Query      string
	Candidates []Candidate
	// Models are the models the request chose, for a reranker that calls one.
	Models *commonv1.Models
	// RunID is what the cost of a model is booked on and BudgetUSD the most that run may spend, both empty for none.
	RunID     string
	BudgetUSD float64
}

// Score says how well a candidate answers the question. More is better, and only scores of one answer compare.
type Score struct {
	ID        string
	Relevance float64
}

// Info describes a reranker.
type Info struct {
	// Name is what a search says it was ranked by.
	Name string
	// Vectors asks for the candidates' vectors.
	Vectors bool
}

// Reranker puts candidates in order. It may leave candidates out: they keep their order and follow those it scored.
// It must not change the request. When it fails, the search keeps the order it had.
type Reranker interface {
	Info() Info
	Rerank(ctx context.Context, r Request) ([]Score, error)
}

// Order returns the positions of the candidates in their new order: the scored ones by relevance, then the others.
// Equal candidates keep their order, and scores of candidates that were not asked about are ignored.
func Order(cs []Candidate, scores []Score) []int {
	by := make(map[string]float64, len(scores))
	for _, s := range scores {
		by[s.ID] = s.Relevance
	}
	out := make([]int, len(cs))
	for i := range out {
		out[i] = i
	}
	slices.SortStableFunc(out, func(a, b int) int {
		x, scoredX := by[cs[a].ID]
		y, scoredY := by[cs[b].ID]
		switch {
		case scoredX && scoredY:
			return cmp.Compare(y, x)
		case scoredX:
			return -1
		case scoredY:
			return 1
		}
		return 0
	})
	return out
}
