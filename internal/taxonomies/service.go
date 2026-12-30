// Package taxonomies is the taxonomies domain: trees of subjects, from broad to narrow, with the documents that are
// about each. A tree is drafted from the documents (draft.go), brought in from a file (file.go) or started empty. A
// job files new documents as they arrive (follow.go) and looks for changes that the documents call for (keep.go).
// Every change to a tree goes through one place (edit.go) and can be taken back (changes.go).
//
// Package shape has the algorithms, which work without a language model. What a model can add goes through ask.go. The
// domain reads documents through ports/documents, compares texts through shape.Grouper and reaches the graph through
// the port Graph, and core fills the last two.
package taxonomies

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Quote is the part of a document that says what it is about, in characters.
type Quote struct {
	DocID      string
	Start, End int
	Text       string
}

// Node is a subject as the graph holds it.
type Node struct {
	Entity   string // empty for one that is not there yet
	Label    string
	Others   []string
	Taxonomy string
	Broader  string // the entity of the subject above, empty at the top
	Quotes   []Quote
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Show brings the entity of a subject, its link to the one above and the documents that mention it in line, and
	// returns the entity.
	Show(ctx context.Context, n Node) (string, error)
	// Hide takes the entity of a subject out of the graph, with what argus wrote about it.
	Hide(ctx context.Context, entity string) error
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Group shape.Grouper
	Graph Graph
	Gen   port.Generator // the LLM Gateway, nil when there is none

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

// tree reads the row of a taxonomy.
func tree(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, trees, id)
	if err == nil && r == nil {
		err = fault.NotFound("There is no taxonomy %s", id)
	}
	return r, err
}

// of selects the rows of a taxonomy.
func of(id string, more ...expr.Expr) expr.Expr {
	return expr.And(append([]expr.Expr{expr.Eq("taxonomy_id", id)}, more...)...)
}

// load reads a taxonomy as the algorithms use it.
func (*Service) load(ctx context.Context, st *store.Store, tax store.Row) (*shape.Tree, error) {
	id := store.Str(tax, "id")
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(id), Order: byAge})
	if err != nil {
		return nil, err
	}
	learned, err := st.Rows(ctx, profiles, store.Query{Where: of(id)})
	if err != nil {
		return nil, err
	}
	words := map[string]shape.Profile{}
	for _, r := range learned {
		p := shape.Profile{}
		for w := range store.Map(r, "words") {
			p[w] = store.Float(store.Map(r, "words"), w)
		}
		words[store.Str(r, "id")] = p
	}
	at, err := st.Get(ctx, progress, id)
	if err != nil {
		return nil, err
	}
	common := shape.Common{}
	for w := range store.Map(at, "common") {
		common[w] = store.Float(store.Map(at, "common"), w)
	}
	out := make([]shape.Subject, len(rows))
	for i, r := range rows {
		out[i] = subjectOf(r)
		out[i].Words = wordsOf(r, words)
	}
	return shape.NewTree(planOf(tax), out, common, store.Float(at, "floor")), nil
}

// byAge orders rows by when they were made.
var byAge = []expr.Order{expr.Asc("created_at"), expr.Asc("id")}

// planOf is what people want of a taxonomy.
func planOf(tax store.Row) shape.Plan {
	return shape.Plan{Name: store.Str(tax, "name"), Purpose: store.Str(tax, "purpose"),
		Depth: int(store.Int(tax, "depth"))}
}

// subjectOf reads a subject from its row.
func subjectOf(r store.Row) shape.Subject {
	return shape.Subject{ID: store.Str(r, "id"), Parent: store.Str(r, "parent_id"), Label: store.Str(r, "label"),
		Definition: store.Str(r, "definition"), Others: store.Strings(r, "other_names"),
		Without:  store.Strings(r, "without"),
		ByPerson: store.Bool(r, "by_person"), WordsID: wordsID(r)}
}

// wordsID is the id that the words of a subject are kept under: another one after it absorbed others, so that it has
// its old words again when that is taken back.
func wordsID(r store.Row) string {
	return strings.Join(append([]string{store.Str(r, "id")}, store.Strings(r, "absorbed")...), "+")
}

// wordsOf are the words of a subject with those of the ones it absorbed, so that what fitted one of them still fits.
// They are nil when nothing was learned.
func wordsOf(r store.Row, learned map[string]shape.Profile) shape.Profile {
	if own := learned[wordsID(r)]; len(own) > 0 {
		return own
	}
	out := shape.Profile{}
	for _, id := range append(store.Strings(r, "absorbed"), store.Str(r, "id")) {
		for w, v := range learned[id] {
			out[w] = max(out[w], v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// texts reads documents as the algorithms take them.
func (s *Service) texts(ctx context.Context, ids []string) ([]shape.Text, error) {
	ds, err := s.current(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]shape.Text, len(ds))
	for i, d := range ds {
		out[i] = textOf(d)
	}
	return out, nil
}

// person is the kind of an author who is no agent.
const person = "human"

// kindOf is the kind of an author as rows hold it.
func kindOf(by *commonv1.Author) string {
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		return "agent"
	}
	return person
}

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// authorOf reads an author from a row.
func authorOf(r store.Row) *commonv1.Author {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if store.Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: store.Str(r, "author")}
}

// stamp is an instant of a row for a message.
func stamp(s string) *timestamppb.Timestamp {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return timestamppb.New(t)
}

// upkeeps are the ways of upkeep as rows hold them.
var upkeeps = map[pb.Upkeep]string{pb.Upkeep_UPKEEP_AUTO: "auto", pb.Upkeep_UPKEEP_ASK: "ask",
	pb.Upkeep_UPKEEP_OFF: "off"}

// states are the states as rows hold them.
var states = map[string]pb.State{drafting: pb.State_STATE_DRAFTING, filing: pb.State_STATE_FILING,
	ready: pb.State_STATE_READY, failed: pb.State_STATE_FAILED}
