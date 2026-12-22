// Package search is the port for a search index. Core projects its rows into documents, keeps an index current with
// the version log and asks it to rank candidates; what stores the documents is behind Index: memory in core,
// OpenSearch on the platform. An index never decides who may see a document: every call names the scope, and an
// adapter must confine reads, writes and counts to it.
package search

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Scope is the tenant and namespace a call works in.
type Scope = scope.Scope

// Kinds are the kinds of documents, in build order.
var Kinds = []string{"entities", "facts", "documents", "chunks", "schema"}

// HasVector tells whether documents of a kind carry a vector.
func HasVector(kind string) bool {
	return kind == "entities" || kind == "facts" || kind == "chunks" || kind == "schema"
}

// Query is one ranking request against one kind. A candidate must be live (an active entity, a live fact, an active
// schema element, a passage or document that is not superseded), match every filter, hold at When,
// be one of IDs when they are given, and touch Near when it is given: an entity in it, or a fact with an end in it.
// Vectors asks for the documents' vectors with them; an index may leave them out otherwise.
type Query struct {
	Kind    string
	Text    string
	Vec     []float32
	Size    int
	Filters map[string]any
	When    When
	IDs     map[string]bool
	Near    map[string]bool
	Methods []string
	Vectors bool
}

// Wants tells whether a method ("bm25" or "vector") is asked for; every method is when none is named.
func (q Query) Wants(method string) bool {
	for _, m := range q.Methods {
		if m == method {
			return true
		}
	}
	return len(q.Methods) == 0
}

// Ranked is what an index returns: the ids per list ("lexical", "vector") in rank order, their scores, the
// documents named, and the order the lists were made in. Vector scores are cosines.
type Ranked struct {
	Lists  map[string][]string
	Scores map[string]map[string]float64
	Docs   map[string]Doc
	Order  []string
}

// Index stores and ranks documents. A write is visible to the next Rank of any process.
type Index interface {
	Name() string
	Put(ctx context.Context, s Scope, kind string, docs []Doc) error
	Remove(ctx context.Context, s Scope, kind string, ids []string) error
	Replace(ctx context.Context, s Scope, kind string, docs []Doc) error
	Rank(ctx context.Context, s Scope, q Query) (Ranked, error)
	Counts(ctx context.Context, s Scope) (map[string]int, error)
}

// State is where a scope's documents stand: the newest version applied, the stamps of the sources and the schema
// they were built from, and the embedder of their vectors.
type State struct {
	Cursor   string `json:"cursor"`
	Sources  string `json:"sources"`
	Schema   string `json:"schema"`
	Embedder string `json:"embedder"`
	BuiltAt  string `json:"built_at"`
}

// Keeper is offered by an index that outlives a process and is shared by several: it keeps each scope's State next
// to the documents, so a new process goes on where another stopped and a lost index is rebuilt.
type Keeper interface {
	State(ctx context.Context, s Scope) (State, bool, error)
	Keep(ctx context.Context, s Scope, st State) error
}
