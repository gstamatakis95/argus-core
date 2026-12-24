// Searching a document store: what is asked, and what comes back with enough said about the ranking that a caller can
// blend it with results of its own.

package documents

import "context"

// The ways a store ranks. A store may know only one of them.
const (
	Lexical = "lexical" // by the words of the text
	Vector  = "vector"  // by likeness of meaning
)

// SearchQuery asks for the passages that fit a text best.
type SearchQuery struct {
	Text       string
	Whole      bool     // rank whole documents instead of passages
	DocIDs     []string // nil for every document, empty for none
	SourceType string
	Methods    []string // Lexical, Vector, every one the store knows when empty
	Pool       int      // how many candidates each method brings, 50 when 0
	Limit      int      // 0 for every candidate
	Vectors    bool     // fill Hit.Vector where the store has one
	At         At
	// Since makes it a question about a period: found is what held at some time from Since up to At.Valid, and not
	// only what holds at At.Valid. A store that does not know when documents end may pass over it.
	Since string
}

// Placed is where one method put a hit: its score, and its rank from 1.
type Placed struct {
	Score float64
	Rank  int
}

// Hit is one result. Document comes without segments, and with its body when whole documents were ranked.
type Hit struct {
	Document Document
	Passage  *Passage // nil when whole documents were ranked
	Score    float64
	Methods  map[string]Placed
	Vector   []float32
}

// Indexed is offered by a store whose search index can be brought up to date, counted and built again. The counts are
// by kind: documents and chunks.
type Indexed interface {
	Refresh(ctx context.Context, s Scope) (int, error)
	Counts(ctx context.Context, s Scope) (map[string]int, error)
	Reindex(ctx context.Context, s Scope) (map[string]int, error)
}
