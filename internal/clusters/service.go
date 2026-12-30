// Package clusters is the clusters domain: it groups the documents of a namespace on two levels. A pattern is documents
// with the same wording, a topic is documents that mean about the same. People change how the documents are grouped
// until the groups make sense, and pin the ones worth keeping to the graph.
//
// The groups are worked out from the documents when somebody looks, kept in memory while the documents stay as they
// are, and never stored (corpus.go, view.go). Package grouping has the algorithms. For topics by meaning, a job has an
// embedding model read one document of each wording (meaning.go). When somebody turns it on, a language model gives the
// topics names (naming.go, names.go). A pinned cluster is an entity of the graph, and
// new documents that fit are added to it (pins.go, follow.go).
//
// The domain reaches the graph through the port Graph, which core fills.
package clusters

import (
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Node is a pinned cluster as the graph holds it.
type Node struct {
	Kind      pb.Kind
	Entity    string
	Name      string
	LinkClass string // the class whose entities are linked to it, empty for none
	Author    *commonv1.Author
}

// Place is a part of a document: where it is, in characters, and what it says.
type Place struct {
	DocID      string
	Start, End int
	Quote      string
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Classes lists the classes with entities in some documents, the one with the most documents first.
	Classes(ctx context.Context, docs []string) ([]*pb.LinkClass, error)
	// Add makes the entity of a cluster, with its class when the ontology has none yet, and returns its id.
	Add(ctx context.Context, n Node) (string, error)
	// Known returns the entity that stands for a cluster now, which is another one after a merge, and an empty id when
	// people rejected it.
	Known(ctx context.Context, entity string) (id, name string, err error)
	// Connect makes documents the evidence of a cluster and links the entities in them. It passes over what is there
	// already and what people rejected. places reads the parts of the documents to quote.
	Connect(ctx context.Context, n Node, docs []string, places func(docs []string) (map[string]Place, error)) error
	// Touched are the documents that name other entities than at a place in the history of the graph, and the place
	// now. An empty place is none. all tells that these cannot be told one by one, or are more than most.
	Touched(ctx context.Context, since string, most int) (docs []string, now string, all bool, err error)
	// Join says that a pattern is part of a topic.
	Join(ctx context.Context, pattern, topic Node, at Place) error
	// Part takes documents away from a cluster: they are no longer evidence of it, nor of what argus wrote about it.
	Part(ctx context.Context, entity string, docs []string, by *commonv1.Author) error
	// Withdraw takes a cluster out of the graph with what argus wrote about it. It tells whether the entity stays,
	// because people wrote or confirmed facts about it.
	Withdraw(ctx context.Context, entity string, by *commonv1.Author) (kept bool, err error)
}

// Reading is what a pattern was read as: the form that its documents follow, a name for one of them, and where its
// fields go when somebody said so.
type Reading struct {
	Name   string
	Form   form.Form
	Fields []Field
}

// Field says where a gap of a form goes.
type Field struct {
	Name   string // of the gap
	Thing  bool   // it names a thing, else it is a fact
	Called string // the class of the thing, or what the fact is called
	About  string // for a fact, the gap that names the thing it is about, empty for the document itself
}

// Fields takes the documents of patterns that were read as records with fields, from which facts are made.
type Fields interface {
	// Make starts a kind of records from some documents that follow the form, and returns its id. Nothing of it goes to
	// the graph until a person switches it on.
	Make(ctx context.Context, sc scope.Scope, r Reading, docs []string, by *commonv1.Author) (string, error)
	// Keep says which documents are of the kind now.
	Keep(ctx context.Context, sc scope.Scope, kind string, docs []string) error
	// Drop forgets the kind with what it has in the graph.
	Drop(ctx context.Context, sc scope.Scope, kind string) error
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Graph Graph
	// Embedder is the embedding model of the context's scope, nil when none is set up.
	Embedder func(ctx context.Context) (index.Embedder, error)
	// Fields makes facts of patterns.
	Fields Fields
	// Labels are the groups that documents are in already: the values of fields, and the subjects of taxonomies.
	Labels []Labels
	// LLM is the language model of the steps that may ask one, nil without one.
	LLM llmgateway.Generator

	mu    sync.Mutex
	held  map[scope.Scope]*shelf
	filed map[scope.Scope]int64 // the last window that following was filed for
}

// in is the store of a scope, and a context in it that reads the present.
func (s *Service) in(ctx context.Context, sc scope.Scope) (context.Context, *store.Store, error) {
	st, err := s.Home.For(ctx, sc)
	return store.Live(scope.With(ctx, sc)), st, err
}

// file queues a job, unless the scope has one of its kind with the key.
func (s *Service) file(ctx context.Context, sc scope.Scope, kind, key string, at time.Time) error {
	return s.enqueue(ctx, sc, jobs.Job{Kind: kind, DedupeKey: key, RunAfter: at})
}

// enqueue queues a job as file does.
func (s *Service) enqueue(ctx context.Context, sc scope.Scope, j jobs.Job) error {
	_, err := s.Jobs.Enqueue(ctx, sc, j)
	if errors.Is(err, jobs.ErrDuplicate) {
		return nil
	}
	return err
}

// model is the embedding model of the scope and its name, empty when none is set up.
func (s *Service) model(ctx context.Context) (index.Embedder, string, error) {
	if s.Embedder == nil {
		return nil, "", nil
	}
	e, err := s.Embedder(ctx)
	if err != nil || e == nil {
		return nil, "", err
	}
	return e, e.Name(), nil
}

// kindOf is the kind of an author as rows hold it.
func kindOf(by *commonv1.Author) string {
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		return "agent"
	}
	return "human"
}

// authorOf reads an author from a row.
func authorOf(r store.Row) *commonv1.Author {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if store.Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: store.Str(r, "author")}
}

// when reads an instant from a row or a document, zero when there is none.
func when(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// stamp is an instant of a row for a message.
func stamp(s string) *timestamppb.Timestamp {
	if t := when(s); !t.IsZero() {
		return timestamppb.New(t)
	}
	return nil
}
