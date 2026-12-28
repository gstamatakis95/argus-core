// Package review is the review domain: review items, review tags and the rules people teach, the work of the team
// (discussion, assignment, ownership and schema proposals), the work queue ordered by what a person's minute is worth,
// and the learner that re-scores unchecked facts from every verdict.
//
// Nothing here is a gate. Agent output is live the moment it lands. A tag or a verdict corrects it afterwards and
// locks what a person decided against later agent runs. The optional gated mode (settings review.mode = gated,
// review.commit_threshold) is read by the producers through Mode. The domain reaches the facts and entities
// through the Graph port (the knowledge domain) and the ontology through the Schema port (the registry domain).
package review

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// TagNames are the review tags, in order.
var TagNames = []string{"UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"}

// ErrNotFound is returned for an item, target or member that does not exist.
var ErrNotFound = errors.New("not found")

// ErrInvalid is returned for a request that cannot be carried out as asked.
var ErrInvalid = errors.New("invalid")

// ErrNoText is returned for a source document whose text cannot be read.
var ErrNoText = errors.New("the text of this document cannot be read")

// ErrForbidden is returned when the caller may not take the action.
var ErrForbidden = errors.New("forbidden")

// notFound wraps ErrNotFound with the id that was looked for.
func notFound(id string) error {
	return fmt.Errorf("%w: %s", ErrNotFound, id)
}

// invalid wraps ErrInvalid with a message.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Graph is what review needs of the knowledge domain. Every call works in the scope the context carries.
type Graph interface {
	AcceptFact(ctx context.Context, id, reviewer, reason string) error
	RejectFact(ctx context.Context, id, reviewer, why, reason string) error
	EditFact(ctx context.Context, id string, e knowledge.FactEdit, reviewer, reason string) (string, error)
	Retype(ctx context.Context, id, classID, reviewer string) error
	ReviewEntity(ctx context.Context, id, tag, reviewer, reason string) error
	DecideDuplicate(ctx context.Context, it knowledge.Item, accept bool, reviewer string) (map[string]any, error)
	DecideContradiction(ctx context.Context, it knowledge.Item, accept bool, reviewer, validTo string) (
		map[string]any, error)
	Revalidate(ctx context.Context, p knowledge.Part) (map[string]int, error)
	Misfits(ctx context.Context, p knowledge.Part) (int, error)
	PartOf(ctx context.Context, p knowledge.Part) ([]store.Row, error)
	Fact(ctx context.Context, id string) (store.Row, error)
	Entity(ctx context.Context, id string) (store.Row, error)
	Facts(ctx context.Context) ([]store.Row, error)
	Entities(ctx context.Context) ([]store.Row, error)
	EvidenceCounts(ctx context.Context) (map[string]int, error)
	Evidence(ctx context.Context, ids []string) (map[string][]factview.Evidence, error)
	Corrected(ctx context.Context) (map[string]bool, error)
	Stamp(ctx context.Context) (string, error)
	Rescore(ctx context.Context, conf map[string]float64, ids []string, author, reason string) error
	SetCalibrator(ctx context.Context, weights []any) error
	AddSuggested(ctx context.Context, s knowledge.Suggested, in knowledge.SuggestedFact, reviewer string) (
		string, error)
	AddFound(ctx context.Context, in knowledge.SuggestedFact, author string) (knowledge.Found, error)
	CorrectSuggested(ctx context.Context, s knowledge.Suggested, id string, e knowledge.FactEdit,
		evidence []knowledge.Span, reviewer string) (string, error)
	EndSuggested(ctx context.Context, s knowledge.Suggested, id, endedOn, reviewer string) error
	MigrateSchema(ctx context.Context, ops []registry.Op, o *registry.Ontology) (Migration, error)
	UndoMigration(ctx context.Context, ops map[string]registry.Op, was *registry.Ontology, at string) (Migration, error)
}

// Source is the text of a source document.
type Source struct {
	Title    string
	Body     string
	Revision int
	About    string // its title, its speakers and what else is known about it
}

// Sources reads source documents, to check the quote an agent gives. An unknown id gives ErrNotFound, and
// ErrNoText says that the document is known but its text cannot be read now.
type Sources interface {
	Source(ctx context.Context, id string) (Source, error)
}

// Schema is what review needs of the registry domain. Every call works in the scope the context carries.
type Schema interface {
	Ontology(ctx context.Context) (*registry.Ontology, error)
	Change(ctx context.Context, ops []registry.Op, authorKind, author, rationale string) (*registry.Result, error)
	Lock(ctx context.Context, target, reviewer string) error
	DryRun(ctx context.Context, ops []registry.Op) ([]registry.Op, []registry.Failed, error)
	OpConfidence(ctx context.Context) (map[string]float64, error)
	Retirements(ctx context.Context, changeset string) (string, map[string]registry.Op, error)
}

// Options are the seams of a Review. A nil port leaves out what needs it.
type Options struct {
	Graph  Graph
	Schema Schema
}

// Review is the review domain bound to one scope.
type Review struct {
	st       *store.Store
	graph    Graph
	schema   Schema
	sources  Sources
	team     Team
	learn    *learners
	together func(ctx context.Context, fn func(context.Context) error) error
}

// learners keeps one learner per scope, shared by every binding of the domain.
type learners struct {
	mu sync.Mutex
	by map[string]*Active
}

// Open makes the review domain over its database for one scope.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Review, error) {
	st, err := store.Open(ctx, d, s, tables...)
	if err != nil {
		return nil, err
	}
	r := &Review{st: st, graph: o.Graph, schema: o.Schema, learn: &learners{by: map[string]*Active{}}}
	return r, nil
}

// SetPorts sets the knowledge and registry ports, which are often made after the review domain (knowledge takes
// the review domain as its own review port).
func (r *Review) SetPorts(g Graph, s Schema) {
	r.graph, r.schema = g, s
}

// SetSources sets where the text of source documents is read. Without it a quote is kept but not checked.
func (r *Review) SetSources(s Sources) {
	r.sources = s
}

// SetTogether sets what runs a change to several domains so that all of it is kept or nothing. Without it each domain
// keeps what it wrote.
func (r *Review) SetTogether(fn func(ctx context.Context, fn func(context.Context) error) error) {
	r.together = fn
}

// whole runs a change to several domains in the scope of this one.
func (r *Review) whole(ctx context.Context, fn func(context.Context) error) error {
	ctx = r.bound(ctx)
	if r.together == nil {
		return fn(ctx)
	}
	return r.together(ctx, fn)
}

// For returns the same domain bound to another scope.
func (r *Review) For(ctx context.Context, s scope.Scope) (*Review, error) {
	if s == r.st.Scope() {
		return r, nil
	}
	st, err := r.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	out := *r
	out.st = st
	return &out, nil
}

// Store is the underlying bitemporal store.
func (r *Review) Store() *store.Store {
	return r.st
}

// bound puts the domain's scope on the context, so the ports work in it too.
func (r *Review) bound(ctx context.Context) context.Context {
	return scope.With(ctx, r.st.Scope())
}

// needGraph fails when the knowledge port is missing.
func (r *Review) needGraph() error {
	if r.graph == nil {
		return errors.New("review needs the knowledge domain for this")
	}
	return nil
}

// needSchema fails when the registry port is missing.
func (r *Review) needSchema() error {
	if r.schema == nil {
		return errors.New("review needs the registry domain for this")
	}
	return nil
}

// rows reads rows matching a filter in the order they were made.
func (r *Review) rows(ctx context.Context, t *store.Table, where expr.Expr) ([]store.Row, error) {
	q := store.Query{Where: where}
	if t.Has("created_at") {
		q.Order = []expr.Order{expr.Asc("created_at"), expr.Asc(t.KeyCol())}
	}
	return r.st.Rows(ctx, t, q)
}

// update changes the rows matching a filter.
func (r *Review) update(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row) (int, error) {
	return r.st.Update(ctx, t, where, "", vals)
}

// onlyPerson refuses a decision by an agent.
func onlyPerson(ctx context.Context) error {
	if access.ByAgent(ctx) {
		return invalid("%s", access.OnlyPerson)
	}
	return nil
}

// acting stamps the writes of a person's action: an mcp: caller is an agent, anyone else a person.
func (r *Review) acting(ctx context.Context, who, reason string) context.Context {
	kind := access.Hand(ctx)
	if len(who) >= 4 && who[:4] == "mcp:" {
		kind = "agent"
	}
	return r.st.Acting(r.bound(ctx), kind, who, reason, false)
}

// Mode is the review mode of the call's namespace: gated holds agents' output for a person (incremental, the
// default, applies it at once), and threshold is the confidence under which a gated fact waits.
func Mode(ctx context.Context) (gated bool, threshold float64) {
	rv := kset.Effective(ctx).GetReview()
	return rv.GetMode() == "gated", rv.GetCommitThreshold()
}
