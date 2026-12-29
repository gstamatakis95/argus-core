// Package records is the records domain: documents with many fields, such as one big JSON object each. It keeps the
// fields of every record where they can be filtered, whatever they are and without any setup (find.go, look.go).
// Records with about the same fields are of one kind (kinds.go). For a kind argus proposes which fields name things and
// which are facts (propose.go), people correct that, and the rules are applied to every record of the kind, old and new
// (follow.go, apply.go). A field that holds the id of another record links the two (links.go, refer.go). No step asks
// a model.
//
// The domain reads documents through ports/documents and reaches the graph through the port Graph, which core fills.
package records

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// The places that the value of a field can go to.
const (
	thing = "thing"
	fact  = "fact"
)

// Rule says where the value of one field goes.
type Rule struct {
	Field    string `json:"field"`
	Goes     string `json:"goes"`
	Name     string `json:"name"`               // the class of the thing, or what the fact is called
	About    string `json:"about,omitempty"`    // for a fact, the field of the thing it is about
	People   bool   `json:"people,omitempty"`   // somebody set it
	Class    string `json:"class,omitempty"`    // the id of the class, once the ontology has it
	Property string `json:"property,omitempty"` // the id of the property of the fact, or of the link to the thing
	Range    string `json:"range,omitempty"`    // the datatype of the fact
	Link     string `json:"link,omitempty"`     // for a thing, what its link to the record is called
	Out      bool   `json:"out,omitempty"`      // people took its class or property out of the ontology
	Of       string `json:"of,omitempty"`       // for a thing that is a record itself, the id of its kind
	By       string `json:"by,omitempty"`       // the field of that kind that has the value
}

// Thing tells whether the field names a thing.
func (r Rule) Thing() bool { return r.Goes == thing }

// Spec is what a kind of record has in the ontology.
type Spec struct {
	Name   string
	Class  string // its id, once the ontology has it
	Out    bool   // people took the class out of the ontology
	Rules  []Rule
	Author *commonv1.Author
}

// Line is a value with its place in the document: Start and End are those of the whole line.
type Line struct {
	Value             string
	Quote             string
	Start, End        int
	ValueAt, ValueEnd int
}

// Named is a thing that a record names.
type Named struct {
	Rule   Rule
	Line   Line
	Entity string // of the record that it is, once that is in the graph
	Self   bool   // it is the record that names it
}

// Stated is a fact that a record states about itself, or about one of its things.
type Stated struct {
	Rule  Rule
	Line  Line
	About int // the place of the thing, or -1
}

// Entry is a record as the graph takes it. Without a class nothing of it is to be in the graph.
type Entry struct {
	Doc     documents.Document
	Older   string // the document of the text before, when this is a newer one
	Changed string // since when what is new in it holds, for a newer one
	Kind    string
	Class   string
	Names   []string // what to call it, the best one first
	At      Line     // where its name stands
	Things  []Named
	Facts   []Stated
	Wrote   json.RawMessage // what the last writing returned
	Claimed func(ctx context.Context, entity string) (bool, error)
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Words gives the class of a kind and its rules their places in the ontology, and adds what the ontology does not
	// have yet. What people took out of the ontology is not added again but marked as out.
	Words(ctx context.Context, s Spec) (Spec, error)
	// Called maps the ids of classes and properties to what they are called now.
	Called(ctx context.Context, ids []string) (map[string]string, error)
	// Write brings the graph in line with a record. It returns the entity of the record and what to pass as Wrote the
	// next time.
	Write(ctx context.Context, e Entry) (entity string, wrote json.RawMessage, err error)
	// Waits tells whether a proposal waits for a person in the context's scope, because of its settings.
	Waits(ctx context.Context) bool
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Graph Graph

	mu    sync.Mutex
	filed map[scope.Scope]int64 // the last window that following was filed for
}

// in is the store of a scope, and a context in it that reads the present.
func (s *Service) in(ctx context.Context, sc scope.Scope) (context.Context, *store.Store, error) {
	st, err := s.Home.For(ctx, sc)
	return store.Live(scope.With(ctx, sc)), st, err
}

// file queues a job, unless the scope has one with the key.
func (s *Service) file(ctx context.Context, sc scope.Scope, key string, at time.Time) error {
	_, err := s.Jobs.Enqueue(ctx, sc, jobs.Job{Kind: FollowKind, DedupeKey: key, RunAfter: at})
	if errors.Is(err, jobs.ErrDuplicate) {
		return nil
	}
	return err
}

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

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

// nullable stores an empty string as NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
