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
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reviewv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1/reviewv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TagNames are the review tags, in order.
var TagNames = []string{"UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"}

// ErrNoText is returned for a source document whose text cannot be read.
var ErrNoText = errors.New("the text of this document cannot be read")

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
	Evidence(ctx context.Context, ids []string) (map[string][]knowledge.EvidenceView, error)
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

// Sources reads source documents, to check the quote an agent gives. An unknown id gives fault.ErrNotFound, and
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

// The access actions of ReviewService: reads, comments and proposals are ontology.read (whoever reads may do them),
// decisions and tags are review.decide, applying a proposal is ontology.edit.

// init registers the actions of the service's procedures.
func init() {
	r, d := access.OntologyRead, access.ReviewDecide
	access.Register(map[string]string{
		reviewv1connect.ReviewServiceQueueProcedure:            r,
		reviewv1connect.ReviewServiceLearningProcedure:         r,
		reviewv1connect.ReviewServiceListCommentsProcedure:     r,
		reviewv1connect.ReviewServiceListProposalsProcedure:    r,
		reviewv1connect.ReviewServiceQualityProcedure:          r,
		reviewv1connect.ReviewServiceAddCommentProcedure:       r,
		reviewv1connect.ReviewServiceResolveThreadProcedure:    r,
		reviewv1connect.ReviewServiceProposeProcedure:          r,
		reviewv1connect.ReviewServiceVoteProcedure:             r,
		reviewv1connect.ReviewServiceListSuggestionsProcedure:  r,
		reviewv1connect.ReviewServiceDecideSuggestionProcedure: d,
		reviewv1connect.ReviewServiceDecideProcedure:           d,
		reviewv1connect.ReviewServiceTagProcedure:              d,
		reviewv1connect.ReviewServiceCalibrateProcedure:        d,
		reviewv1connect.ReviewServiceAssignProcedure:           d,
		reviewv1connect.ReviewServiceDecideProposalProcedure:   access.OntologyEdit,
	})
}

// The in-process adapters of the ports: the knowledge domain as the Graph, the registry store as the Schema, and
// the review tags as the registry's export extras. Each binds to the scope the context carries.

// KnowledgeGraph is the knowledge domain behind the Graph port.
type KnowledgeGraph struct {
	K *knowledge.Knowledge
}

var _ Graph = KnowledgeGraph{}

// k binds the knowledge domain to the context's scope.
func (g KnowledgeGraph) k(ctx context.Context) (*knowledge.Knowledge, error) {
	if s, ok := scope.From(ctx); ok {
		return g.K.For(ctx, s)
	}
	return g.K, nil
}

// AcceptFact commits a fact on a person's word.
func (g KnowledgeGraph) AcceptFact(ctx context.Context, id, reviewer, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.AcceptFact(ctx, id, reviewer, reason)
}

// RejectFact rejects a fact on a person's word.
func (g KnowledgeGraph) RejectFact(ctx context.Context, id, reviewer, why, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.RejectFact(ctx, id, reviewer, why, reason)
}

// EditFact corrects a fact.
func (g KnowledgeGraph) EditFact(ctx context.Context, id string, e knowledge.FactEdit, reviewer, reason string) (
	string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.EditFact(ctx, id, e, reviewer, reason)
}

// Retype moves an entity to another class.
func (g KnowledgeGraph) Retype(ctx context.Context, id, classID, reviewer string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	if _, err := k.Retype(ctx, id, classID, reviewer); err != nil {
		return err
	}
	_, err = k.Revalidate(ctx)
	return err
}

// ReviewEntity tags an entity.
func (g KnowledgeGraph) ReviewEntity(ctx context.Context, id, tag, reviewer, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.ReviewEntity(ctx, id, tag, reviewer, reason)
}

// DecideDuplicate answers a duplicate item.
func (g KnowledgeGraph) DecideDuplicate(ctx context.Context, it knowledge.Item, accept bool, reviewer string) (
	map[string]any, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.DecideDuplicate(ctx, it, accept, reviewer)
}

// DecideContradiction answers a contradiction item.
func (g KnowledgeGraph) DecideContradiction(ctx context.Context, it knowledge.Item, accept bool, reviewer,
	validTo string) (map[string]any, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	action := "accept"
	if !accept {
		action = "reject"
	}
	retired, when, err := k.DecideContradiction(ctx, it, action, reviewer, validTo)
	if err != nil {
		return nil, err
	}
	pair := store.Strings(it.Payload, "pair")
	switch {
	case !accept && len(pair) == 2:
		return map[string]any{"kept": []any{pair[0], pair[1]}}, nil
	case retired == "":
		return map[string]any{"note": "already retired"}, nil
	}
	return map[string]any{"retired": retired, "valid_to": when}, nil
}

// Revalidate brings the agent facts of a part in line with the schema.
func (g KnowledgeGraph) Revalidate(ctx context.Context, p knowledge.Part) (map[string]int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.RevalidatePart(ctx, p)
}

// Misfits counts the facts of a part that a person stands behind and that do not fit the schema.
func (g KnowledgeGraph) Misfits(ctx context.Context, p knowledge.Part) (int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return 0, err
	}
	return k.Misfits(ctx, p)
}

// PartOf reads the facts of a part that count or wait.
func (g KnowledgeGraph) PartOf(ctx context.Context, p knowledge.Part) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.PartOf(ctx, p)
}

// Fact reads one fact, nil when there is none.
func (g KnowledgeGraph) Fact(ctx context.Context, id string) (store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Store().Get(ctx, knowledge.Assertions, id)
}

// Entity reads one entity, following merges, nil when there is none.
func (g KnowledgeGraph) Entity(ctx context.Context, id string) (store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Entity(ctx, id)
}

// Facts reads every fact.
func (g KnowledgeGraph) Facts(ctx context.Context) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.AllFacts(ctx)
}

// Entities reads every entity.
func (g KnowledgeGraph) Entities(ctx context.Context) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.AllEntities(ctx)
}

// EvidenceCounts counts the evidence of every target.
func (g KnowledgeGraph) EvidenceCounts(ctx context.Context) (map[string]int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.EvidenceCounts(ctx)
}

// Evidence reads the evidence of some targets, in the order of their start.
func (g KnowledgeGraph) Evidence(ctx context.Context, ids []string) (map[string][]knowledge.EvidenceView, error) {
	out := map[string][]knowledge.EvidenceView{}
	if len(ids) == 0 {
		return out, nil
	}
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...),
		Order: []expr.Order{expr.Asc("start")}})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		e := knowledge.EvidenceViewOf(row)
		out[e.TargetID] = append(out[e.TargetID], e)
	}
	return out, nil
}

// Corrected returns the ids of the facts a person corrected with an edit.
func (g KnowledgeGraph) Corrected(ctx context.Context) (map[string]bool, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Corrected(ctx)
}

// Stamp changes whenever the graph does.
func (g KnowledgeGraph) Stamp(ctx context.Context) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.Stamp(ctx)
}

// Rescore writes new confidences as the learner.
func (g KnowledgeGraph) Rescore(ctx context.Context, conf map[string]float64, ids []string, author,
	reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	_, err = k.Rescore(ctx, conf, ids, author, reason)
	return err
}

// SetCalibrator keeps the fitted calibrator where extraction reads it.
func (g KnowledgeGraph) SetCalibrator(ctx context.Context, weights []any) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.Store().KVSet(ctx, "calibrator", weights)
}

// AddSuggested adds a suggested fact.
func (g KnowledgeGraph) AddSuggested(ctx context.Context, s knowledge.Suggested, in knowledge.SuggestedFact,
	reviewer string) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.AddSuggested(ctx, s, in, reviewer)
}

// AddFound adds a fact an agent read in a document.
func (g KnowledgeGraph) AddFound(ctx context.Context, in knowledge.SuggestedFact, author string) (knowledge.Found,
	error) {
	k, err := g.k(ctx)
	if err != nil {
		return knowledge.Found{}, err
	}
	return k.AddFound(ctx, in, author)
}

// CorrectSuggested replaces a fact by a suggested correction.
func (g KnowledgeGraph) CorrectSuggested(ctx context.Context, s knowledge.Suggested, id string, e knowledge.FactEdit,
	evidence []knowledge.Span, reviewer string) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.CorrectSuggested(ctx, s, id, e, evidence, reviewer)
}

// EndSuggested ends a fact on a suggested day.
func (g KnowledgeGraph) EndSuggested(ctx context.Context, s knowledge.Suggested, id, endedOn, reviewer string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.EndSuggested(ctx, s, id, endedOn, reviewer)
}

// RegistrySchema is the registry's store behind the Schema port.
type RegistrySchema struct {
	St *store.Store
}

var _ Schema = RegistrySchema{}

// reg binds the registry store to the context's scope.
func (s RegistrySchema) reg(ctx context.Context) (*registry.Store, error) {
	st := s.St
	if sc, ok := scope.From(ctx); ok {
		var err error
		if st, err = s.St.For(ctx, sc); err != nil {
			return nil, err
		}
	}
	return registry.NewStore(st), nil
}

// Ontology reads the latest ontology as of the context's view.
func (s RegistrySchema) Ontology(ctx context.Context) (*registry.Ontology, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	return r.Ontology(ctx, "")
}

// Change applies ops at once as one change set.
func (s RegistrySchema) Change(ctx context.Context, ops []registry.Op, authorKind, author, rationale string) (
	*registry.Result, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	return r.Change(ctx, ops, authorKind, author, rationale)
}

// Lock locks an element on a person's word, outside any change set.
func (s RegistrySchema) Lock(ctx context.Context, target, reviewer string) error {
	r, err := s.reg(ctx)
	if err != nil {
		return err
	}
	_, _, _, err = r.ApplyOps(ctx, []registry.Op{{"op": "lock", "target": target}}, "human", reviewer, "")
	return err
}

// DryRun tells which ops would apply to the latest ontology as a person's edit.
func (s RegistrySchema) DryRun(ctx context.Context, ops []registry.Op) ([]registry.Op, []registry.Failed, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, nil, err
	}
	res, _, err := r.DryRun(ctx, ops, "human")
	if err != nil {
		return nil, nil, err
	}
	return res.Applied, res.Failed, nil
}

// OpConfidence is the confidence an agent proposed each class or property with, by element id.
func (s RegistrySchema) OpConfidence(ctx context.Context) (map[string]float64, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.St.Rows(ctx, registry.ChangeOps, store.Query{Order: []expr.Order{expr.Asc("changeset_id"),
		expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, row := range rows {
		op := store.Map(row, "op")
		if k := registry.Kind(op); k == "add_class" || k == "add_property" {
			if id := store.Str(op, "id"); id != "" && row["confidence"] != nil {
				out[id] = store.Float(row, "confidence")
			}
		}
	}
	return out, nil
}

// Retirements returns when a change set was made, and the newest op that retired each class or property by now.
func (s RegistrySchema) Retirements(ctx context.Context, changeset string) (string, map[string]registry.Op, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return "", nil, err
	}
	rows, err := r.St.Rows(ctx, registry.OpLog, store.Query{Order: []expr.Order{expr.Asc("seq")}})
	if err != nil {
		return "", nil, err
	}
	at, out := "", map[string]registry.Op{}
	for _, row := range rows {
		op := store.Map(row, "op")
		if at == "" && store.Str(row, "changeset_id") == changeset {
			at = store.Str(row, "created_at")
		}
		if movesData(op) && store.Str(op, "effective") <= bitemporal.Today() {
			out[retiree(op)] = op
		}
	}
	return at, out, nil
}

// RegistryExtras adds the review tags to another set of registry extras (which may be nil).
type RegistryExtras struct {
	registry.Extras
	Review *Review
}

var _ registry.Extras = RegistryExtras{}

// ReviewTags returns the review rows of classes and properties by id.
func (x RegistryExtras) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	r := x.Review
	if s, ok := scope.From(ctx); ok {
		var err error
		if r, err = r.For(ctx, s); err != nil {
			return nil, err
		}
	}
	return r.SchemaTags(ctx)
}

// AddMappings defers to the other extras.
func (x RegistryExtras) AddMappings(ctx context.Context, g *rdf.Graph, o *registry.Ontology, mappings string) error {
	if x.Extras == nil {
		return nil
	}
	return x.Extras.AddMappings(ctx, g, o, mappings)
}

// ExportData defers to the other extras.
func (x RegistryExtras) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	review bool) (string, error) {
	if x.Extras == nil {
		return "", registry.ErrFormat{Format: format, Needs: "the knowledge or alignment domain"}
	}
	return x.Extras.ExportData(ctx, o, format, mappings, review)
}

// How a decision takes a row before it changes anything else, so that of two decisions at once only one has an effect.
// The row says "deciding" from then on, with who and since when, and gets its final status once the effect is there. A
// process that dies in between leaves the row in that status, and the next read of a queue opens it again. People and
// callers see such a row as open.

const (
	// deciding is the status of a row whose decision is being carried out.
	deciding = "deciding"
	// staleClaim is how long a decision may take before its row is taken for left behind.
	staleClaim = 10 * time.Minute
)

// claimFields are what a decision sets on its row, whichever of them the table has.
var claimFields = []string{"decided_by", "decided_at", "reason", "note", "decision_note"}

// claim moves a row from the status it was read in to its new one, unless someone else moved it first, and tells
// whether it did.
func (r *Review) claim(ctx context.Context, t *store.Table, row, vals store.Row) (bool, error) {
	n, err := r.update(ctx, t, expr.And(expr.Eq("id", store.Str(row, "id")),
		expr.Eq("status", store.Str(row, "status"))), vals)
	return n > 0, err
}

// held selects the row of a claim as long as nobody else has claimed it since.
func held(row, claimed store.Row) expr.Expr {
	return expr.And(expr.Eq("id", store.Str(row, "id")), expr.Eq("status", store.Str(claimed, "status")),
		expr.Eq("decided_at", store.Str(claimed, "decided_at")))
}

// release puts a claimed row back as it was read, for a decision that could not be carried out, and returns why it
// could not. It also runs when the request was cancelled meanwhile.
func (r *Review) release(ctx context.Context, t *store.Table, row, claimed store.Row, why error) error {
	was := store.Row{}
	for k := range claimed {
		was[k] = row[k]
	}
	_, err := r.update(context.WithoutCancel(ctx), t, held(row, claimed), was)
	return errors.Join(why, err)
}

// finish gives a claimed row its final status and whatever else the decision left, once its effect is there. A row that
// was opened again because the effect took so long gets it as well. A row that someone else closed meanwhile, as an
// edit of its fact does, keeps what they wrote, and that is no error.
func (r *Review) finish(ctx context.Context, t *store.Table, row, claimed, left store.Row) error {
	vals := store.Copy(claimed)
	maps.Copy(vals, left)
	_, err := r.update(context.WithoutCancel(ctx), t, expr.Or(held(row, claimed),
		expr.And(expr.Eq("id", store.Str(row, "id")), expr.Eq("status", "open"))), vals)
	return err
}

// Reopen opens the items, suggestions and proposals again whose decision was never finished. It is called when a queue
// is read, and writes nothing when there are none.
func (r *Review) Reopen(ctx context.Context) error {
	for _, t := range []*store.Table{Items, Suggestions, Proposals} {
		if err := r.reopen(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// reopen opens the rows of one table again that were left behind. A look at the past changes nothing.
func (r *Review) reopen(ctx context.Context, t *store.Table) error {
	if store.ViewOf(ctx) != nil {
		return nil
	}
	left := expr.And(expr.Eq("status", deciding),
		expr.Lt("decided_at", bitemporal.Micros(time.Now().Add(-staleClaim))))
	n, err := r.st.Count(ctx, t, left)
	if err != nil || n == 0 {
		return err
	}
	vals := store.Row{"status": "open"}
	for _, c := range claimFields {
		if t.Has(c) {
			vals[c] = nil
		}
	}
	ctx = r.st.Acting(r.bound(ctx), "system", "argus", "open an unfinished decision again", false)
	_, err = r.update(ctx, t, left, vals)
	return err
}

// StateOpen is the state of an item, a suggestion or a proposal that waits for a person.
const StateOpen = "open"

// InState selects the rows in a state. What is being decided counts as open.
func InState(state string) expr.Expr {
	if state == StateOpen {
		return expr.In("status", StateOpen, deciding)
	}
	return expr.Eq("status", state)
}

// Shown is a row as people and callers see it: one that is being decided is still open.
func Shown(row store.Row) store.Row {
	if store.Str(row, "status") != deciding {
		return row
	}
	out := store.Copy(row)
	out["status"] = "open"
	for _, c := range claimFields {
		if _, ok := out[c]; ok {
			out[c] = nil
		}
	}
	return out
}

// shownAll is Shown for every row.
func shownAll(rows []store.Row) []store.Row {
	out := make([]store.Row, len(rows))
	for i, row := range rows {
		out[i] = Shown(row)
	}
	return out
}

// takenError is the error for a decision about something that is decided already, or is being decided.
func takenError(what, status string) error {
	if status == deciding {
		return fault.Invalid("someone else is deciding %s right now", what)
	}
	return fault.Invalid("%s is already %s", what, status)
}

// Trouble in the data (team.conflicts, team._dup_pairs, team._value_conflicts and active.clashing): several current
// values where a property takes one, a statement both asserted and denied, entities that look like one and
// what the agents ask.

// valueKey is what a fact says: its object, else its normalised value, else its raw value as JSON.
func valueKey(a store.Row) string {
	if s := store.Str(a, "object_id"); s != "" {
		return s
	}
	if s := store.Str(a, "value_norm"); s != "" {
		return s
	}
	b, _ := json.Marshal(a["value"])
	return string(b)
}

// groups are rows grouped by a key, in the order the keys first came.
type groups struct {
	by    map[string][]store.Row
	order []string
}

// add puts a row in the group of a key.
func (g *groups) add(k string, a store.Row) {
	if g.by == nil {
		g.by = map[string][]store.Row{}
	}
	if _, ok := g.by[k]; !ok {
		g.order = append(g.order, k)
	}
	g.by[k] = append(g.by[k], a)
}

// differing are the groups in which two rows differ in what key says of them and hold at the same time.
func (g *groups) differing(key func(store.Row) string) [][]store.Row {
	var out [][]store.Row
	for _, k := range g.order {
		if rows := g.by[k]; slices.ContainsFunc(rows, func(a store.Row) bool {
			return slices.ContainsFunc(rows, func(b store.Row) bool { return key(a) != key(b) && together(a, b) })
		}) {
			out = append(out, rows)
		}
	}
	return out
}

// together tells whether two rows hold at the same time for a while.
func together(a, b store.Row) bool {
	return bitemporal.Overlaps(store.Str(a, "valid_from"), store.Str(a, "valid_to"), store.Str(b, "valid_from"),
		store.Str(b, "valid_to"))
}

// valueConflicts groups the live facts that cannot all be true: several current values of a property that takes
// one, and the same statement both asserted and denied.
func valueConflicts(ctx context.Context, rows []store.Row, o *registry.Ontology) ([][]store.Row, [][]store.Row) {
	var one, same groups
	for _, a := range rows {
		if !live(a) || !store.Holds(ctx, a, "") {
			continue
		}
		pid := store.Str(a, "property_id")
		st := store.Str(a, "assertion_status")
		if st == "asserted" || st == "negated" {
			same.add(store.Str(a, "subject_id")+"\x00"+pid+"\x00"+valueKey(a), a)
		}
		if p, ok := o.Properties[pid]; ok && p.Cardinality == "one" && st == "asserted" {
			one.add(store.Str(a, "subject_id")+"\x00"+pid, a)
		}
	}
	return one.differing(valueKey), same.differing(func(a store.Row) string {
		return store.Str(a, "assertion_status")
	})
}

// clashing are the ids of the facts in a conflict.
func clashing(ctx context.Context, rows []store.Row, o *registry.Ontology) map[string]bool {
	many, both := valueConflicts(ctx, rows, o)
	out := map[string]bool{}
	for _, g := range append(many, both...) {
		for _, a := range g {
			out[store.Str(a, "id")] = true
		}
	}
	return out
}

// DupPair is two entities that may be one.
type DupPair struct {
	Score float64               `json:"score"`
	A     *knowledge.EntityView `json:"a"`
	B     *knowledge.EntityView `json:"b"`
}

// dupPairs lists likely duplicate entities, most alike first.
func (r *Review) dupPairs(ctx context.Context, v *view, limit int) ([]DupPair, error) {
	rules, err := r.ActiveRules(ctx, "cannot_link")
	if err != nil {
		return nil, err
	}
	noDup := knowledge.ApartIn(rules, func(id string) string { return store.Str(v.Entities[id], "name") })
	names := map[string][]string{}
	block := map[string][]string{}
	var tokens []string
	for _, id := range v.order {
		e := v.Entities[id]
		if store.Str(e, "status") != "active" {
			continue
		}
		for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
			names[id] = append(names[id], textutil.Fold(n))
		}
		seen := map[string]bool{}
		for _, n := range names[id] {
			for _, t := range textutil.Words(n) {
				if !seen[t] && utf8.RuneCountInString(t) >= 3 {
					seen[t] = true
					if _, ok := block[t]; !ok {
						tokens = append(tokens, t)
					}
					block[t] = append(block[t], id)
				}
			}
		}
	}
	asked, err := r.askedPairs(ctx)
	if err != nil {
		return nil, err
	}
	p := pairer{v: v, names: names, noDup: noDup, seen: asked}
	for _, t := range tokens {
		p.block(block[t])
	}
	sort.SliceStable(p.out, func(i, j int) bool { return p.out[i].Score > p.out[j].Score })
	return p.out[:min(limit, len(p.out))], nil
}

// askedPairs are the pairs of entities that the agents ask about already, with what they found out about them.
func (r *Review) askedPairs(ctx context.Context) (map[[2]string]bool, error) {
	rows, err := r.st.Rows(ctx, Items, store.Query{Where: expr.And(InState(StateOpen), expr.Eq("kind", "duplicate"))})
	if err != nil {
		return nil, err
	}
	out := map[[2]string]bool{}
	for _, row := range rows {
		if p := store.Strings(store.Map(row, "payload"), "pair"); len(p) == 2 {
			out[[2]string{min(p[0], p[1]), max(p[0], p[1])}] = true
		}
	}
	return out, nil
}

// Asks finds the open items that need more than a yes or no about one fact. The other items are about a fact that waits
// in the work queue anyway.
func Asks() expr.Expr {
	return expr.And(InState(StateOpen), expr.In("kind", "duplicate", "contradiction", "retype", "violation",
		"lock_conflict", "planned_conflict"))
}

// pairer scores the pairs of one name block at a time.
type pairer struct {
	v     *view
	names map[string][]string
	noDup map[[2]string]bool
	seen  map[[2]string]bool
	out   []DupPair
}

// block scores every new pair in a block of entities sharing a token.
func (p *pairer) block(ids []string) {
	if len(ids) > 40 {
		return
	}
	for i, a := range ids {
		for _, b := range ids[i+1:] {
			k := [2]string{min(a, b), max(a, b)}
			if p.seen[k] {
				continue
			}
			p.seen[k] = true
			if d, ok := p.pair(a, b); ok {
				p.out = append(p.out, d)
			}
		}
	}
}

// pair scores two entities, ok false when they are not alike enough or kept apart.
func (p *pairer) pair(a, b string) (DupPair, bool) {
	ea, eb := p.v.Entities[a], p.v.Entities[b]
	ka, kb := textutil.EntityKey(store.Str(ea, "name")), textutil.EntityKey(store.Str(eb, "name"))
	if p.noDup[[2]string{ka, b}] || p.noDup[[2]string{kb, a}] {
		return DupPair{}, false
	}
	if !knowledge.SameNumbers(store.Str(ea, "name"), store.Str(eb, "name")) {
		return DupPair{}, false
	}
	ca, cb := store.Str(ea, "class_id"), store.Str(eb, "class_id")
	related := p.v.o.IsA(ca, cb) || p.v.o.IsA(cb, ca)
	score := 0.0
	for _, x := range p.names[a] {
		for _, y := range p.names[b] {
			score = max(score, textutil.Similarity(x, y))
		}
	}
	limit := 0.93
	if related {
		limit = 0.8
	}
	if score < limit {
		return DupPair{}, false
	}
	return DupPair{Score: basic.Round(score, 2), A: p.v.Entity(ea), B: p.v.Entity(eb)}, true
}

// liveFacts reads the facts in a live state.
func (r *Review) liveFacts(ctx context.Context) ([]store.Row, []store.Row, error) {
	if r.graph == nil {
		return nil, nil, nil
	}
	all, err := r.graph.Facts(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []store.Row
	for _, a := range all {
		if live(a) {
			out = append(out, a)
		}
	}
	return all, out, nil
}

// Conflicts counts what the conflicts screen lists: values, contradictions, duplicates, the classes and properties
// that may be one, and what the agents ask.
func (r *Review) Conflicts(ctx context.Context) (map[string]int, error) {
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	many, both := valueConflicts(ctx, liveRows, v.o)
	dups, err := r.dupPairs(ctx, v, 40)
	if err != nil {
		return nil, err
	}
	near, err := r.schemaPairs(ctx, v, liveRows)
	if err != nil {
		return nil, err
	}
	asks, err := r.st.Count(ctx, Items, Asks())
	if err != nil {
		return nil, err
	}
	out := map[string]int{"values": len(many), "contradictions": len(both), "duplicates": len(dups),
		"schema": len(near), "asks": asks}
	out["total"] = out["values"] + out["contradictions"] + out["duplicates"] + out["schema"] + out["asks"]
	return out, nil
}

// Clashing are the ids of the live facts that cannot all be true: two values for a property that takes one, or
// the same statement both asserted and denied (active.clashing, for the active-review evaluation).
func Clashing(ctx context.Context, rows []store.Row, o *registry.Ontology) map[string]bool {
	return clashing(ctx, rows, o)
}

// Conversions between the domain's rows and the review protobuf messages.

// kindNames maps target kinds to the names the domain uses. TERM is a class and STATEMENT a property.
var kindNames = map[reviewv1.TargetKind]string{reviewv1.TargetKind_TARGET_KIND_TERM: "class",
	reviewv1.TargetKind_TARGET_KIND_STATEMENT: "property", reviewv1.TargetKind_TARGET_KIND_ENTITY: "entity",
	reviewv1.TargetKind_TARGET_KIND_FACT: "fact", reviewv1.TargetKind_TARGET_KIND_MAPPING: "mapping",
	reviewv1.TargetKind_TARGET_KIND_CLASS: "class", reviewv1.TargetKind_TARGET_KIND_PROPERTY: "property",
	reviewv1.TargetKind_TARGET_KIND_PROPOSAL: "proposal", reviewv1.TargetKind_TARGET_KIND_DOCUMENT: "document"}

// kindEnums maps the domain's names back to target kinds.
var kindEnums = map[string]reviewv1.TargetKind{"class": reviewv1.TargetKind_TARGET_KIND_CLASS,
	"property": reviewv1.TargetKind_TARGET_KIND_PROPERTY, "entity": reviewv1.TargetKind_TARGET_KIND_ENTITY,
	"fact": reviewv1.TargetKind_TARGET_KIND_FACT, "mapping": reviewv1.TargetKind_TARGET_KIND_MAPPING,
	"proposal": reviewv1.TargetKind_TARGET_KIND_PROPOSAL, "document": reviewv1.TargetKind_TARGET_KIND_DOCUMENT}

// tagNames maps review statuses to tags.
var tagNames = map[commonv1.ReviewStatus]string{commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED: "UNREVIEWED",
	commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED: "REVIEWED", commonv1.ReviewStatus_REVIEW_STATUS_ACCEPTED: "ACCEPTED",
	commonv1.ReviewStatus_REVIEW_STATUS_REJECTED: "REJECTED"}

// actions maps verdicts to decisions.
var actions = map[reviewv1.Verdict]string{reviewv1.Verdict_VERDICT_ACCEPT: "accept",
	reviewv1.Verdict_VERDICT_REJECT: "reject", reviewv1.Verdict_VERDICT_EDIT: "edit",
	reviewv1.Verdict_VERDICT_SKIP: "defer"}

// targetMsg is a target as a message.
func targetMsg(kind, id string) *reviewv1.Target {
	return &reviewv1.Target{Kind: kindEnums[kind], Id: id}
}

// toStruct turns a JSON-shaped value into a protobuf Struct, nil when it is not an object.
func toStruct(v any) *structpb.Struct {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	s, err := structpb.NewStruct(m)
	if err != nil {
		return nil
	}
	return s
}

// reviewItemMsg is a stored review item as a message.
func reviewItemMsg(row store.Row) *reviewv1.Item {
	if row == nil {
		return nil
	}
	kind := store.Str(row, "kind")
	tk := "fact"
	switch kind {
	case "retype", "duplicate":
		tk = "entity"
	case "lock_conflict":
		tk = "class"
	}
	conf := store.Float(row, "confidence")
	return &reviewv1.Item{Id: store.Str(row, "id"), Target: targetMsg(tk, store.Str(row, "target_id")),
		Reason: kind, Priority: store.Float(row, "priority"), PWrong: 1 - conf, State: store.Str(row, "status"),
		CreatedAt: bitemporal.Stamp(store.Str(row, "created_at")), Detail: toStruct(store.Map(row, "payload"))}
}

// queueItemMsg is an item of the work queue as a message.
func queueItemMsg(it *QueueItem) *reviewv1.Item {
	reason := ""
	if len(it.Reasons) > 0 {
		reason = it.Reasons[0]
	}
	return &reviewv1.Item{Id: it.ID, Target: targetMsg(it.Kind, it.ID), Reason: reason,
		Priority: float64(it.Score) / 100, PWrong: it.Parts["uncertainty"], State: "open", Assignee: it.Assignee,
		Score: int32(it.Score), Reasons: it.Reasons, Parts: it.Parts, Owner: it.Owner, Spot: it.Spot,
		Learn: it.Learn, Detail: toStruct(it.Detail)}
}

// commentMsg is a comment as a message.
func commentMsg(c store.Row) *reviewv1.Comment {
	return &reviewv1.Comment{Id: store.Str(c, "id"), ThreadId: store.Str(c, "thread_id"),
		Target: targetMsg(store.Str(c, "target_kind"), store.Str(c, "target_id")), AuthorId: store.Str(c, "author"),
		Body: store.Str(c, "body"), At: bitemporal.Stamp(store.Str(c, "created_at")),
		Resolved: store.Bool(c, "resolved"),
		Mentions: store.Strings(c, "mentions"), ResolvedBy: store.Str(c, "resolved_by")}
}

// proposalMsg is a proposal as a message.
func proposalMsg(p store.Row, problems []string) *reviewv1.Proposal {
	votes := map[string]string{}
	for k, v := range store.Map(p, "votes") {
		if s, ok := v.(string); ok {
			votes[k] = s
		}
	}
	ops, _ := json.Marshal(store.List(p, "ops"))
	var ids []string
	seen := map[string]bool{}
	for _, op := range store.List(p, "ops") {
		m, _ := op.(map[string]any)
		for _, k := range []string{"id", "target", "source"} {
			if s, ok := m[k].(string); ok && !seen[s] {
				seen[s] = true
				ids = append(ids, s)
			}
		}
	}
	return &reviewv1.Proposal{Id: store.Str(p, "id"), Title: store.Str(p, "title"), Body: store.Str(p, "rationale"),
		State: store.Str(p, "status"), RegistryStatementIds: ids, Votes: votes, AuthorId: store.Str(p, "author"),
		Ops: ops, BaseVersion: store.Str(p, "base_version"), VersionAfter: store.Str(p, "version_after"),
		ChangesetId: store.Str(p, "changeset_id"), DecidedBy: store.Str(p, "decided_by"), Problems: problems,
		CreatedAt: bitemporal.Stamp(store.Str(p, "created_at"))}
}

// The ReviewService handler: every call is bound to the request's scope (else the caller's) and answered by the
// review domain.

// Handler serves ReviewService over a Review.
type Handler struct {
	R *Review
}

var _ reviewv1connect.ReviewServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return reviewv1connect.NewReviewServiceHandler(h, opts...)
	}
}

// bind returns the domain for the scope of a request, with the scope on the context.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Review, context.Context, error) {
	s, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, ctx, err
	}
	r, err := h.R.For(ctx, s)
	if err != nil {
		return nil, ctx, err
	}
	return r, r.bound(ctx), nil
}

// who is the person acting: the author's id, else "reviewer".
func who(a *commonv1.Author) string {
	if a.GetId() != "" {
		return a.GetId()
	}
	return "reviewer"
}

// Queue reads a page of the work queue.
func (h *Handler) Queue(ctx context.Context, req *connect.Request[reviewv1.QueueRequest]) (
	*connect.Response[reviewv1.QueueResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	q := QueueQuery{Actor: m.GetMemberId(), Scope: m.GetScopeFilter(), Kind: m.GetKind(), Offset: int(m.GetOffset()),
		Limit: int(m.GetLimit()), Order: m.GetOrder()}
	res, err := r.WorkQueue(ctx, q)
	if err != nil {
		return nil, err
	}
	out := &reviewv1.QueueResponse{ExpectedErrorsLeft: res.WrongLeft, Total: int32(res.Total), Order: res.Order,
		Facets: map[string]int32{}, Learned: toStruct(res.Learned)}
	for k, n := range res.Facets {
		out.Facets[k] = int32(n)
	}
	for _, it := range res.Items {
		out.Items = append(out.Items, queueItemMsg(it))
	}
	return connect.NewResponse(out), nil
}

// editOf reads a reviewer's edit.
func editOf(e *reviewv1.Edit) EditIn {
	out := EditIn{SubjectClass: e.GetSubjectClass(), ClassID: e.GetClassId(), ValidTo: e.GetValidTo(),
		Fact: knowledge.FactEdit{PropertyID: e.GetPropertyId(), ObjectID: e.GetObjectId(),
			AssertionStatus: e.GetAssertionStatus()}}
	if e.GetValue() != nil {
		out.Fact.Value, out.Fact.HasValue = e.GetValue().AsInterface(), true
	}
	return out
}

// Decide decides a review item.
func (h *Handler) Decide(ctx context.Context, req *connect.Request[reviewv1.DecideRequest]) (
	*connect.Response[reviewv1.DecideResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	action, ok := actions[m.GetVerdict()]
	if !ok {
		return nil, fault.Invalid("a verdict is required")
	}
	status, result, err := r.DecideItem(ctx, m.GetItemId(), action, who(m.GetAuthor()), m.GetReason(),
		editOf(m.GetEdit()))
	if err != nil {
		return nil, err
	}
	out := &reviewv1.DecideResponse{Status: status, Result: toStruct(result)}
	if r.graph != nil {
		delta, err := r.active().Sync(ctx, r, false)
		if err != nil {
			return nil, err
		}
		if n, ok := delta["moved"].(int); ok {
			out.Rescored = int32(n)
		}
	}
	it, err := r.Item(ctx, m.GetItemId())
	out.Item = reviewItemMsg(it)
	return rpc.Reply(out, err)
}

// Tag tags targets. Each succeeds or fails on its own.
func (h *Handler) Tag(ctx context.Context, req *connect.Request[reviewv1.TagRequest]) (
	*connect.Response[reviewv1.TagResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	tag, ok := tagNames[m.GetStatus()]
	if !ok {
		return nil, fault.Invalid("a review status is required")
	}
	ts := make([]TagTarget, 0, len(m.GetTargets()))
	for _, t := range m.GetTargets() {
		ts = append(ts, TagTarget{Kind: kindNames[t.GetKind()], ID: t.GetId()})
	}
	n, failed, err := r.TagMany(ctx, ts, tag, who(m.GetAuthor()))
	out := &reviewv1.TagResponse{Tagged: int32(n)}
	for _, f := range failed {
		out.Failed = append(out.Failed, &reviewv1.TagFailure{Target: targetMsg(f.Kind, f.ID), Error: f.Error})
	}
	return rpc.Reply(out, err)
}

// Calibrate refits the calibrator on the decided review items.
func (h *Handler) Calibrate(ctx context.Context, req *connect.Request[reviewv1.CalibrateRequest]) (
	*connect.Response[reviewv1.CalibrateResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	res, err := r.Calibrate(ctx)
	if err != nil {
		return nil, err
	}
	out := &reviewv1.CalibrateResponse{Verdicts: int32(res["verdicts"].(int)), Fitted: res["fitted"].(bool)}
	if p, ok := res["ece_before"].(*float64); ok && p != nil {
		out.EceBefore = *p
	}
	if p, ok := res["ece_after"].(*float64); ok && p != nil {
		out.EceAfter = *p
	}
	if w, ok := res["weights"].([]float64); ok {
		out.Weights = w
	}
	return connect.NewResponse(out), nil
}

// Learning returns what the learner learned, with the whole Learning screen.
func (h *Handler) Learning(ctx context.Context, req *connect.Request[reviewv1.LearningRequest]) (
	*connect.Response[reviewv1.LearningResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	ov, err := r.Overview(ctx)
	if err != nil {
		return nil, err
	}
	lessons, rates := Lessons(ov)
	n, _ := ov["labels"].(int)
	return connect.NewResponse(&reviewv1.LearningResponse{Lessons: lessons, ErrorRateByReason: rates,
		Verdicts: int32(n), Overview: toStruct(ov)}), nil
}

// AddComment adds a comment.
func (h *Handler) AddComment(ctx context.Context, req *connect.Request[reviewv1.CommentRequest]) (
	*connect.Response[reviewv1.Comment], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	c, err := r.Comment(ctx, kindNames[m.GetTarget().GetKind()], m.GetTarget().GetId(), m.GetBody(),
		m.GetThreadId(), who(m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(commentMsg(c)), nil
}

// ListComments lists the comments about a target, thread by thread.
func (h *Handler) ListComments(ctx context.Context, req *connect.Request[reviewv1.ListCommentsRequest]) (
	*connect.Response[reviewv1.ListCommentsResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	ts, err := r.Threads(ctx, m.GetTarget().GetId())
	out := &reviewv1.ListCommentsResponse{}
	for _, t := range ts {
		if m.GetOpenOnly() && t.Resolved {
			continue
		}
		for _, c := range t.Comments {
			out.Comments = append(out.Comments, commentMsg(c))
		}
	}
	return rpc.Reply(out, err)
}

// Propose opens a schema change proposal, registry_statements are the ops as JSON.
func (h *Handler) Propose(ctx context.Context, req *connect.Request[reviewv1.ProposeRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	var ops []registry.Op
	if b := m.GetRegistryStatements(); len(b) > 0 {
		if err := json.Unmarshal(b, &ops); err != nil {
			return nil, fault.Invalid("%s", "registry_statements: "+err.Error())
		}
	}
	p, problems, err := r.Propose(ctx, m.GetTitle(), m.GetBody(), ops, who(m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(proposalMsg(p, problems)), nil
}

// Vote records a vote on a proposal.
func (h *Handler) Vote(ctx context.Context, req *connect.Request[reviewv1.VoteRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, err := r.Vote(ctx, m.GetProposalId(), m.GetVote(), who(m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(proposalMsg(p, nil)), nil
}

// ListProposals lists proposals, newest first.
func (h *Handler) ListProposals(ctx context.Context, req *connect.Request[reviewv1.ListProposalsRequest]) (
	*connect.Response[reviewv1.ListProposalsResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := r.ProposalsList(ctx, m.GetState())
	out := &reviewv1.ListProposalsResponse{}
	for _, p := range rows {
		out.Proposals = append(out.Proposals, proposalMsg(p, nil))
	}
	return rpc.Reply(out, err)
}

// Assign hands targets to a member.
func (h *Handler) Assign(ctx context.Context, req *connect.Request[reviewv1.AssignRequest]) (
	*connect.Response[reviewv1.AssignResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	ts := make([]TagTarget, 0, len(m.GetTargets()))
	for _, t := range m.GetTargets() {
		ts = append(ts, TagTarget{Kind: kindNames[t.GetKind()], ID: t.GetId()})
	}
	n, err := r.Assign(ctx, ts, m.GetMemberId(), m.GetNote(), who(m.GetAuthor()))
	return rpc.Reply(&reviewv1.AssignResponse{Assigned: int32(n)}, err)
}

// Quality returns the quality report.
func (h *Handler) Quality(ctx context.Context, req *connect.Request[reviewv1.QualityRequest]) (
	*connect.Response[reviewv1.QualityResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	q, err := r.Quality(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&reviewv1.QualityResponse{Metrics: qualityMetrics(q), Report: toStruct(q)}), nil
}

// ResolveThread resolves or reopens a discussion.
func (h *Handler) ResolveThread(ctx context.Context, req *connect.Request[reviewv1.ResolveThreadRequest]) (
	*connect.Response[reviewv1.Comment], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	c, err := r.Resolve(ctx, m.GetThreadId(), m.GetResolved(), who(m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(commentMsg(c)), nil
}

// DecideProposal applies, declines or withdraws a proposal.
func (h *Handler) DecideProposal(ctx context.Context, req *connect.Request[reviewv1.DecideProposalRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, res, err := r.DecideProposal(ctx, m.GetProposalId(), m.GetAction(), m.GetNote(), who(m.GetAuthor()))
	if err != nil {
		return nil, err
	}
	var refused []string
	if res != nil {
		for _, f := range res.Failed {
			refused = append(refused, f.Error)
		}
	}
	return connect.NewResponse(proposalMsg(p, refused)), nil
}

// Review items, review tags and rules: the port the knowledge domain writes through (knowledge.Review), and what the
// registry reads for its exports. A tag is set under the person who set it.

var _ knowledge.Review = (*Review)(nil)

// bind returns the domain for the scope the context carries (the knowledge domain calls in under its own scope).
func (r *Review) bind(ctx context.Context) (*Review, error) {
	if s, ok := scope.From(ctx); ok {
		return r.For(ctx, s)
	}
	return r, nil
}

// itemOf reads a review item row into the knowledge port's shape.
func itemOf(row store.Row) knowledge.Item {
	return knowledge.Item{ID: store.Str(row, "id"), Kind: store.Str(row, "kind"),
		TargetID: store.Str(row, "target_id"), Payload: store.Map(row, "payload"), Status: store.Str(row, "status"),
		Priority: store.Float(row, "priority"), Confidence: store.Float(row, "confidence")}
}

// AddItem stores a review item, open unless it says otherwise.
func (r *Review) AddItem(ctx context.Context, it knowledge.Item) (string, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return "", err
	}
	if it.Status == "" {
		it.Status = "open"
	}
	row := store.Row{"kind": it.Kind, "target_id": it.TargetID, "payload": it.Payload, "status": it.Status,
		"priority": it.Priority, "confidence": it.Confidence}
	if it.ID != "" {
		row["id"] = it.ID
	}
	return r.st.Insert(ctx, Items, row)
}

// Items lists the review items of a kind (every kind when empty), oldest first.
func (r *Review) Items(ctx context.Context, kind string) ([]knowledge.Item, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("kind", kind)
	}
	rows, err := r.rows(ctx, Items, where)
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, itemOf(row))
	}
	return out, nil
}

// SupersedeOpen marks the open items about a target as superseded.
func (r *Review) SupersedeOpen(ctx context.Context, targetID string) error {
	return r.SupersedeOpenKind(ctx, targetID, "")
}

// SupersedeOpenKind marks the open items of one kind (every kind when empty) about a target as superseded.
func (r *Review) SupersedeOpenKind(ctx context.Context, targetID, kind string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	where := expr.And(expr.Eq("target_id", targetID), expr.Eq("status", "open"))
	if kind != "" {
		where = expr.And(where, expr.Eq("kind", kind))
	}
	_, err = r.update(ctx, Items, where, store.Row{"status": "superseded"})
	return err
}

// Tags returns the review tag of every tagged target.
func (r *Review) Tags(ctx context.Context) (map[string]string, error) {
	rows, err := r.tagRows(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for id, t := range rows {
		out[id] = store.Str(t, "tag")
	}
	return out, nil
}

// tagRows reads the tag rows of a kind of target (every kind when empty) by target id.
func (r *Review) tagRows(ctx context.Context, kind string) (map[string]store.Row, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("target_kind", kind)
	}
	rows, err := r.st.Rows(ctx, ReviewTags, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.Row, len(rows))
	for _, t := range rows {
		out[store.Str(t, "target_id")] = t
	}
	return out, nil
}

// SetTag tags a target. UNREVIEWED: nobody looked. ACCEPTED: a person confirmed it unchanged. REVIEWED: a person
// changed or made it. REJECTED: a person rejected it (kept for audit, out of the live view). Work by an agent gets no
// tag, so that it stays unreviewed.
func (r *Review) SetTag(ctx context.Context, kind, targetID, tag, by string) error {
	if !slices.Contains(TagNames, tag) {
		return fault.Invalid("unknown review tag '%s'", tag)
	}
	if tag != "UNREVIEWED" && access.ByAgent(ctx) {
		return nil
	}
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	ctx = r.st.Acting(ctx, "human", by, "review: "+tag, false)
	return r.upsert(ctx, ReviewTags, targetID, store.Row{"tag": tag, "by": by, "at": store.NowOf(ctx),
		"target_kind": kind})
}

// upsert sets values on the row with a key, making the row when there is none. The first writers of a key take
// turns, so that the later one finds the row of the earlier.
func (r *Review) upsert(ctx context.Context, t *store.Table, key string, vals store.Row) error {
	where := expr.Eq(t.KeyCol(), key)
	n, err := r.update(ctx, t, where, vals)
	if err != nil || n > 0 {
		return err
	}
	return r.st.Exclusive(ctx, "first:"+t.Name+":"+key, func(ctx context.Context) error {
		n, err := r.update(ctx, t, where, vals)
		if err != nil || n > 0 {
			return err
		}
		row := store.Copy(vals)
		row[t.KeyCol()] = key
		_, err = r.st.Insert(ctx, t, row)
		return err
	})
}

// teaching are the rules that a correction leaves behind for extraction. Only a person's correction does.
var teaching = []string{"block_fact", "fact_example", "type_example", "predicate_status", "force_parent",
	"forbid_type", "forbid_property", "forbid_entity", "rejected_op", "cannot_merge"}

// AddRule adds an active rule unless the same one is active already, and returns its id. What an agent corrects teaches
// nothing: the id is empty then, unless the agent asked for the rule itself (source api).
func (r *Review) AddRule(ctx context.Context, kind string, payload map[string]any, by, source string) (string,
	error) {
	if source != "api" && slices.Contains(teaching, kind) && access.ByAgent(ctx) {
		return "", nil
	}
	r, err := r.bind(ctx)
	if err != nil {
		return "", err
	}
	norm := store.Normalize(payload)
	rows, err := r.st.Rows(ctx, Rules, store.Query{Where: expr.And(expr.Eq("kind", kind), expr.Eq("active", true))})
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if reflect.DeepEqual(store.Normalize(row["payload"]), norm) {
			return store.Str(row, "id"), nil
		}
	}
	if by == "" {
		by = "human"
	}
	return r.st.Insert(ctx, Rules, store.Row{"kind": kind, "payload": payload, "active": true, "created_by": by,
		"source": source})
}

// ActiveRules lists the active rules of a kind (every kind when empty), oldest first.
func (r *Review) ActiveRules(ctx context.Context, kind string) ([]knowledge.Rule, error) {
	rows, err := r.activeRuleRows(ctx, kind)
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.Rule, 0, len(rows))
	for _, row := range rows {
		out = append(out, knowledge.Rule{ID: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			Payload: store.Map(row, "payload")})
	}
	return out, nil
}

// activeRuleRows reads the active rule rows of a kind, oldest first.
func (r *Review) activeRuleRows(ctx context.Context, kind string) ([]store.Row, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.Eq("active", true)
	if kind != "" {
		where = expr.And(where, expr.Eq("kind", kind))
	}
	return r.rows(ctx, Rules, where)
}

// DeactivateRule turns a rule off.
func (r *Review) DeactivateRule(ctx context.Context, id string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	_, err = r.update(ctx, Rules, expr.Eq("id", id), store.Row{"active": false})
	return err
}

// PurgeQuotes erases what items, suggestions and examples quote from documents that were purged, and the wording in
// questions that a fact read from them raised. An example without its quote teaches nothing, so it is turned off.
func (r *Review) PurgeQuotes(ctx context.Context, docIDs, facts, quotes []string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	asked, err := r.rows(ctx, Items, expr.Eq("kind", "contradiction"))
	if err != nil {
		return err
	}
	var raised []string
	for _, row := range asked {
		if knowledge.RaisedBy(store.Map(row, "payload"), facts) {
			raised = append(raised, store.Str(row, "id"))
		}
	}
	of := expr.InField("payload", "doc_id", docIDs...)
	if err := errors.Join(r.purgeQuotes(ctx, Items, expr.Or(of, expr.In("id", raised...)), nil),
		r.purgeQuotes(ctx, Suggestions, of, nil)); err != nil {
		return err
	}
	return r.purgeQuotes(ctx, Rules, expr.And(expr.Eq("kind", "fact_example"),
		expr.InField("payload", "quote", quotes...)), store.Row{"active": false})
}

// purgeQuotes takes the words of a source out of the payload of some rows and of every version of them, and sets vals.
func (r *Review) purgeQuotes(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row) error {
	rows, err := r.rows(ctx, t, where)
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = store.Str(row, "id")
		set := store.Row{"payload": knowledge.Unquoted(store.Map(row, "payload"))}
		maps.Copy(set, vals)
		if _, err := r.update(ctx, t, expr.Eq("id", ids[i]), set); err != nil {
			return err
		}
	}
	_, err = r.st.Redact(ctx, expr.And(expr.Eq("kind", t.Name), expr.In("id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			data["payload"] = knowledge.Unquoted(store.Map(data, "payload"))
			return data, nil
		})
	return err
}

// SchemaTags returns the review rows of classes and properties by id, for the registry's exports.
func (r *Review) SchemaTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	rows, err := r.tagRows(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]registry.ReviewTag{}
	for id, t := range rows {
		if k := store.Str(t, "target_kind"); k == "class" || k == "property" {
			out[id] = registry.ReviewTag{Tag: store.Str(t, "tag"), By: store.Str(t, "by"), At: store.Str(t, "at")}
		}
	}
	return out, nil
}

// Quality (team.quality): how much of the graph people looked at, what they decided about the agents' facts by
// how sure the agents were, precision per property, the review work per day, the gaps (no definition, no owner,
// unused) and the conflicts.

// qualityBuild is the state of one quality read.
type qualityBuild struct {
	v        *view
	own      map[string]string
	all      []store.Row
	live     []store.Row
	active   []store.Row
	withFact map[string]bool
}

// Quality is the quality report.
func (r *Review) Quality(ctx context.Context) (map[string]any, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	b := &qualityBuild{v: v, withFact: map[string]bool{}}
	if b.own, err = r.OwnerMap(ctx, v.o); err != nil {
		return nil, err
	}
	if b.all, b.live, err = r.liveFacts(ctx); err != nil {
		return nil, err
	}
	for _, id := range v.order {
		if e := v.Entities[id]; store.Str(e, "status") == "active" {
			b.active = append(b.active, e)
		}
	}
	bands, props, kept, wrong := b.verdicts()
	through, err := r.throughput(ctx)
	if err != nil {
		return nil, err
	}
	con, err := r.Conflicts(ctx)
	if err != nil {
		return nil, err
	}
	head, err := r.headline(ctx, b, kept, wrong, con["total"])
	if err != nil {
		return nil, err
	}
	conflicts := map[string]any{}
	for k, n := range con {
		if k != "total" {
			conflicts[k] = n
		}
	}
	return map[string]any{"headline": head, "classes": b.classes(), "bands": bands, "properties": props,
		"throughput": through, "gaps": b.gaps(), "conflicts": conflicts}, nil
}

// classes counts the entities and facts of every active class by review tag, busiest first.
func (b *qualityBuild) classes() []any {
	per := map[string][2]map[string]int{}
	cnt := func(c string) [2]map[string]int {
		if _, ok := per[c]; !ok {
			per[c] = [2]map[string]int{{}, {}}
		}
		return per[c]
	}
	for _, e := range b.active {
		cnt(store.Str(e, "class_id"))[0][b.v.ReviewTag(e)]++
	}
	for _, a := range b.live {
		for _, x := range []string{store.Str(a, "subject_id"), store.Str(a, "object_id")} {
			if x != "" {
				b.withFact[x] = true
			}
		}
		if s := b.v.Resolve(store.Str(a, "subject_id")); s != nil {
			cnt(store.Str(s, "class_id"))[1][b.v.ReviewTag(a)]++
		}
	}
	sum := func(m map[string]int) int {
		n := 0
		for _, x := range m {
			n += x
		}
		return n
	}
	cs := b.v.o.ActiveClasses()
	sort.SliceStable(cs, func(i, j int) bool {
		pi, pj := cnt(cs[i].ID), cnt(cs[j].ID)
		return sum(pi[0])+sum(pi[1]) > sum(pj[0])+sum(pj[1])
	})
	out := []any{}
	for _, c := range cs {
		p := cnt(c.ID)
		var owner any
		if w := b.own[c.ID]; w != "" {
			owner = w
		}
		out = append(out, map[string]any{"id": c.ID, "label": c.Label, "owner": owner, "entities": p[0],
			"facts": p[1], "review": elementTag(b.v.Tags, c.ID, c.Origin)})
	}
	return out
}

// elementTag is the review tag of a class or property: its tag, else REVIEWED for what a person or the seed made.
func elementTag(tags map[string]string, id, origin string) string {
	if t := tags[id]; t != "" {
		return t
	}
	if origin == "human" || origin == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// band counts the facts of a confidence band or a property by what people decided.
type band struct{ total, kept, wrong, unreviewed int }

// count adds one fact with its tag.
func (x *band) count(tag string) {
	x.total++
	switch tag {
	case "ACCEPTED":
		x.kept++
	case "REJECTED":
		x.wrong++
	default:
		x.unreviewed++
	}
}

// verdicts bins the agents' facts by confidence with what people decided, and sums it per property.
func (b *qualityBuild) verdicts() ([]any, []any, int, int) {
	bands := make([]band, 7)
	byProp := map[string]*band{}
	var order []string
	for _, a := range b.all {
		s := store.Str(a, "status")
		if store.Str(a, "origin") != "agent" || s == "superseded" || s == "retracted" {
			continue
		}
		tag := b.v.ReviewTag(a)
		k := max(0, min(6, int(confOf(a)*10)-3))
		pid := store.Str(a, "property_id")
		if byProp[pid] == nil {
			byProp[pid] = &band{}
			order = append(order, pid)
		}
		bands[k].count(tag)
		byProp[pid].count(tag)
	}
	outB := []any{}
	kept, wrong := 0, 0
	for i, x := range bands {
		kept, wrong = kept+x.kept, wrong+x.wrong
		outB = append(outB, map[string]any{"lo": float64(i+3) / 10, "hi": float64(i+4) / 10, "total": x.total,
			"kept": x.kept, "wrong": x.wrong, "unreviewed": x.unreviewed})
	}
	props := make([]map[string]any, 0, len(order))
	for _, pid := range order {
		c := byProp[pid]
		label := pid
		if p, ok := b.v.o.Properties[pid]; ok {
			label = p.Label
		}
		var prec any
		if c.kept+c.wrong > 0 {
			prec = basic.Round(float64(c.kept)/float64(c.kept+c.wrong), 2)
		}
		props = append(props, map[string]any{"id": pid, "label": label, "kept": c.kept, "wrong": c.wrong,
			"unreviewed": c.unreviewed, "precision": prec})
	}
	sort.SliceStable(props, func(i, j int) bool {
		pi, iok := props[i]["precision"].(float64)
		pj, jok := props[j]["precision"].(float64)
		if iok != jok {
			return iok
		}
		if iok && pi != pj {
			return pi < pj
		}
		return props[i]["wrong"].(int) > props[j]["wrong"].(int)
	})
	outP := []any{}
	for _, p := range props[:min(12, len(props))] {
		outP = append(outP, p)
	}
	return outB, outP, kept, wrong
}

// throughput counts the review work per person and day over the last fortnight (from the review tags).
func (r *Review) throughput(ctx context.Context) (map[string]any, error) {
	now := time.Now().UTC()
	days := make([]string, 14)
	for i := range 14 {
		days[13-i] = now.AddDate(0, 0, -i).Format("2006-01-02")
	}
	tags, err := r.st.Rows(ctx, ReviewTags, store.Query{Where: expr.Ge("at", days[0])})
	if err != nil {
		return nil, err
	}
	work := map[string]map[string]int{}
	total := map[string]int{}
	for _, d := range days {
		work[d] = map[string]int{}
	}
	for _, t := range tags {
		if store.Str(t, "target_kind") == "fact" && store.Str(t, "tag") != "REVIEWED" &&
			store.Str(t, "tag") != "UNREVIEWED" {
			continue
		}
		who, at := store.Str(t, "by"), store.Str(t, "at")
		if who == "" || len(at) < 10 || work[at[:10]] == nil {
			continue
		}
		work[at[:10]][who]++
		total[who]++
	}
	people := make([]string, 0, len(total))
	for p := range total {
		people = append(people, p)
	}
	sort.Slice(people, func(i, j int) bool {
		if total[people[i]] != total[people[j]] {
			return total[people[i]] > total[people[j]]
		}
		return people[i] < people[j]
	})
	counts := map[string]any{}
	for _, d := range days {
		counts[d] = work[d]
	}
	return map[string]any{"days": days, "people": people[:min(6, len(people))], "counts": counts}, nil
}

// els lists elements as id and label, by label, at most 40.
func els[T interface {
	*registry.ClassDef | *registry.PropertyDef
}](xs []T, id, label func(T) string) []any {
	sort.SliceStable(xs, func(i, j int) bool { return label(xs[i]) < label(xs[j]) })
	out := []any{}
	for _, x := range xs[:min(40, len(xs))] {
		out = append(out, map[string]any{"id": id(x), "label": label(x)})
	}
	return out
}

// gaps lists what is missing: definitions, owners, uses, facts and sources.
func (b *qualityBuild) gaps() []any {
	o := b.v.o
	cid := func(c *registry.ClassDef) string { return c.ID }
	clab := func(c *registry.ClassDef) string { return c.Label }
	pid := func(p *registry.PropertyDef) string { return p.ID }
	plab := func(p *registry.PropertyDef) string { return p.Label }
	inst := map[string]int{}
	for _, e := range b.active {
		inst[store.Str(e, "class_id")]++
	}
	used := map[string]bool{}
	for _, a := range b.live {
		used[store.Str(a, "property_id")] = true
	}
	var noDef, noOwner, empty []*registry.ClassDef
	for _, c := range o.ActiveClasses() {
		if c.Definition == "" {
			noDef = append(noDef, c)
		}
		if b.own[c.ID] == "" {
			noOwner = append(noOwner, c)
		}
		n := inst[c.ID]
		for _, d := range o.Descendants(c.ID) {
			n += inst[d]
		}
		if n == 0 {
			empty = append(empty, c)
		}
	}
	var pNoDef, unused []*registry.PropertyDef
	for _, p := range o.ActiveProperties("") {
		if p.Definition == "" {
			pNoDef = append(pNoDef, p)
		}
		if !used[p.ID] {
			unused = append(unused, p)
		}
	}
	return b.gapRows(els(noDef, cid, clab), els(pNoDef, pid, plab), els(noOwner, cid, clab), els(empty, cid, clab),
		els(unused, pid, plab))
}

// gapRows assembles the gap list.
func (b *qualityBuild) gapRows(noDef, pNoDef, noOwner, empty, unused []any) []any {
	var noFacts []any
	n := 0
	for _, e := range b.active {
		if !b.withFact[store.Str(e, "id")] {
			n++
			if len(noFacts) < 40 {
				noFacts = append(noFacts, map[string]any{"id": e["id"], "label": e["name"]})
			}
		}
	}
	if noFacts == nil {
		noFacts = []any{}
	}
	g := func(key, label string, items []any, to string) map[string]any {
		return map[string]any{"key": key, "label": label, "n": len(items), "items": items, "to": to}
	}
	ents := g("entity_no_facts", "Entities with no facts", noFacts, "#/entities?sort=facts")
	ents["n"] = n
	return []any{
		g("class_no_definition", "Classes without a definition", noDef, "#/glossary?missing=1"),
		g("property_no_definition", "Properties without a definition", pNoDef, "#/glossary?missing=1&kind=property"),
		g("class_no_owner", "Classes nobody owns", noOwner, "#/people"),
		g("class_empty", "Classes with no entities", empty, "#/ontology"),
		g("property_unused", "Properties with no facts", unused, "#/ontology"),
		ents,
	}
}

// defined counts the active elements with a definition, and the classes someone owns.
func (b *qualityBuild) defined(cs []*registry.ClassDef, ps []*registry.PropertyDef) (defs, owned int) {
	for _, c := range cs {
		if c.Definition != "" {
			defs++
		}
		if b.own[c.ID] != "" {
			owned++
		}
	}
	for _, p := range ps {
		if p.Definition != "" {
			defs++
		}
	}
	return defs, owned
}

// headline is the report's first line of numbers.
func (r *Review) headline(ctx context.Context, b *qualityBuild, kept, wrong, conflicts int) (map[string]any, error) {
	o := b.v.o
	looked, entLooked := 0, 0
	var confs []float64
	for _, a := range b.live {
		if b.v.ReviewTag(a) != "UNREVIEWED" {
			looked++
		}
		if store.Str(a, "origin") == "agent" && a["confidence"] != nil {
			confs = append(confs, store.Float(a, "confidence"))
		}
	}
	for _, e := range b.active {
		if b.v.ReviewTag(e) != "UNREVIEWED" {
			entLooked++
		}
	}
	sort.Float64s(confs)
	var prec, median any
	if kept+wrong > 0 {
		prec = basic.Round(float64(kept)/float64(kept+wrong), 3)
	}
	if len(confs) > 0 {
		median = confs[len(confs)/2]
	}
	cs, ps := o.ActiveClasses(), o.ActiveProperties("")
	defs, owned := b.defined(cs, ps)
	talks, err := r.openThreads(ctx)
	if err != nil {
		return nil, err
	}
	props, err := r.st.Count(ctx, Proposals, InState(StateOpen))
	if err != nil {
		return nil, err
	}
	return map[string]any{"facts": len(b.live), "facts_looked_at": looked, "entities": len(b.active),
		"entities_looked_at": entLooked, "checked": kept + wrong, "precision": prec, "median_confidence": median,
		"definitions": []any{defs, len(cs) + len(ps)}, "owned": []any{owned, len(cs)}, "conflicts": conflicts,
		"open_discussions": talks, "open_proposals": props}, nil
}

// openThreads counts the discussions not resolved.
func (r *Review) openThreads(ctx context.Context) (int, error) {
	rows, err := r.st.Rows(ctx, Comments, store.Query{Where: expr.Eq("resolved", false)})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range rows {
		if store.Str(c, "id") == store.Str(c, "thread_id") {
			n++
		}
	}
	return n, nil
}

// qualityMetrics flattens the headline of a quality report into numbers.
func qualityMetrics(q map[string]any) map[string]float64 {
	out := map[string]float64{}
	h, _ := q["headline"].(map[string]any)
	for k, v := range h {
		switch x := v.(type) {
		case int:
			out[k] = float64(x)
		case float64:
			out[k] = x
		case []any:
			if len(x) == 2 {
				out[k], out[k+"_total"] = float64(x[0].(int)), float64(x[1].(int))
			}
		}
	}
	return out
}

// The tables of the review schema, as the store reads and versions them.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DBSchema is the Postgres schema of the review domain.
const DBSchema = "review"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, tables...)
}

// Items are the review items: something an agent or a check wants a person to look at.
var Items = &store.Table{Name: "review_items", Index: []string{"target_id"}, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "target_id", store.Text, "payload", store.JSON, "status", store.Text,
	"priority", store.Real, "confidence", store.Real, "reason", store.Text, "decided_by", store.Text,
	"created_at", store.Stamp, "decided_at", store.Stamp)}

// Rules are what people taught the agents: blocked facts, forbidden names, examples and more.
var Rules = &store.Table{Name: "rules", Defaults: store.Row{"active": true}, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "payload", store.JSON, "active", store.Boolean, "created_by", store.Text,
	"source", store.Text, "created_at", store.Stamp)}

// ReviewTags hold the review state of every target a person tagged: one row per target.
var ReviewTags = &store.Table{Name: "review_tags", Key: "target_id", Columns: store.Cols(
	"target_id", store.Text, "target_kind", store.Text, "tag", store.Text, "by", store.Text, "at", store.Stamp)}

// presence is when and where each member was last seen. It is of now only, so a clone starts without it.
var presence = &store.Table{Name: "team_presence", Key: "name", Unversioned: true, Columns: store.Cols(
	"name", store.Text, "at", store.Stamp, "route", store.Text)}

// Comments are the discussion threads: a thread is its first comment, replies carry its id.
var Comments = &store.Table{Name: "team_comments", Defaults: store.Row{"resolved": false},
	Index: []string{"target_id"}, Columns: store.Cols(
		"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "thread_id", store.Text,
		"body", store.Text,
		"author", store.Text, "mentions", store.JSON, "resolved", store.Boolean, "resolved_by", store.Text,
		"created_at", store.Stamp)}

// Assignments are the work handed to a person.
var Assignments = &store.Table{Name: "team_assignments", Columns: store.Cols(
	"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "assignee", store.Text,
	"assigned_by", store.Text, "note", store.Text, "status", store.Text, "created_at", store.Stamp,
	"done_at", store.Stamp)}

// Owners say who looks after a class or property.
var Owners = &store.Table{Name: "team_owners", Key: "target_id", Columns: store.Cols(
	"target_id", store.Text, "owner", store.Text, "set_by", store.Text, "at", store.Stamp)}

// Notifications are what a member is told.
var Notifications = &store.Table{Name: "team_notifications", Defaults: store.Row{"read": false},
	Index: []string{"member"}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "kind", store.Text, "text", store.Text, "link", store.Text,
		"actor", store.Text, "read", store.Boolean, "created_at", store.Stamp)}

// Proposals are schema changes people propose to each other.
var Proposals = &store.Table{Name: "team_proposals", Columns: store.Cols(
	"id", store.Text, "title", store.Text, "rationale", store.Text, "ops", store.JSON, "status", store.Text,
	"author", store.Text, "base_version", store.Text, "changeset_id", store.Text, "version_after", store.Text,
	"decided_by", store.Text, "decision_note", store.Text, "votes", store.JSON, "created_at", store.Stamp,
	"decided_at", store.Stamp)}

// Events are the team's activity feed.
var Events = &store.Table{Name: "team_events", Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "actor", store.Text, "text", store.Text, "link", store.Text,
	"target_id", store.Text, "created_at", store.Stamp)}

// learnEvents record what the learner believed just before each verdict. A log of its own, not versioned.
var learnEvents = &store.Table{Name: "learn_events", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "fact_id", store.Text, "label", store.Boolean, "verdict", store.Text, "p0", store.Real,
	"p", store.Real, "n_before", store.Integer, "property_id", store.Text, "reviewer", store.Text,
	"audit", store.Boolean, "decided_at", store.Stamp, "created_at", store.Stamp)}

// learnState keeps the learner's snapshots and its last refit. Not versioned: a refit can be redone.
var learnState = &store.Table{Name: "learn_state", Key: "key", Unversioned: true, Columns: store.Cols(
	"key", store.Text, "value", store.JSON, "created_at", store.Stamp)}

// Suggestions are what agents suggest over the agent tools, waiting for a person's yes or no.
var Suggestions = &store.Table{Name: "fact_suggestions", IDPrefix: "sug", Index: []string{"status", "signature"},
	Defaults: store.Row{"times": 1}, Columns: store.Cols(
		"id", store.Text, "kind", store.Text, "status", store.Text, "agent", store.Text, "why", store.Text,
		"payload", store.JSON, "fact_id", store.Text, "result_id", store.Text, "signature", store.Text,
		"times", store.Integer, "decided_by", store.Text, "note", store.Text, "created_at", store.Stamp,
		"decided_at", store.Stamp)}

// AgentChanges are the changes agents made over MCP, each with what is needed to take it back.
var AgentChanges = &store.Table{Name: "agent_changes", IDPrefix: "chg", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "operation", store.Text, "actor", store.Text, "things", store.JSON, "summary", store.JSON,
	"undone_by", store.Text, "undone_at", store.Stamp, "created_at", store.Stamp)}

// tables lists every table of the schema.
var tables = []*store.Table{Items, Rules, ReviewTags, presence, Comments, Assignments, Owners, Notifications,
	Proposals, Events, learnEvents, learnState, savedViews, Suggestions, AgentChanges}

// CorrectionCost is what each kind of correction costs a reviewer, in the evaluation's weighted edit cost.
var CorrectionCost = map[string]int{"accept": 0, "rename": 1, "edit_definition": 1, "retype": 2, "redomain": 2,
	"merge": 2, "split": 3, "move": 2, "delete": 1, "add": 3}

// Review tags set by hand (review.tag), a person's direct schema edits (review.human_ops) and how a decision on
// a schema op carries over to the tag of the element it is about (review._tag_op). ACCEPTED locks a target
// against later agent runs. REJECTED takes it out of the live view.

// elementOf returns the kind (class or property) and label of an element, ok false when there is none.
func elementOf(o *registry.Ontology, id string) (string, string, bool) {
	if c, ok := o.Classes[id]; ok {
		return "class", c.Label, true
	}
	if p, ok := o.Properties[id]; ok {
		return "property", p.Label, true
	}
	return "", "", false
}

// Tag sets a review tag by hand. On a fact, ACCEPTED commits and REJECTED rejects it. On an entity ACCEPTED locks
// it and REJECTED sets it aside. On a class or property ACCEPTED locks it and REJECTED deprecates it. An agent can only
// reject what no person confirmed, and that leaves no tag.
func (r *Review) Tag(ctx context.Context, kind, id, tag, reviewer string) (map[string]any, error) {
	telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": kind,
		"action": "tag:" + strings.ToLower(tag)})
	if tag != "REJECTED" {
		if err := knowledge.OnlyPerson(ctx); err != nil {
			return nil, err
		}
	}
	ctx = r.acting(ctx, reviewer, "tag")
	var err error
	switch kind {
	case "fact":
		err = r.tagFact(ctx, id, tag, reviewer)
	case "entity":
		if err = r.needGraph(); err == nil {
			err = r.tagEntity(ctx, id, tag, reviewer)
		}
	case "class", "property":
		var res map[string]any
		res, err = r.tagElement(ctx, kind, id, tag, reviewer)
		if res != nil || err != nil {
			return res, err
		}
	default:
		return nil, fault.Invalid("unknown kind '%s' (fact, entity, class, property)", kind)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": kind, "id": id, "review": tag}, nil
}

// tagEntity tags an entity after checking the tag.
func (r *Review) tagEntity(ctx context.Context, id, tag, reviewer string) error {
	if !validTag(tag) {
		return fault.Invalid("unknown review tag '%s'", tag)
	}
	return r.graph.ReviewEntity(ctx, id, tag, reviewer, "tag")
}

// validTag tells whether a tag is one of the four.
func validTag(tag string) bool {
	return slices.Contains(TagNames, tag)
}

// tagFact tags a fact and settles its open review items.
func (r *Review) tagFact(ctx context.Context, id, tag, reviewer string) error {
	if err := r.needGraph(); err != nil {
		return err
	}
	a, err := r.graph.Fact(ctx, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	switch tag {
	case "ACCEPTED":
		err = r.graph.AcceptFact(ctx, id, reviewer, "tag")
	case "REJECTED":
		err = r.graph.RejectFact(ctx, id, reviewer, "other", "tag")
	default:
		err = r.SetTag(ctx, "fact", id, tag, reviewer)
	}
	if err != nil {
		return err
	}
	status := map[string]string{"ACCEPTED": "accepted", "REJECTED": "rejected"}[tag]
	if status == "" {
		status = "superseded"
	}
	_, err = r.update(ctx, Items, expr.And(expr.Eq("target_id", id), expr.Eq("status", "open")),
		store.Row{"status": status, "decided_by": reviewer, "decided_at": store.NowOf(ctx)})
	return err
}

// tagElement tags a class or property. A rejection deprecates it and returns what that change did.
func (r *Review) tagElement(ctx context.Context, kind, id, tag, reviewer string) (map[string]any, error) {
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	if o.Get(id) == nil {
		return nil, fault.Missing(id)
	}
	if !validTag(tag) {
		return nil, fault.Invalid("unknown review tag '%s'", tag)
	}
	switch tag {
	case "REJECTED":
		res, err := r.HumanOps(ctx, []registry.Op{{"op": "deprecate", "target": id}}, reviewer, "rejected in review")
		if err != nil {
			return nil, err
		}
		return res.object(), nil
	case "ACCEPTED":
		if err := r.schema.Lock(ctx, id, reviewer); err != nil {
			return nil, err
		}
	}
	return nil, r.SetTag(ctx, kind, id, tag, reviewer)
}

// TagTarget is one target of a bulk tag.
type TagTarget struct {
	Kind string
	ID   string
}

// TagFailed is a target a bulk tag could not tag, and why.
type TagFailed struct {
	TagTarget
	Error string
}

// TagMany tags many targets. Each succeeds or fails on its own.
func (r *Review) TagMany(ctx context.Context, targets []TagTarget, tag, reviewer string) (int, []TagFailed, error) {
	done := 0
	var failed []TagFailed
	for _, t := range targets {
		if _, err := r.Tag(ctx, t.Kind, t.ID, tag, reviewer); err != nil {
			if fault.KindOf(err) == nil {
				return done, failed, err
			}
			failed = append(failed, TagFailed{t, err.Error()})
			continue
		}
		done++
	}
	return done, failed, nil
}

// Refused is an op that the ontology refused, and why.
type Refused struct {
	Op    registry.Op `json:"op"`
	Error string      `json:"error"`
}

// Refusals lists the refused ops of a change, never nil.
func Refusals(failed []registry.Failed) []Refused {
	out := make([]Refused, len(failed))
	for i, f := range failed {
		out[i] = Refused{Op: f.Op, Error: f.Err}
	}
	return out
}

// Edited is what an edit of the ontology did, there and to the entities and facts that hang on it. Result has the ops
// as they were applied. Revalidation counts the facts that fit the ontology differently now, see Refit.
type Edited struct {
	ChangesetID  string           `json:"changeset_id"`
	Applied      int              `json:"applied"`
	Version      string           `json:"version"`
	Failed       []Refused        `json:"failed"`
	Migration    Migration        `json:"migration"`
	Revalidation map[string]int   `json:"revalidation"`
	Result       *registry.Result `json:"-"`
}

// object is an edit as the plain object that a decision answers with.
func (e *Edited) object() map[string]any {
	m, _ := store.Normalize(e).(map[string]any)
	return m
}

// HumanOps applies a person's schema edits at once as an accepted change set. What they touch is locked, and
// structure edits also steer later discovery runs (force_parent, forbid_type and forbid_property rules). An agent's
// edits do neither, and an agent cannot lock.
func (r *Review) HumanOps(ctx context.Context, ops []registry.Op, reviewer, rationale string) (*Edited, error) {
	return r.Edit(ctx, ops, "human", reviewer, rationale)
}

// Edit applies schema edits as one change set and brings the entities and facts in line with them, all of it or
// nothing. Only a person's edits tag what they touched and teach the agents.
func (r *Review) Edit(ctx context.Context, ops []registry.Op, kind, author, rationale string) (*Edited, error) {
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	for _, op := range ops {
		if err := MovesLater(op); err != nil {
			return nil, err
		}
	}
	out := &Edited{}
	err := r.whole(ctx, func(ctx context.Context) error {
		ctx = r.acting(ctx, author, "human ops")
		if kind != "human" {
			ctx = r.st.Acting(ctx, kind, author, "schema change", false)
		}
		change := func(ctx context.Context) error { return r.change(ctx, ops, kind, author, rationale, out) }
		if !slices.ContainsFunc(ops, movesFit) {
			out.Revalidation = map[string]int{}
			return change(ctx)
		}
		o, err := r.schema.Ontology(ctx)
		if err != nil {
			return err
		}
		out.Revalidation, err = r.Refit(ctx, partOfOps(ops, o), change)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// change applies the ops of an edit and moves the entities and facts that hang on them.
func (r *Review) change(ctx context.Context, ops []registry.Op, kind, author, rationale string, out *Edited) error {
	res, err := r.schema.Change(ctx, ops, kind, author, rationale)
	if err != nil {
		return err
	}
	if kind == "human" {
		if err := r.afterHumanOps(ctx, res.Applied, author); err != nil {
			return err
		}
	}
	out.ChangesetID, out.Applied, out.Version = res.ChangesetID, len(res.Applied), res.Version
	out.Failed, out.Result = Refusals(res.Failed), res
	out.Migration, err = r.migrate(ctx, res.Applied)
	return err
}

// MovesLater refuses an op that would have to move entities or facts on a later day, which nothing does.
func MovesLater(op registry.Op) error {
	day, err := bitemporal.NormTime(store.Str(op, "effective"))
	if err != nil || !movesData(op) || day <= bitemporal.Today() {
		return nil
	}
	return fault.Invalid("a %s cannot be planned for %s, because its entities and facts move at once. Make it on the "+
		"day, "+
		"or give the element an end with set_validity", registry.Kind(op), day)
}

// afterHumanOps tags what applied edits touched and records the rules they teach.
func (r *Review) afterHumanOps(ctx context.Context, ops []registry.Op, reviewer string) error {
	for _, op := range ops {
		if err := r.afterHumanOp(ctx, op, reviewer); err != nil {
			return err
		}
	}
	return nil
}

// afterHumanOp tags what one applied edit touched and records the rule it teaches.
func (r *Review) afterHumanOp(ctx context.Context, op registry.Op, reviewer string) error {
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return err
	}
	k := registry.Kind(op)
	status := "edited"
	if k == "deprecate" {
		status = "rejected"
	}
	if err := r.tagOp(ctx, o, op, status, reviewer); err != nil {
		return err
	}
	target, _ := op["target"].(string)
	switch {
	case k == "set_parent" && op["parent"] != nil && op["parent"] != "":
		parent, _ := op["parent"].(string)
		_, child, _ := elementOf(o, target)
		_, par, _ := elementOf(o, parent)
		_, err = r.AddRule(ctx, "force_parent", map[string]any{"child": child, "parent": par}, reviewer, "human")
	case k == "deprecate":
		kind, label, _ := elementOf(o, target)
		rule := "forbid_property"
		if kind == "class" {
			rule = "forbid_type"
		}
		_, err = r.AddRule(ctx, rule, map[string]any{"label": label}, reviewer, "human")
	}
	return err
}

// tagOp carries a decision on a schema op over to the review tag of the class or property it is about.
func (r *Review) tagOp(ctx context.Context, o *registry.Ontology, op registry.Op, status, reviewer string) error {
	tag := map[string]string{"accepted": "ACCEPTED", "edited": "REVIEWED", "rejected": "REJECTED"}[status]
	target, _ := op["id"].(string)
	if target == "" {
		target, _ = op["target"].(string)
	}
	if tag == "" || target == "" {
		return nil
	}
	k := registry.Kind(op)
	adds := k == "add_class" || k == "add_property"
	if tag == "REJECTED" && !adds && k != "deprecate" {
		tag = "REVIEWED"
	}
	tags, err := r.Tags(ctx)
	if err != nil {
		return err
	}
	if cur := tags[target]; tag == "ACCEPTED" && (!adds || cur == "REVIEWED" || cur == "REJECTED") {
		return nil
	}
	if kind, _, ok := elementOf(o, target); ok {
		return r.SetTag(ctx, kind, target, tag, reviewer)
	}
	return nil
}

// sigLabel is the normalised label of an element an op names by id, else of the value itself.
func sigLabel(o *registry.Ontology, x any) string {
	s, isStr := x.(string)
	if isStr {
		if _, l, ok := elementOf(o, s); ok {
			return textutil.NormLabel(l)
		}
	}
	if x == nil || s == "" && isStr {
		return ""
	}
	return textutil.NormLabel(predicateText(x))
}

// OpSignature is the label-based identity of a proposed op, stable across runs (ids of new elements are not).
func OpSignature(op registry.Op, o *registry.Ontology) string {
	lab := func(x any) string { return sigLabel(o, x) }
	str := func(k string) string { s, _ := op[k].(string); return s }
	switch k := registry.Kind(op); k {
	case "add_class":
		return "add_class|" + textutil.NormLabel(str("label"))
	case "add_property":
		kind := str("kind")
		if kind == "" {
			kind = "object"
		}
		return "add_property|" + kind + "|" + textutil.NormLabel(str("label")) + "|" + lab(op["domain"])
	case "add_alias":
		return "add_alias|" + lab(op["target"]) + "|" + textutil.NormLabel(strings.TrimLeft(str("alias"), "~"))
	case "set_parent":
		return "set_parent|" + lab(op["target"]) + "|" + lab(op["parent"])
	case "set_disjoint":
		a, b := lab(op["a"]), lab(op["b"])
		if b < a {
			a, b = b, a
		}
		return "set_disjoint|" + a + "|" + b
	default:
		parts := []string{}
		for _, f := range []string{"target", "source", "property"} {
			if basic.Present(op[f]) {
				parts = append(parts, lab(op[f]))
			}
		}
		return k + "|" + strings.Join(parts, "|")
	}
}

// The work of the team: discussion threads with mentions, notifications, ownership and
// assignment. None of it is a gate. Every correction still goes through tags and decisions, so locks, rules and
// the audit log behave as they do for any other caller.

// Kinds are the kinds of target a comment or assignment may be about.
var Kinds = []string{"fact", "entity", "class", "property", "proposal", "document"}

// mention finds @[Full Name] and @name mentions.
var mention = regexp.MustCompile(`@\[([^\]]+)\]|@([\p{L}\p{N}_][\p{L}\p{N}_.\-]*)`)

// shortMention turns @[Full Name] into @Full Name.
var shortMention = regexp.MustCompile(`@\[([^\]]+)\]`)

// event appends to the activity feed.
func (r *Review) event(ctx context.Context, kind, actor, text, link, target string) error {
	_, err := r.st.Insert(ctx, Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": target})
	return err
}

// notify tells a member something, unless the member did it or is not on the team.
func (r *Review) notify(ctx context.Context, member, kind, text, link, actor string) error {
	if member == "" || textutil.SameName(member, actor) {
		return nil
	}
	m, err := r.Member(ctx, member)
	if err != nil || m == nil {
		return err
	}
	_, err = r.st.Insert(ctx, Notifications, store.Row{"member": m.Name, "kind": kind, "text": text,
		"link": link, "actor": actor, "read": false})
	return err
}

// Notifications lists a member's notifications, newest first.
func (r *Review) Notifications(ctx context.Context, member string) ([]store.Row, error) {
	member, err := r.teamName(ctx, member)
	if err != nil {
		return nil, err
	}
	rows, err := r.rows(ctx, Notifications, expr.Eq("member", member))
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return rows, nil
}

// OwnerMap gives every class and property its owner: a class without one of its own takes its nearest
// ancestor's, a property its domain's.
func (r *Review) OwnerMap(ctx context.Context, o *registry.Ontology) (map[string]string, error) {
	rows, err := r.st.Rows(ctx, Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	direct := map[string]string{}
	for _, row := range rows {
		direct[store.Str(row, "target_id")] = store.Str(row, "owner")
	}
	out := map[string]string{}
	for _, c := range o.ClassList() {
		for _, cid := range append([]string{c.ID}, o.Ancestors(c.ID)...) {
			if w, ok := direct[cid]; ok {
				out[c.ID] = w
				break
			}
		}
	}
	for _, p := range o.PropertyList() {
		if w := direct[p.ID]; w != "" {
			out[p.ID] = w
		} else if w := out[p.Domain]; w != "" {
			out[p.ID] = w
		}
	}
	return out, nil
}

// SetOwner makes a member the owner of a class or property, or clears its owner.
func (r *Review) SetOwner(ctx context.Context, target, owner, actor string) error {
	if err := r.needSchema(); err != nil {
		return err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return err
	}
	_, label, ok := elementOf(o, target)
	if !ok {
		return fault.Missing(target)
	}
	if owner != "" {
		if owner, err = r.onTeam(ctx, owner); err != nil {
			return err
		}
	}
	ctx = r.acting(ctx, actor, "set owner")
	if _, err := r.st.Delete(ctx, Owners, expr.Eq("target_id", target)); err != nil {
		return err
	}
	if owner != "" {
		if _, err := r.st.Insert(ctx, Owners, store.Row{"target_id": target, "owner": owner, "set_by": actor,
			"at": store.NowOf(ctx)}); err != nil {
			return err
		}
	}
	link := "#/ontology/" + target
	text := "removed the owner of “" + label + "”"
	if owner != "" {
		text = "made " + owner + " the owner of “" + label + "”"
	}
	if err := r.event(ctx, "owner", actor, text, link, target); err != nil {
		return err
	}
	return r.notify(ctx, owner, "owner", actor+" made you the owner of “"+label+"”", link, actor)
}

// OpenAssignments lists the open assignments, newest first. One closes itself once its fact or entity has been
// reviewed or its fact is gone. A look at the past leaves those out and writes nothing.
func (r *Review) OpenAssignments(ctx context.Context) ([]store.Row, error) {
	rows, err := r.rows(ctx, Assignments, expr.Eq("status", "open"))
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	slices.Reverse(rows)
	tags, err := r.Tags(ctx)
	if err != nil {
		return nil, err
	}
	gone, err := r.goneFacts(ctx, rows)
	if err != nil {
		return nil, err
	}
	past := store.ViewOf(ctx) != nil
	var keep []store.Row
	for _, a := range rows {
		k, id := store.Str(a, "target_kind"), store.Str(a, "target_id")
		reviewed := tags[id] != "" && tags[id] != "UNREVIEWED"
		if (k == "fact" || k == "entity") && (reviewed || gone[id]) {
			if past {
				continue
			}
			if _, err := r.update(ctx, Assignments, expr.Eq("id", store.Str(a, "id")), store.Row{"status": "done",
				"done_at": store.NowOf(ctx)}); err != nil {
				return nil, err
			}
			continue
		}
		keep = append(keep, a)
	}
	return keep, nil
}

// goneFacts are the facts assigned that are no longer live.
func (r *Review) goneFacts(ctx context.Context, rows []store.Row) (map[string]bool, error) {
	out := map[string]bool{}
	if r.graph == nil {
		return out, nil
	}
	for _, a := range rows {
		if store.Str(a, "target_kind") != "fact" {
			continue
		}
		f, err := r.graph.Fact(ctx, store.Str(a, "target_id"))
		if err != nil {
			return nil, err
		}
		if f != nil && !live(f) {
			out[store.Str(f, "id")] = true
		}
	}
	return out, nil
}

// Assign hands targets to a member (or takes them back with no assignee) and returns how many it moved.
func (r *Review) Assign(ctx context.Context, targets []TagTarget, assignee, note, actor string) (int, error) {
	if assignee != "" {
		var err error
		if assignee, err = r.onTeam(ctx, assignee); err != nil {
			return 0, err
		}
	}
	ctx = r.acting(ctx, actor, "assign")
	done := 0
	var first TagTarget
	for _, t := range targets {
		if !slices.Contains(Kinds, t.Kind) || t.ID == "" {
			continue
		}
		if _, err := r.update(ctx, Assignments, expr.And(expr.Eq("target_id", t.ID), expr.Eq("status", "open")),
			store.Row{"status": "moved", "done_at": store.NowOf(ctx)}); err != nil {
			return 0, err
		}
		if assignee != "" {
			if _, err := r.st.Insert(ctx, Assignments, store.Row{"target_kind": t.Kind, "target_id": t.ID,
				"assignee": assignee, "assigned_by": actor, "note": note, "status": "open"}); err != nil {
				return 0, err
			}
		}
		if done == 0 {
			first = t
		}
		done++
	}
	if done == 0 || assignee == "" {
		return done, nil
	}
	return done, r.toldAssigned(ctx, first, done, assignee, note, actor)
}

// toldAssigned records an assignment in the feed and tells the assignee.
func (r *Review) toldAssigned(ctx context.Context, first TagTarget, done int, assignee, note, actor string) error {
	v, err := r.look(ctx)
	if err != nil {
		return err
	}
	label, link, err := r.describe(ctx, v, first.Kind, first.ID)
	if err != nil {
		return err
	}
	what := "“" + label + "”"
	if done > 1 {
		what, link = strconv.Itoa(done)+" items", "#/inbox"
	}
	if err := r.event(ctx, "assign", actor, "assigned "+what+" to "+assignee, link, first.ID); err != nil {
		return err
	}
	text := actor + " assigned " + what + " to you"
	if note != "" {
		text += ": " + note
	}
	return r.notify(ctx, assignee, "assign", text, link, actor)
}

// Finish closes the open assignments of a target.
func (r *Review) Finish(ctx context.Context, target string) (int, error) {
	return r.update(ctx, Assignments, expr.And(expr.Eq("target_id", target), expr.Eq("status", "open")),
		store.Row{"status": "done", "done_at": store.NowOf(ctx)})
}

// Thread is one discussion: its root's id, whether it is resolved and by whom, and its comments in order.
type Thread struct {
	ID         string
	Resolved   bool
	ResolvedBy string
	Comments   []store.Row
}

// Threads lists the discussions about a target: open ones first, then by when they started.
func (r *Review) Threads(ctx context.Context, target string) ([]Thread, error) {
	rows, err := r.rows(ctx, Comments, expr.Eq("target_id", target))
	if err != nil {
		return nil, err
	}
	by := map[string]*Thread{}
	var order []string
	for _, c := range rows {
		if id := store.Str(c, "id"); id == store.Str(c, "thread_id") {
			by[id] = &Thread{ID: id, Resolved: store.Bool(c, "resolved"), ResolvedBy: store.Str(c, "resolved_by")}
			order = append(order, id)
		}
	}
	for _, c := range rows {
		if t := by[store.Str(c, "thread_id")]; t != nil {
			t.Comments = append(t.Comments, c)
		}
	}
	out := make([]Thread, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Resolved != out[j].Resolved {
			return !out[i].Resolved
		}
		return store.Str(out[i].Comments[0], "created_at") < store.Str(out[j].Comments[0], "created_at")
	})
	return out, nil
}

// Comment adds a comment, a new thread or a reply, tells the people mentioned and those who follow the target,
// and reopens a resolved thread it replies to.
func (r *Review) Comment(ctx context.Context, kind, target, body, thread, actor string) (store.Row, error) {
	text := strings.TrimSpace(body)
	if text == "" || !slices.Contains(Kinds, kind) {
		return nil, fault.Invalid("write something first")
	}
	root, err := r.rootOf(ctx, thread, target)
	if err != nil {
		return nil, err
	}
	mentioned, err := r.mentions(ctx, text)
	if err != nil {
		return nil, err
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, err
	}
	cid := textutil.NewID("com")
	tid := cid
	if root != nil {
		tid = store.Str(root, "id")
	}
	ctx = r.acting(ctx, actor, "comment")
	row := store.Row{"id": cid, "target_kind": kind, "target_id": target, "thread_id": tid, "body": text,
		"author": actor, "mentions": basic.Anys(mentioned), "resolved": false}
	if _, err := r.st.Insert(ctx, Comments, row); err != nil {
		return nil, err
	}
	if root != nil && store.Bool(root, "resolved") {
		if _, err := r.update(ctx, Comments, expr.Eq("id", store.Str(root, "id")), store.Row{"resolved": false,
			"resolved_by": nil}); err != nil {
			return nil, err
		}
	}
	if err := r.tellComment(ctx, kind, target, text, root, mentioned, actor); err != nil {
		return nil, err
	}
	return r.st.Get(ctx, Comments, cid)
}

// rootOf is the first comment of the thread that a reply joins, nil for a new thread. The thread may be named by any
// of its comments.
func (r *Review) rootOf(ctx context.Context, thread, target string) (store.Row, error) {
	if thread == "" {
		return nil, nil
	}
	root, err := r.st.Get(ctx, Comments, thread)
	if err != nil {
		return nil, err
	}
	if tid := store.Str(root, "thread_id"); root != nil && tid != thread {
		if root, err = r.st.Get(ctx, Comments, tid); err != nil {
			return nil, err
		}
	}
	if root == nil || store.Str(root, "target_id") != target {
		return nil, fault.Missing(thread)
	}
	return root, nil
}

// mentions are the team members a text mentions, in the order first mentioned.
func (r *Review) mentions(ctx context.Context, text string) ([]string, error) {
	team, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]string{}
	for _, m := range team {
		known[textutil.NameKey(m.Name)] = m.Name
	}
	var out []string
	for _, m := range mention.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if n, ok := known[textutil.NameKey(name)]; ok && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// tellComment records a comment in the feed and notifies the mentioned and the target's followers.
func (r *Review) tellComment(ctx context.Context, kind, target, text string, root store.Row, mentioned []string,
	actor string) error {
	v, err := r.look(ctx)
	if err != nil {
		return err
	}
	label, link, err := r.describe(ctx, v, kind, target)
	if err != nil {
		return err
	}
	short := shortMention.ReplaceAllString(text, "@$1")
	if utf8.RuneCountInString(short) > 140 {
		short = string([]rune(short)[:137]) + "…"
	}
	verb := "commented"
	if root != nil {
		verb = "replied"
	}
	if err := r.event(ctx, "comment", actor, verb+" on “"+label+"”: "+short, link, target); err != nil {
		return err
	}
	for _, m := range mentioned {
		if err := r.notify(ctx, m, "mention", actor+" mentioned you on “"+label+"”: "+short, link, actor); err != nil {
			return err
		}
	}
	audience, err := r.audience(ctx, v, kind, target, root)
	if err != nil {
		return err
	}
	nkind := "comment"
	if root != nil {
		nkind = "reply"
	}
	for _, m := range audience {
		if !slices.Contains(mentioned, m) {
			if err := r.notify(ctx, m, nkind, actor+" "+verb+" on “"+label+"”: "+short, link, actor); err != nil {
				return err
			}
		}
	}
	return nil
}

// audience are the people who follow a target: the thread's authors, the assignees, the owner of its class or
// property and a proposal's author.
func (r *Review) audience(ctx context.Context, v *view, kind, target string, root store.Row) ([]string, error) {
	set := map[string]bool{}
	if root != nil {
		rows, err := r.rows(ctx, Comments, expr.Eq("thread_id", store.Str(root, "id")))
		if err != nil {
			return nil, err
		}
		for _, c := range rows {
			set[store.Str(c, "author")] = true
		}
	}
	as, err := r.rows(ctx, Assignments, expr.And(expr.Eq("target_id", target), expr.Eq("status", "open")))
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		set[store.Str(a, "assignee")] = true
	}
	cls, err := r.classOf(ctx, v, kind, target, set)
	if err != nil {
		return nil, err
	}
	own, err := r.OwnerMap(ctx, v.o)
	if err != nil {
		return nil, err
	}
	if w := own[cls]; w != "" {
		set[w] = true
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

// classOf is the class or property whose owner follows a target, a proposal's author joins the audience.
func (r *Review) classOf(ctx context.Context, v *view, kind, target string, set map[string]bool) (string, error) {
	switch kind {
	case "entity":
		if e := v.Resolve(target); e != nil {
			return store.Str(e, "class_id"), nil
		}
		return "", nil
	case "fact":
		if r.graph == nil {
			return "", nil
		}
		a, err := r.graph.Fact(ctx, target)
		if err != nil || a == nil {
			return "", err
		}
		return store.Str(a, "property_id"), nil
	case "proposal":
		p, err := r.st.Get(ctx, Proposals, target)
		if err != nil {
			return "", err
		}
		if p != nil {
			set[store.Str(p, "author")] = true
		}
	}
	return target, nil
}

// Resolve resolves or reopens a thread.
func (r *Review) Resolve(ctx context.Context, thread string, resolved bool, actor string) (store.Row, error) {
	root, err := r.st.Get(ctx, Comments, thread)
	if err != nil {
		return nil, err
	}
	if root == nil || store.Str(root, "id") != store.Str(root, "thread_id") {
		return nil, fault.Missing(thread)
	}
	ctx = r.acting(ctx, actor, "resolve")
	var by any
	if resolved {
		by = actor
	}
	if _, err := r.update(ctx, Comments, expr.Eq("id", thread), store.Row{"resolved": resolved,
		"resolved_by": by}); err != nil {
		return nil, err
	}
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	label, link, err := r.describe(ctx, v, store.Str(root, "target_kind"), store.Str(root, "target_id"))
	if err != nil {
		return nil, err
	}
	verb := "reopened"
	if resolved {
		verb = "resolved"
	}
	if err := r.event(ctx, "resolve", actor, verb+" a discussion on “"+label+"”", link,
		store.Str(root, "target_id")); err != nil {
		return nil, err
	}
	if resolved {
		if err := r.notify(ctx, store.Str(root, "author"), "resolve", actor+" resolved your discussion on “"+label+
			"”", link, actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Comments, thread)
}

// The agent tools of the review domain: suggest a fact, report a wrong answer, and see what became of either. They are
// the only agent tools that write, and all they write is a suggestion for a person to accept or reject. Names,
// descriptions and input schemas are in tools.json.

//go:embed tools.json
var toolsJSON []byte

var _ tool.Set = Toolset{}

// Toolset offers suggestions to agents.
type Toolset struct{ R *Review }

// Tools lists the tools.
func (Toolset) Tools() []tool.Tool {
	return tool.Parse(toolsJSON)
}

// Call runs one tool. A claim that cannot be taken as made is answered with its error.
func (t Toolset) Call(ctx context.Context, name string, raw []byte) (any, error) {
	run, ok := map[string]func(context.Context, *Review, []byte) (map[string]any, error){"suggest_fact": suggestTool,
		"report_wrong_answer": reportTool, "suggestion_status": statusTool}[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	r := t.R
	if s, bound := scope.From(ctx); bound {
		var err error
		if r, err = t.R.For(ctx, s); err != nil {
			return nil, err
		}
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	out, err := run(ctx, r, raw)
	var bad *json.UnmarshalTypeError
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &bad), errors.As(err, &syntax):
		return map[string]any{"error": "the arguments do not fit the tool: " + err.Error()}, nil
	}
	return tool.Answer(out, err)
}

// suggestTool answers suggest_fact.
func suggestTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	var c FactClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return received(r.SuggestFact(ctx, c))
}

// reportTool answers report_wrong_answer.
func reportTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	var c WrongClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return received(r.ReportWrong(ctx, c))
}

// received is what became of a claim, for an agent.
func received(x *Received, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": x.Status, "note": x.Note}
	if x.ID != "" {
		out["id"] = x.ID
	}
	if x.FactID != "" {
		out["fact_id"] = x.FactID
	}
	return out, nil
}

// statusTool answers suggestion_status.
func statusTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	in := struct {
		ID, Agent string
		Limit     int
	}{Limit: suggestionPage}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	var where []expr.Expr
	if in.ID != "" {
		where = append(where, expr.Eq("id", in.ID))
	}
	if in.Agent != "" {
		where = append(where, expr.Eq("agent", in.Agent))
	}
	rows, err := r.rows(r.bound(ctx), Suggestions, expr.And(where...))
	if err != nil {
		return nil, err
	}
	if in.ID != "" && len(rows) == 0 {
		return nil, fault.Invalid("no suggestion has the id %q", in.ID)
	}
	slices.Reverse(rows)
	items := []any{}
	for _, s := range shownAll(rows[:min(len(rows), min(max(in.Limit, 1), 100))]) {
		st := store.Str(s, "status")
		if st == "open" {
			st = "waiting"
		}
		items = append(items, map[string]any{"id": s["id"], "kind": s["kind"], "status": st, "agent": s["agent"],
			"why": s["why"], "note": s["note"], "fact_id": s["result_id"], "created_at": s["created_at"],
			"decided_at": s["decided_at"]})
	}
	return map[string]any{"total": len(rows), "items": items}, nil
}

// One look at the graph for a team call: the ontology, every entity by id and the review tags, and
// how a fact, an entity or any target reads in a list.

// live tells whether a fact is in a live state.
func live(a store.Row) bool {
	s := store.Str(a, "status")
	return s == "committed" || s == "pending"
}

// view is what a team call reads once: what shows a fact, the whole ontology, and the entities in their order.
type view struct {
	knowledge.GraphView
	o     *registry.Ontology
	order []string
}

// look reads the ontology, the entities and the tags. A missing port gives an empty part.
func (r *Review) look(ctx context.Context) (*view, error) {
	v := &view{o: registry.New()}
	v.Entities = map[string]store.Row{}
	var err error
	if r.schema != nil {
		if v.o, err = r.schema.Ontology(ctx); err != nil {
			return nil, err
		}
	}
	v.Words = knowledge.OntologyView{O: v.o}
	if r.graph != nil {
		ents, err := r.graph.Entities(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			id := store.Str(e, "id")
			v.Entities[id] = e
			v.order = append(v.order, id)
		}
	}
	if v.Tags, err = r.Tags(ctx); err != nil {
		return nil, err
	}
	return v, nil
}

// describe is the label and link of anything a comment, assignment or notification can point at.
func (r *Review) describe(ctx context.Context, v *view, kind, id string) (string, string, error) {
	switch kind {
	case "class", "property":
		if _, l, ok := elementOf(v.o, id); ok {
			return l, "#/ontology/" + id, nil
		}
		return id, "#/ontology/" + id, nil
	case "entity":
		if e := v.Resolve(id); e != nil {
			return store.Str(e, "name"), "#/entities/" + store.Str(e, "id"), nil
		}
		return id, "#/entities/" + id, nil
	case "fact":
		return r.describeFact(ctx, v, id)
	case "proposal":
		p, err := r.st.Get(ctx, Proposals, id)
		if err != nil || p == nil {
			return id, "#/proposals/" + id, err
		}
		return store.Str(p, "title"), "#/proposals/" + id, nil
	case "document":
		return id, "#/sources/" + id, nil
	}
	return id, "#/overview", nil
}

// describeFact reads a fact as "subject, property, object".
func (r *Review) describeFact(ctx context.Context, v *view, id string) (string, string, error) {
	link := "#/item/fact/" + id
	if r.graph == nil {
		return "a fact", link, nil
	}
	a, err := r.graph.Fact(ctx, id)
	if err != nil || a == nil {
		return "a fact", link, err
	}
	f := v.Fact(a)
	return fmt.Sprintf("%s, %s, %s", cmp.Or(f.SubjectName(), "?"), f.Property.Label, basic.Show(f.Says())), link, nil
}

// What the workbench's team screens read beside the queue and the threads (team.py): saved views, the label and
// link of any target, the conflict groups behind the conflicts screen, and a notification on someone's behalf.

// savedViews are the saved views: a screen's filters under a name, for their owner or for the whole team.
var savedViews = &store.Table{Name: "team_views", Defaults: store.Row{"shared": false}, Columns: store.Cols(
	"id", store.Text, "name", store.Text, "view", store.Text, "query", store.JSON, "owner", store.Text,
	"shared", store.Boolean, "created_at", store.Stamp)}

// Views lists the views an actor sees, by name: the shared ones and their own.
func (r *Review) Views(ctx context.Context, actor string) ([]store.Row, error) {
	rows, err := r.st.Rows(ctx, savedViews, store.Query{})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return store.Str(rows[i], "name") < store.Str(rows[j], "name") })
	out := []store.Row{}
	for _, v := range rows {
		if store.Bool(v, "shared") || store.Str(v, "owner") == actor {
			out = append(out, v)
		}
	}
	return out, nil
}

// SaveView keeps a view. Empty query values and the offset are left out.
func (r *Review) SaveView(ctx context.Context, name, view string, query map[string]any, shared bool,
	actor string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fault.Invalid("give the view a name")
	}
	q := map[string]any{}
	for k, v := range query {
		if v == nil || v == "" || k == "offset" {
			continue
		}
		q[k] = v
	}
	return r.st.Insert(ctx, savedViews, store.Row{"name": strings.TrimSpace(name), "view": view, "query": q,
		"owner": actor, "shared": shared})
}

// DeleteView deletes a view. Only its owner or a steward may.
func (r *Review) DeleteView(ctx context.Context, id, actor string, steward bool) error {
	v, err := r.st.Get(ctx, savedViews, id)
	if err != nil {
		return err
	}
	if v == nil {
		return fault.Missing(id)
	}
	if store.Str(v, "owner") != actor && !steward {
		return fault.Forbidden("only its owner or a steward can delete a shared view")
	}
	_, err = r.st.Delete(r.acting(ctx, actor, "delete saved view"), savedViews, expr.Eq("id", id))
	return err
}

// Describer reads the graph once and returns what names any target a comment, assignment or notification can
// point at: its label and its link.
func (r *Review) Describer(ctx context.Context) (func(kind, id string) (string, string, error), error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	return func(kind, id string) (string, string, error) { return r.describe(ctx, v, kind, id) }, nil
}

// ConflictGroups are the groups behind the conflicts screen: several current values where a property takes one,
// a statement both asserted and denied, up to limit pairs of entities that look like one, and the classes and
// properties that may be one.
type ConflictGroups struct {
	Values         [][]store.Row
	Contradictions [][]store.Row
	Duplicates     []DupPair
	Schema         []SchemaPair
}

// ConflictList reads the conflict groups.
func (r *Review) ConflictList(ctx context.Context, limit int) (*ConflictGroups, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	many, both := valueConflicts(ctx, liveRows, v.o)
	dups, err := r.dupPairs(ctx, v, limit)
	if err != nil {
		return nil, err
	}
	if dups == nil {
		dups = []DupPair{}
	}
	near, err := r.schemaPairs(ctx, v, liveRows)
	if err != nil {
		return nil, err
	}
	return &ConflictGroups{Values: many, Contradictions: both, Duplicates: dups, Schema: near}, nil
}

// Notify tells a member something, unless the member did it or is not on the team.
func (r *Review) Notify(ctx context.Context, member, kind, text, link, actor string) error {
	return r.notify(r.bound(ctx), member, kind, text, link, actor)
}
