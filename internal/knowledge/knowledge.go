// Package knowledge is the instance graph: entities, mentions, assertions (facts) and evidence on both time axes,
// entity resolution and merges that can be undone, contradiction handling, merging near-duplicate facts, quote-backed
// entity summaries, neighbourhoods and paths, and the derived-data side of deleting a source.
//
// The passes run after population, in order (resolution, contradiction, summaries), and each can run on its own at
// any time. None calls a model unless switched to model mode (settings knowledge.resolution auto|suggest|off,
// contradiction rules|model|off, summaries template|model|off). A model call takes the request's Models
// and resolves them with llmgateway.Resolve.
package knowledge

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Tags are the review tags, in order.
var Tags = []string{"UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"}

// Modes say how each pass runs.
type Modes struct {
	Resolution    string
	Contradiction string
	Summaries     string
}

// ModesOf reads the modes from the effective settings of the call's namespace and request. With model calls off
// for the contradiction or summary step, a model mode falls back to rules or templates.
func ModesOf(ctx context.Context) Modes {
	kn := kset.Effective(ctx).GetKnowledge()
	m := Modes{Resolution: kn.GetResolution(), Contradiction: kn.GetContradiction(), Summaries: kn.GetSummaries()}
	if m.Contradiction == "model" && !kset.LLMOn(ctx, "contradict") {
		m.Contradiction = "rules"
	}
	if m.Summaries == "model" && !kset.LLMOn(ctx, "summarize") {
		m.Summaries = "template"
	}
	return m
}

// Options are the seams of a Knowledge, nil ports get the in-memory implementations.
type Options struct {
	Registry Registry
	Review   Review
	Docs     Docs
	LLM      llmgateway.Generator
	Judge    Judge
	Modes    *Modes
	// Matched is called after a save that started rules, with the matches ready to be taken. Without it no save is
	// matched against rules.
	Matched func(ctx context.Context, s scope.Scope)
	// Changed is called after every save that changed something.
	Changed func(ctx context.Context, s scope.Scope)
}

// Knowledge is the knowledge domain bound to one scope.
type Knowledge struct {
	st     *store.Store
	reg    Registry
	review Review
	docs   Docs
	judge  Judge
	modes  *Modes
}

// Open makes the knowledge domain over its database for one scope.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Knowledge, error) {
	st, err := store.Open(ctx, d, s, tables...)
	if err != nil {
		return nil, err
	}
	k := &Knowledge{st: st, reg: o.Registry, review: o.Review, docs: o.Docs, judge: o.Judge}
	if k.judge == nil && o.LLM != nil {
		k.judge = llmJudge{Gen: o.LLM}
	}
	if k.reg == nil {
		k.reg = NewMemOntology()
	}
	if k.review == nil {
		k.review = NewMemReview()
	}
	if k.docs == nil {
		k.docs = NewMemDocs()
	}
	k.docs = scopedDocs{docs: k.docs, sc: s}
	if o.Modes != nil {
		k.SetModes(*o.Modes)
	}
	if o.Matched != nil || o.Changed != nil {
		st.Watch(k.watcher(o.Matched, o.Changed))
	}
	return k, nil
}

// For returns the same domain bound to another scope.
func (k *Knowledge) For(ctx context.Context, s scope.Scope) (*Knowledge, error) {
	if s == k.st.Scope() {
		return k, nil
	}
	st, err := k.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	out := *k
	out.st = st
	if d, ok := k.docs.(scopedDocs); ok {
		out.docs = scopedDocs{docs: d.docs, sc: s}
	}
	return &out, nil
}

// scopedDocs reads documents in the scope of the domain it belongs to, whatever scope the context names.
type scopedDocs struct {
	docs Docs
	sc   scope.Scope
}

// Documents reads documents by id.
func (d scopedDocs) Documents(ctx context.Context, ids []string) (map[string]Document, error) {
	read := func(ctx context.Context, ids []string) (map[string]Document, error) {
		return d.docs.Documents(scope.With(ctx, d.sc), ids)
	}
	if o := onceIn(ctx, d.sc); o != nil {
		return o.documents(ctx, ids, read)
	}
	return read(ctx, ids)
}

// Store is the underlying bitemporal store.
func (k *Knowledge) Store() *store.Store {
	return k.st
}

// SetModes fixes how the passes run, in place of the effective settings.
func (k *Knowledge) SetModes(m Modes) {
	k.modes = &m
}

// modesFor returns the fixed modes, else the effective settings' modes for the call.
func (k *Knowledge) modesFor(ctx context.Context) Modes {
	if k.modes != nil {
		return *k.modes
	}
	return ModesOf(ctx)
}

// Review is the review port in use.
func (k *Knowledge) Review() Review {
	return k.review
}

// Docs is the document port in use.
func (k *Knowledge) Docs() Docs {
	return k.docs
}

// Ontology reads the ontology as of the context's view, from the registry port in use.
func (k *Knowledge) Ontology(ctx context.Context) (Ontology, error) {
	return k.onto(ctx)
}

// ctx prepares a context for store writes: the document source for valid time of mentions and evidence.
func (k *Knowledge) ctx(ctx context.Context) context.Context {
	return withDocs(ctx, k.docs)
}

// onto reads the ontology as of the context's view.
func (k *Knowledge) onto(ctx context.Context) (Ontology, error) {
	if o := onceIn(ctx, k.st.Scope()); o != nil {
		return o.ontology(ctx, k.reg.Ontology)
	}
	return k.reg.Ontology(ctx)
}

type actorKey struct{}

type actor struct {
	kind, author string
}

// acting stamps who writes and why on every version written under the returned context.
func (k *Knowledge) acting(ctx context.Context, kind, author, reason string, atomic bool) context.Context {
	kind = access.HandOf(ctx, kind)
	ctx = k.st.Acting(ctx, kind, author, reason, atomic)
	return context.WithValue(ctx, actorKey{}, actor{kind: kind, author: author})
}

// actorOf returns who the context acts as, with defaults.
func actorOf(ctx context.Context, kind, author string) (string, string) {
	a, _ := ctx.Value(actorKey{}).(actor)
	if a.kind != "" {
		kind = a.kind
	}
	if a.author != "" {
		author = a.author
	}
	return kind, author
}

// logABox appends an op to the ABox log.
func (k *Knowledge) logABox(ctx context.Context, op map[string]any, kind, author string) error {
	_, err := k.st.Insert(ctx, Oplog, store.Row{"op": op, "author_kind": access.HandOf(ctx, kind),
		"author": author, "version": "", "created_at": store.NowOf(ctx)})
	return err
}

// get reads one row by id.
func (k *Knowledge) get(ctx context.Context, t *store.Table, id string) (store.Row, error) {
	return k.st.Get(ctx, t, id)
}

// rows reads rows matching a filter in the order they were made.
func (k *Knowledge) rows(ctx context.Context, t *store.Table, where expr.Expr) ([]store.Row, error) {
	q := store.Query{Where: where}
	if t.Has("created_at") && t.Has("id") {
		q.Order = []expr.Order{expr.Asc("created_at"), expr.Asc("id")}
	} else if t.Has("id") {
		q.Order = []expr.Order{expr.Asc("id")}
	}
	return k.st.Rows(ctx, t, q)
}

// update changes the rows matching a filter.
func (k *Knowledge) update(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row) (int, error) {
	return k.st.Update(k.ctx(ctx), t, where, "", vals)
}

// insert writes one row and returns its id.
func (k *Knowledge) insert(ctx context.Context, t *store.Table, r store.Row) (string, error) {
	return k.st.Insert(k.ctx(ctx), t, r)
}

// Entity returns an entity row, following merge redirects, nil when there is none.
func (k *Knowledge) Entity(ctx context.Context, id string) (store.Row, error) {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		e, err := k.get(ctx, Entities, id)
		if err != nil || e == nil {
			return nil, err
		}
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e, nil
		}
		id = store.Str(e, "merged_into")
	}
	return nil, nil
}

// NewEntity describes an entity to add.
type NewEntity struct {
	ClassID   string
	Name      string
	Origin    string
	Aliases   []string
	Author    string
	ValidFrom string
	ValidTo   string
	ID        string
}

// AddEntity adds an entity and logs it.
func (k *Knowledge) AddEntity(ctx context.Context, e NewEntity) (string, error) {
	if e.Origin == "" {
		e.Origin = "agent"
	}
	if e.Author == "" {
		e.Author = "pipeline"
	}
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	aliases := make([]any, 0, len(e.Aliases))
	for _, a := range e.Aliases {
		aliases = append(aliases, a)
	}
	r := store.Row{"class_id": e.ClassID, "name": e.Name, "norm": textutil.NormName(e.Name), "aliases": aliases,
		"status": "active", "origin": e.Origin, "locked": e.Origin == "human", "ontology_version": o.Version(),
		"valid_from": basic.NilIfBlank(e.ValidFrom), "valid_to": basic.NilIfBlank(e.ValidTo)}
	if e.ID != "" {
		r["id"] = e.ID
	}
	id, err := k.insert(k.acting(ctx, e.Origin, e.Author, "add entity", false), Entities, r)
	if err != nil {
		return "", err
	}
	return id, k.logABox(ctx, map[string]any{"op": "add_entity", "id": id, "class": e.ClassID, "name": e.Name},
		e.Origin, e.Author)
}

// Span is a piece of evidence: where in which document a statement was read.
type Span struct {
	DocID    string
	Revision int
	Start    int
	End      int
	Quote    string
	Speaker  string
	Context  string
	Dated    bool   // From and To are known: they are what the quote states, empty where it states nothing
	From, To string // when the statement holds, in the quote's own words
}

// AddEvidence attaches a span to a fact or entity.
func (k *Knowledge) AddEvidence(ctx context.Context, targetKind, targetID string, sp Span) (string, error) {
	if sp.Revision == 0 {
		sp.Revision = 1
	}
	r := store.Row{"target_kind": targetKind, "target_id": targetID, "doc_id": sp.DocID, "revision": sp.Revision,
		"start": sp.Start, "end": sp.End, "quote": sp.Quote, "speaker": basic.NilIfBlank(sp.Speaker),
		"context": basic.NilIfBlank(sp.Context)}
	if sp.Dated {
		r["dated"], r["says_from"], r["says_to"] = true, basic.NilIfBlank(sp.From), basic.NilIfBlank(sp.To)
	}
	return k.insert(ctx, Evidence, r)
}

// EvidenceFor lists the evidence of a target in text order.
func (k *Knowledge) EvidenceFor(ctx context.Context, targetID string) ([]store.Row, error) {
	return k.st.Rows(ctx, Evidence, store.Query{Where: expr.Eq("target_id", targetID),
		Order: []expr.Order{expr.Asc("start"), expr.Asc("id")}})
}

// CloseValid ends the valid interval of a fact at validTo: the world moved on and the fact stays believed for the
// interval it had. A committed fact whose end has passed becomes superseded.
func (k *Knowledge) CloseValid(ctx context.Context, id, validTo, reason, byID string) (bool, error) {
	return k.closeAt(ctx, id, validTo, reason, byID, "")
}

// closeAt does the work of CloseValid and records where the end came from, empty when the caller does not know.
func (k *Knowledge) closeAt(ctx context.Context, id, validTo, reason, byID, source string) (bool, error) {
	row, err := k.get(ctx, Assertions, id)
	if err != nil || row == nil {
		return false, err
	}
	if vf := store.Str(row, "valid_from"); vf != "" && validTo < vf {
		return false, nil
	}
	kept := ""
	if source == endNext || source == endDenied {
		kept = keptEnd(row)
	}
	vals := store.Row{"valid_to": validTo, "features": stampEnd(store.Map(row, "features"), source, kept)}
	if store.Str(row, "status") == "committed" && validTo <= bitemporal.Today() {
		vals["status"] = "superseded"
	}
	kind, author := actorOf(ctx, "agent", "pipeline")
	if reason == "" {
		reason = "valid interval closed"
	}
	if _, err := k.update(k.acting(ctx, kind, author, reason, false), Assertions, expr.Eq("id", id), vals); err != nil {
		return false, err
	}
	op := map[string]any{"op": "supersede", "id": id, "valid_to": validTo, "by": basic.NilIfBlank(byID),
		"reason": reason}
	return true, k.logABox(ctx, op, kind, author)
}

// ReviewTag is the review tag of a fact or an entity: its own tag, else REJECTED for a rejected one, REVIEWED for a
// person's and UNREVIEWED for an agent's.
func ReviewTag(r store.Row, tags map[string]string) string {
	if t, ok := tags[store.Str(r, "id")]; ok {
		return t
	}
	if store.Str(r, "status") == "rejected" {
		return "REJECTED"
	}
	if store.Str(r, "origin") == "human" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// Survivor follows merges to the entity that stands for an id now, nil when there is none.
func Survivor(entities map[string]store.Row, id string) store.Row {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		e, ok := entities[id]
		if !ok {
			return nil
		}
		seen[id] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e
		}
		id = store.Str(e, "merged_into")
	}
	return nil
}

// aliasesOf reads the aliases of an entity row.
func aliasesOf(e store.Row) []string {
	return store.Strings(e, "aliases")
}

// namesOf is the name of an entity followed by its aliases.
func namesOf(e store.Row) []string {
	return append([]string{store.Str(e, "name")}, aliasesOf(e)...)
}

// The access actions of KnowledgeService: reading is ontology.read, deciding what is one entity or what holds is
// review.decide and writing facts is sources.upload.

// init registers the actions of the service's procedures.
func init() {
	r, d := access.OntologyRead, access.ReviewDecide
	access.Register(map[string]string{
		knowledgev1connect.KnowledgeServiceGetEntityProcedure:       r,
		knowledgev1connect.KnowledgeServiceListEntitiesProcedure:    r,
		knowledgev1connect.KnowledgeServiceListFactsProcedure:       r,
		knowledgev1connect.KnowledgeServiceFactHistoryProcedure:     r,
		knowledgev1connect.KnowledgeServiceNeighboursProcedure:      r,
		knowledgev1connect.KnowledgeServicePathsProcedure:           r,
		knowledgev1connect.KnowledgeServiceMergeCandidatesProcedure: r,
		knowledgev1connect.KnowledgeServiceContradictionsProcedure:  r,
		knowledgev1connect.KnowledgeServiceDuplicatesProcedure:      r,
		knowledgev1connect.KnowledgeServiceSummaryProcedure:         r,
		knowledgev1connect.KnowledgeServiceSnapshotProcedure:        r,
		knowledgev1connect.KnowledgeServiceDiffProcedure:            r,
		knowledgev1connect.KnowledgeServiceTimelineProcedure:        r,
		knowledgev1connect.KnowledgeServiceWatchProcedure:           r,
		knowledgev1connect.KnowledgeServiceEditFactProcedure:        d,
		knowledgev1connect.KnowledgeServiceSetValidityProcedure:     d,
		knowledgev1connect.KnowledgeServiceRetypeProcedure:          d,
		knowledgev1connect.KnowledgeServiceMergeProcedure:           d,
		knowledgev1connect.KnowledgeServiceUndoMergeProcedure:       d,
		knowledgev1connect.KnowledgeServiceWriteFactsProcedure:      access.SourcesUpload,
	})
}

// Rows to messages and back: entities and facts as argus.knowledge.v1 messages, times as timestamps, review tags
// as the ReviewStatus enum and authors as the AuthorKind enum.

// dateOf writes a timestamp as a day (UTC), empty for nil.
func dateOf(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return t.AsTime().UTC().Format("2006-01-02")
}

// instantOf writes a timestamp as a store instant, empty for nil.
func instantOf(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return bitemporal.Micros(t.AsTime())
}

// pointOf turns a time point into a point of the plane, nil is now.
func pointOf(t *commonv1.TimePoint) bitemporal.Point {
	if t == nil {
		return bitemporal.Point{}
	}
	return bitemporal.Point{ValidAt: instantOf(t.GetValidAt()), TxAt: instantOf(t.GetKnownAt())}
}

// validityOf is the valid interval of a row.
func validityOf(r store.Row) *commonv1.Validity {
	from, to := bitemporal.Stamp(store.Str(r, "valid_from")), bitemporal.Stamp(store.Str(r, "valid_to"))
	if from == nil && to == nil {
		return nil
	}
	return &commonv1.Validity{From: from, To: to}
}

// reviewOf maps a review tag to its enum.
func reviewOf(tag string) commonv1.ReviewStatus {
	return commonv1.ReviewStatus(commonv1.ReviewStatus_value["REVIEW_STATUS_"+tag])
}

// tagFromReview maps the enum back to a tag, empty for unspecified.
func tagFromReview(r commonv1.ReviewStatus) string {
	if r == commonv1.ReviewStatus_REVIEW_STATUS_UNSPECIFIED {
		return ""
	}
	return strings.TrimPrefix(r.String(), "REVIEW_STATUS_")
}

// authorKindOf maps an origin to an author kind.
func authorKindOf(origin string) commonv1.AuthorKind {
	if origin == originSuggested {
		return commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return commonv1.AuthorKind(commonv1.AuthorKind_value["AUTHOR_KIND_"+strings.ToUpper(origin)])
}

// originOf maps an author to the origin and author name written on rows, an agent "pipeline" by default.
func originOf(a *commonv1.Author, def string) (string, string) {
	kind := strings.ToLower(strings.TrimPrefix(a.GetKind().String(), "AUTHOR_KIND_"))
	if a.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_UNSPECIFIED {
		kind = "agent"
	}
	return kind, cmp.Or(a.GetId(), def)
}

// conv turns rows into messages with the review tags and evidence of one request.
type conv struct {
	k    *Knowledge
	tags map[string]string
	sup  map[string]string
}

// newConv loads what conversions need.
func (k *Knowledge) newConv(ctx context.Context) (*conv, error) {
	tags, err := k.review.Tags(ctx)
	if err != nil {
		return nil, err
	}
	links, err := k.Links(ctx, "", "applied")
	if err != nil {
		return nil, err
	}
	sup := map[string]string{}
	for _, l := range links {
		sup[store.Str(l, "a_id")] = store.Str(l, "b_id")
	}
	return &conv{k: k, tags: tags, sup: sup}, nil
}

// entity is an entity row as a message.
func (c *conv) entity(e store.Row) *knowledgev1.Entity {
	if e == nil {
		return nil
	}
	return &knowledgev1.Entity{Id: store.Str(e, "id"), Name: store.Str(e, "name"), ClassIri: store.Str(e, "class_id"),
		Aliases: aliasesOf(e), Validity: validityOf(e), Review: reviewOf(ReviewTag(e, c.tags)),
		Locked: store.Bool(e, "locked"), MergedInto: store.Str(e, "merged_into"),
		RecordedAt: bitemporal.Stamp(store.Str(e, "created_at"))}
}

// fact is a fact row as a message, with its evidence.
func (c *conv) fact(ctx context.Context, a store.Row) (*knowledgev1.Fact, error) {
	evs, err := c.k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	return c.factWith(a, evs), nil
}

// factWith is a fact row as a message with the evidence given.
func (c *conv) factWith(a store.Row, evs []store.Row) *knowledgev1.Fact {
	spans := make([]*commonv1.Span, 0, len(evs))
	for _, e := range evs {
		spans = append(spans, &commonv1.Span{DocId: store.Str(e, "doc_id"), Start: int32(store.Int(e, "start")),
			End: int32(store.Int(e, "end")), Quote: store.Str(e, "quote")})
	}
	origin := store.Str(a, "origin")
	f := &knowledgev1.Fact{Id: store.Str(a, "id"), SubjectId: store.Str(a, "subject_id"),
		PropertyIri: store.Str(a, "property_id"), Object: valueOf(a), Validity: validityOf(a),
		TimeSource: timeSourceOf(a), Review: reviewOf(ReviewTag(a, c.tags)), Status: store.Str(a, "status"),
		Negated: store.Str(a, "assertion_status") == "negated", Locked: store.Bool(a, "locked"),
		RecordedAt: bitemporal.Stamp(store.Str(a, "created_at")), Supersedes: c.sup[store.Str(a, "id")],
		Provenance: &commonv1.Provenance{Author: &commonv1.Author{Kind: authorKindOf(origin), Id: origin},
			Evidence: spans, Confidence: store.Float(a, "confidence"), RunId: store.Str(a, "run_id")}}
	return f
}

// facts converts fact rows.
func (c *conv) facts(ctx context.Context, rows []store.Row) ([]*knowledgev1.Fact, error) {
	out := make([]*knowledgev1.Fact, 0, len(rows))
	for _, r := range rows {
		f, err := c.fact(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// version is a version of a fact as a message: its data at that version, with the version's valid interval and
// the time it was learned as recorded_at, and retracted_at is when the belief ended.
func (c *conv) version(v store.Row) *knowledgev1.Fact {
	a := store.Map(v, "data")
	if a == nil {
		a = store.Row{}
	}
	a = store.Copy(a)
	a["id"] = v["id"]
	a["valid_from"], a["valid_to"] = v["valid_from"], v["valid_to"]
	f := c.factWith(a, nil)
	f.RecordedAt = bitemporal.Stamp(store.Str(v, "tx_from"))
	f.RetractedAt = bitemporal.Stamp(store.Str(v, "tx_to"))
	return f
}

// timeSourceOf says where a fact's valid time came from: stated in the text, the document's date, or none.
func timeSourceOf(a store.Row) string {
	switch {
	case basic.Present(store.Map(a, "features")["temporal"]):
		return "stated"
	case store.Str(a, "valid_from") != "":
		return "document_date"
	}
	return ""
}

// valueOf is the object of a fact: an entity, or the value as read.
func valueOf(a store.Row) *knowledgev1.Value {
	if id := store.Str(a, "object_id"); id != "" {
		return &knowledgev1.Value{V: &knowledgev1.Value_EntityId{EntityId: id}}
	}
	v := a["value"]
	out := &knowledgev1.Value{Raw: rawOf(v)}
	switch x := v.(type) {
	case nil:
		return out
	case bool:
		out.V = &knowledgev1.Value_Boolean{Boolean: x}
	case float64:
		out.V = &knowledgev1.Value_Number{Number: x}
	case int64:
		out.V = &knowledgev1.Value_Number{Number: float64(x)}
	case int:
		out.V = &knowledgev1.Value_Number{Number: float64(x)}
	default:
		out.V = &knowledgev1.Value_Text{Text: out.Raw}
	}
	return out
}

// rawOf writes a value as read.
func rawOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// valueIn reads a message value as what a fact stores: an entity id, or a value.
func valueIn(v *knowledgev1.Value) (string, any, bool) {
	switch x := v.GetV().(type) {
	case *knowledgev1.Value_EntityId:
		return x.EntityId, nil, false
	case *knowledgev1.Value_Text:
		return "", x.Text, true
	case *knowledgev1.Value_Number:
		return "", x.Number, true
	case *knowledgev1.Value_Boolean:
		return "", x.Boolean, true
	case *knowledgev1.Value_Date:
		return "", dateOf(x.Date), true
	}
	if v.GetRaw() != "" {
		return "", v.GetRaw(), true
	}
	return "", nil, false
}

// pageOf reads a page request as an offset and a size (50 by default).
func pageOf(p *commonv1.PageRequest) (int, int) {
	off, _ := strconv.Atoi(p.GetCursor())
	return max(off, 0), basic.LimitOr(int(p.GetSize()), 50)
}

// window cuts one page out of n items and says where the next starts.
func window(n, off, size int) (int, int, *commonv1.PageResponse) {
	lo, hi := min(off, n), min(off+size, n)
	next := ""
	if hi < n {
		next = strconv.Itoa(hi)
	}
	return lo, hi, &commonv1.PageResponse{Next: next, Total: int64(n)}
}

// The argus.knowledge.v1.KnowledgeService handler: each call is bound to its scope (the request's, else the
// call's), read at its time point and answered from the domain. Calls that may reach a model take the request's
// Models.

// Handler serves KnowledgeService over a Knowledge.
type Handler struct {
	K *Knowledge
}

var _ knowledgev1connect.KnowledgeServiceHandler = (*Handler)(nil)

// bind returns the domain for the scope of a request.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Knowledge, error) {
	s, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, err
	}
	return h.K.For(ctx, s)
}

// at binds the domain and looks at a time point.
func (h *Handler) at(ctx context.Context, sc *commonv1.Scope, t *commonv1.TimePoint) (*Knowledge, context.Context,
	error) {
	k, err := h.bind(ctx, sc)
	if err != nil {
		return nil, ctx, err
	}
	return k, store.WithView(ctx, pointOf(t)), nil
}

// WriteFacts resolves the entities, writes the facts and runs the passes after population.
func (h *Handler) WriteFacts(ctx context.Context, r *connect.Request[knowledgev1.WriteFactsRequest]) (
	*connect.Response[knowledgev1.WriteFactsResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.writeFacts(ctx, r.Msg))
}

// writeFacts carries out WriteFacts.
func (k *Knowledge) writeFacts(ctx context.Context, m *knowledgev1.WriteFactsRequest) (
	*knowledgev1.WriteFactsResponse, error) {
	origin, author := originOf(m.GetAuthor(), "pipeline")
	origin = access.HandOf(ctx, origin)
	out := &knowledgev1.WriteFactsResponse{}
	ids := map[string]string{}
	for _, e := range m.GetEntities() {
		id, _, err := k.ResolveEntity(ctx, NewEntity{ID: e.GetId(), ClassID: e.GetClassIri(), Name: e.GetName(),
			Aliases: e.GetAliases(), Origin: origin, Author: author, ValidFrom: dateOf(e.GetValidity().GetFrom()),
			ValidTo: dateOf(e.GetValidity().GetTo())})
		if err != nil {
			return nil, err
		}
		if e.GetId() != "" {
			ids[e.GetId()] = id
		}
		out.EntityIds = append(out.EntityIds, id)
	}
	stats := WriteStats{}
	for _, f := range m.GetFacts() {
		id, err := k.WriteFact(ctx, factIn(f, ids, origin, cmp.Or(f.GetProvenance().GetRunId(),
			m.GetRunId())), stats)
		if err != nil {
			return nil, err
		}
		out.FactIds = append(out.FactIds, id)
	}
	res, err := k.AfterPopulation(ctx, m.GetModels())
	if err != nil {
		return nil, err
	}
	out.MergedDuplicates = int32(res["resolution"]["merged"])
	out.Contradictions = int32(res["contradiction"]["retired"] + res["contradiction"]["asked"])
	return out, nil
}

// factIn reads a fact message as a fact to write, its entities mapped to the resolved ids.
func factIn(f *knowledgev1.Fact, ids map[string]string, origin, runID string) FactIn {
	pick := func(id string) string { return cmp.Or(ids[id], id) }
	obj, val, _ := valueIn(f.GetObject())
	st := "asserted"
	if f.GetNegated() {
		st = "negated"
	}
	in := FactIn{SubjectID: pick(f.GetSubjectId()), PropertyID: f.GetPropertyIri(), ObjectID: pick(obj),
		Value: val, AssertionStatus: st, ValidFrom: dateOf(f.GetValidity().GetFrom()),
		ValidTo: dateOf(f.GetValidity().GetTo()), Confidence: f.GetProvenance().GetConfidence(),
		Status: f.GetStatus(), Origin: origin, Locked: f.GetLocked(), RunID: runID, Features: map[string]any{}}
	if obj == "" {
		in.ObjectID = ""
	}
	for _, s := range f.GetProvenance().GetEvidence() {
		in.Evidence = append(in.Evidence, Span{DocID: s.GetDocId(), Start: int(s.GetStart()), End: int(s.GetEnd()),
			Quote: s.GetQuote()})
	}
	return in
}

// GetEntity returns an entity with its facts, the facts pointing at it and its summary.
func (h *Handler) GetEntity(ctx context.Context, r *connect.Request[knowledgev1.GetEntityRequest]) (
	*connect.Response[knowledgev1.EntityView], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.entityView(ctx, r.Msg.GetId()))
}

// entityView carries out GetEntity.
func (k *Knowledge) entityView(ctx context.Context, id string) (*knowledgev1.EntityView, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(id)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	eid := store.Str(e, "id")
	out := &knowledgev1.EntityView{Entity: c.entity(e)}
	if out.Facts, err = k.liveFacts(ctx, c, expr.Eq("subject_id", eid)); err != nil {
		return nil, err
	}
	if out.Incoming, err = k.liveFacts(ctx, c, expr.Eq("object_id", eid)); err != nil {
		return nil, err
	}
	s, err := k.NewSummaries(ctx, nil).Get(ctx, eid)
	if err != nil {
		return nil, err
	}
	out.Summary = store.Str(s, "text")
	return out, nil
}

// liveFacts reads the live facts matching a filter, true at the viewed valid time.
func (k *Knowledge) liveFacts(ctx context.Context, c *conv, where expr.Expr) ([]*knowledgev1.Fact, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(where, expr.In("status", LiveFactStates...)))
	if err != nil {
		return nil, err
	}
	return c.facts(ctx, holding(ctx, rows))
}

// holding keeps the rows true at the viewed valid time. All of them when none is viewed.
func holding(ctx context.Context, rows []store.Row) []store.Row {
	v := store.ViewOf(ctx)
	if v == nil || v.ValidAt == "" {
		return rows
	}
	out := rows[:0:0]
	for _, r := range rows {
		if store.Holds(ctx, r, "") {
			out = append(out, r)
		}
	}
	return out
}

// ListEntities lists the active entities of a class (and its subclasses) whose name or alias contains the query,
// by name.
func (h *Handler) ListEntities(ctx context.Context, r *connect.Request[knowledgev1.ListEntitiesRequest]) (
	*connect.Response[knowledgev1.ListEntitiesResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.listEntities(ctx, r.Msg))
}

// listEntities carries out ListEntities.
func (k *Knowledge) listEntities(ctx context.Context, m *knowledgev1.ListEntitiesRequest) (
	*knowledgev1.ListEntitiesResponse, error) {
	rows, err := k.rows(ctx, Entities, expr.Ne("status", "merged"))
	if err != nil {
		return nil, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	var classes map[string]bool
	if m.GetClassIri() != "" {
		classes = map[string]bool{m.GetClassIri(): true}
		for _, d := range o.Descendants(m.GetClassIri()) {
			classes[d] = true
		}
	}
	q := strings.ToLower(strings.TrimSpace(m.GetQuery()))
	var keep []store.Row
	for _, e := range rows {
		if (classes == nil || classes[store.Str(e, "class_id")]) && matchesName(e, q) {
			keep = append(keep, e)
		}
	}
	sort.SliceStable(keep, func(i, j int) bool {
		return strings.ToLower(store.Str(keep[i], "name")) < strings.ToLower(store.Str(keep[j], "name"))
	})
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	off, size := pageOf(m.GetPage())
	lo, hi, page := window(len(keep), off, size)
	out := &knowledgev1.ListEntitiesResponse{Page: page}
	for _, e := range keep[lo:hi] {
		out.Entities = append(out.Entities, c.entity(e))
	}
	return out, nil
}

// matchesName tells whether an entity's name or an alias contains a lower-cased query.
func matchesName(e store.Row, q string) bool {
	if q == "" {
		return true
	}
	for _, n := range namesOf(e) {
		if strings.Contains(strings.ToLower(n), q) {
			return true
		}
	}
	return false
}

// ListFacts lists live facts by subject, property and review tag. Asking for REJECTED lists the rejected ones.
func (h *Handler) ListFacts(ctx context.Context, r *connect.Request[knowledgev1.ListFactsRequest]) (
	*connect.Response[knowledgev1.ListFactsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	w := []expr.Expr{}
	if s := r.Msg.GetSubjectId(); s != "" {
		w = append(w, expr.Eq("subject_id", s))
	}
	if p := r.Msg.GetPropertyIri(); p != "" {
		w = append(w, expr.Eq("property_id", p))
	}
	tag := tagFromReview(r.Msg.GetReview())
	if tag != "REJECTED" {
		w = append(w, expr.In("status", LiveFactStates...))
	}
	return rpc.Reply(k.pageFacts(ctx, expr.And(w...), tag, r.Msg.GetPage()))
}

// pageFacts reads one page of the facts matching a filter and, when given, a review tag.
func (k *Knowledge) pageFacts(ctx context.Context, where expr.Expr, tag string, p *commonv1.PageRequest) (
	*knowledgev1.ListFactsResponse, error) {
	rows, err := k.rows(ctx, Assertions, where)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	var keep []store.Row
	for _, a := range holding(ctx, rows) {
		if tag == "" || ReviewTag(a, c.tags) == tag {
			keep = append(keep, a)
		}
	}
	off, size := pageOf(p)
	lo, hi, page := window(len(keep), off, size)
	facts, err := c.facts(ctx, keep[lo:hi])
	if err != nil {
		return nil, err
	}
	return &knowledgev1.ListFactsResponse{Facts: facts, Page: page}, nil
}

// FactHistory returns every version of a fact, oldest belief first.
func (h *Handler) FactHistory(ctx context.Context, r *connect.Request[knowledgev1.FactHistoryRequest]) (
	*connect.Response[knowledgev1.FactHistoryResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	vs, err := k.st.VersionsOf(ctx, Assertions.Name, r.Msg.GetFactId())
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, fault.Missing(r.Msg.GetFactId())
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.FactHistoryResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, c.version(v))
	}
	return connect.NewResponse(out), nil
}

// EditFact corrects a fact's object on a person's word and returns the fact that replaces it.
func (h *Handler) EditFact(ctx context.Context, r *connect.Request[knowledgev1.EditFactRequest]) (
	*connect.Response[knowledgev1.Fact], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	obj, val, has := valueIn(r.Msg.GetObject())
	_, who := originOf(r.Msg.GetAuthor(), "human")
	id, err := k.EditFact(ctx, r.Msg.GetFactId(), FactEdit{ObjectID: obj, Value: val, HasValue: has}, who,
		r.Msg.GetReason())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.factByID(ctx, id))
}

// factByID reads one fact as a message.
func (k *Knowledge) factByID(ctx context.Context, id string) (*knowledgev1.Fact, error) {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fault.Missing(id)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return c.fact(ctx, a)
}

// SetValidity sets when a fact held, on a person's word.
func (h *Handler) SetValidity(ctx context.Context, r *connect.Request[knowledgev1.SetValidityRequest]) (
	*connect.Response[knowledgev1.Fact], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	v := r.Msg.GetValidity()
	if _, err := k.SetValidity(ctx, r.Msg.GetFactId(), dateOf(v.GetFrom()), dateOf(v.GetTo()), who,
		""); err != nil {
		return nil, err
	}
	return rpc.Reply(k.factByID(ctx, r.Msg.GetFactId()))
}

// Retype moves an entity to another class on a person's word.
func (h *Handler) Retype(ctx context.Context, r *connect.Request[knowledgev1.RetypeRequest]) (
	*connect.Response[knowledgev1.Entity], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	e, err := k.Retype(ctx, r.Msg.GetEntityId(), r.Msg.GetClassIri(), who)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(c.entity(e)), nil
}

// Neighbours returns the entities around one and the live facts between them.
func (h *Handler) Neighbours(ctx context.Context, r *connect.Request[knowledgev1.NeighboursRequest]) (
	*connect.Response[knowledgev1.NeighboursResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	ents, edges, err := k.Neighbours(ctx, r.Msg.GetEntityId(), int(r.Msg.GetDepth()), int(r.Msg.GetLimit()))
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.NeighboursResponse{Edges: edgesOf(edges)}
	for _, e := range ents {
		out.Entities = append(out.Entities, c.entity(e))
	}
	return connect.NewResponse(out), nil
}

// edgesOf converts edges to messages.
func edgesOf(es []Edge) []*knowledgev1.Edge {
	out := make([]*knowledgev1.Edge, 0, len(es))
	for _, e := range es {
		out = append(out, &knowledgev1.Edge{From: e.From, To: e.To, PropertyIri: e.PropertyID, FactId: e.FactID,
			AssertionStatus: e.Status})
	}
	return out
}

// Paths returns the shortest chains of live facts between two entities.
func (h *Handler) Paths(ctx context.Context, r *connect.Request[knowledgev1.PathsRequest]) (
	*connect.Response[knowledgev1.PathsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	ps, err := k.Paths(ctx, r.Msg.GetFrom(), r.Msg.GetTo(), int(r.Msg.GetMaxLength()), 0)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.PathsResponse{}
	for _, p := range ps {
		out.Paths = append(out.Paths, &knowledgev1.PathsResponse_P{Edges: edgesOf(p)})
	}
	return connect.NewResponse(out), nil
}

// KnowledgeService calls for resolution, the knowledge passes and time: merge candidates and merges,
// contradictions, near-duplicate facts, summaries, snapshots, diffs, timelines and the stream of ABox changes.

// watchPoll is how often Watch looks for new changes.
var watchPoll = 500 * time.Millisecond

// MergeCandidates scores the pairs of entities that may be the same, best first. Resolution reads no model.
// models are accepted for the request's shape.
func (h *Handler) MergeCandidates(ctx context.Context, r *connect.Request[knowledgev1.MergeCandidatesRequest]) (
	*connect.Response[knowledgev1.MergeCandidatesResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	res, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	cands, err := res.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	limit := basic.LimitOr(int(r.Msg.GetLimit()), 50)
	out := &knowledgev1.MergeCandidatesResponse{}
	for _, c := range cands {
		if len(out.Candidates) >= limit {
			break
		}
		if res.Decision(c) == "skip" {
			continue
		}
		reasons := append([]string{}, c.NameReason)
		reasons = append(reasons, c.Vetoes...)
		out.Candidates = append(out.Candidates, &knowledgev1.MergeCandidate{A: c.A, B: c.B, Score: c.Score,
			Reasons: reasons})
	}
	return connect.NewResponse(out), nil
}

// Merge merges entities into a survivor on a person's word. merge_id lists the merges made, comma-separated.
func (h *Handler) Merge(ctx context.Context, r *connect.Request[knowledgev1.MergeRequest]) (
	*connect.Response[knowledgev1.MergeResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	res, err := k.MergeByPerson(ctx, r.Msg.GetSurvivor(), r.Msg.GetMerged(), who)
	if err != nil {
		return nil, err
	}
	if _, err := k.RevalidatePart(ctx, Part{Entities: []string{store.Str(res.Survivor, "id")}}); err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&knowledgev1.MergeResponse{MergeId: strings.Join(res.MergeIDs, ","),
		Survivor: c.entity(res.Survivor), FactsMoved: int32(res.FactsMoved)}), nil
}

// UndoMerge takes a merge back. The survivor returned is the entity that came back.
func (h *Handler) UndoMerge(ctx context.Context, r *connect.Request[knowledgev1.UndoMergeRequest]) (
	*connect.Response[knowledgev1.MergeResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	src, dst, err := k.UndoMerge(ctx, r.Msg.GetMergeId(), who)
	if err != nil {
		return nil, err
	}
	if _, err := k.RevalidatePart(ctx, Part{Entities: []string{src, dst}}); err != nil {
		return nil, err
	}
	m, err := k.get(ctx, EntityMerges, r.Msg.GetMergeId())
	if err != nil {
		return nil, err
	}
	e, err := k.get(ctx, Entities, src)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	mv := store.Map(m, "moved")
	return connect.NewResponse(&knowledgev1.MergeResponse{MergeId: r.Msg.GetMergeId(), Survivor: c.entity(e),
		FactsMoved: int32(len(store.List(mv, "subjects")) + len(store.List(mv, "objects")))}), nil
}

// Contradictions runs the contradiction pass (in its mode, with the request's models) and lists the
// contradictions: the retirements it applied, then the ones waiting for a person.
func (h *Handler) Contradictions(ctx context.Context, r *connect.Request[knowledgev1.ContradictionsRequest]) (
	*connect.Response[knowledgev1.ContradictionsResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if k.modesFor(ctx).Contradiction != "off" {
		if _, err := k.Contradictions(ctx, r.Msg.GetModels()); err != nil {
			return nil, err
		}
	}
	return rpc.Reply(k.listContradictions(ctx, r.Msg.GetPage()))
}

// contradiction is one contradiction to list.
type contradiction struct {
	id, a, b, kind, resolution string
}

// listContradictions lists the links and open items as one page.
func (k *Knowledge) listContradictions(ctx context.Context, p *commonv1.PageRequest) (
	*knowledgev1.ContradictionsResponse, error) {
	links, err := k.Links(ctx, "", "")
	if err != nil {
		return nil, err
	}
	var all []contradiction
	for _, l := range links {
		all = append(all, contradiction{id: store.Str(l, "id"), a: store.Str(l, "a_id"), b: store.Str(l, "b_id"),
			kind: store.Str(l, "reason"), resolution: store.Str(l, "status")})
	}
	items, err := k.review.Items(ctx, "contradiction")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		pair := store.Strings(it.Payload, "pair")
		if it.Status != "open" || len(pair) != 2 {
			continue
		}
		reason, _ := it.Payload["reason"].(string)
		all = append(all, contradiction{id: it.ID, a: pair[0], b: pair[1], kind: reason, resolution: "open"})
	}
	off, size := pageOf(p)
	lo, hi, page := window(len(all), off, size)
	out := &knowledgev1.ContradictionsResponse{Page: page}
	for _, x := range all[lo:hi] {
		a, err := k.factByID(ctx, x.a)
		if err != nil {
			return nil, err
		}
		b, err := k.factByID(ctx, x.b)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, &knowledgev1.Contradiction{Id: x.id, A: a, B: b, Kind: x.kind,
			Resolution: x.resolution})
	}
	return out, nil
}

// Duplicates lists the groups of near-duplicate facts, survivor first. The pass reads no model, models are
// accepted for the request's shape. Every group's score is 1: its facts have the same or a near-identical value.
func (h *Handler) Duplicates(ctx context.Context, r *connect.Request[knowledgev1.DuplicatesRequest]) (
	*connect.Response[knowledgev1.DuplicatesResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	groups, err := k.FindDuplicates(ctx, nil)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	limit := basic.LimitOr(int(r.Msg.GetLimit()), 100)
	out := &knowledgev1.DuplicatesResponse{}
	for _, g := range groups[:min(limit, len(groups))] {
		fs, err := c.facts(ctx, g)
		if err != nil {
			return nil, err
		}
		out.Groups = append(out.Groups, &knowledgev1.DuplicatesResponse_Group{Facts: fs, Score: 1})
	}
	return connect.NewResponse(out), nil
}

// Summary returns an entity's current summary, written (in the summaries mode, with the request's models) when
// asked to refresh or when there is none yet.
func (h *Handler) Summary(ctx context.Context, r *connect.Request[knowledgev1.SummaryRequest]) (
	*connect.Response[knowledgev1.SummaryResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.summary(ctx, r.Msg.GetEntityId(), r.Msg.GetRefresh(), r.Msg.GetModels()))
}

// summary carries out Summary.
func (k *Knowledge) summary(ctx context.Context, eid string, refresh bool, models *commonv1.Models) (
	*knowledgev1.SummaryResponse, error) {
	e, err := k.Entity(ctx, eid)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(eid)
	}
	s := k.NewSummaries(ctx, models)
	row, err := s.Get(ctx, store.Str(e, "id"))
	if err != nil {
		return nil, err
	}
	if refresh || row == nil {
		if _, err := s.Refresh(ctx, []string{store.Str(e, "id")}, refresh); err != nil {
			return nil, err
		}
		if row, err = s.Get(ctx, store.Str(e, "id")); err != nil {
			return nil, err
		}
	}
	out := &knowledgev1.SummaryResponse{Text: store.Str(row, "text"),
		At: bitemporal.Stamp(store.Str(row, "created_at"))}
	for _, sn := range store.List(row, "sentences") {
		m, _ := sn.(map[string]any)
		out.FactIds = append(out.FactIds, store.Strings(m, "fact_ids")...)
	}
	return out, nil
}

// Snapshot lists the live facts believed at a point and true at its valid time.
func (h *Handler) Snapshot(ctx context.Context, r *connect.Request[knowledgev1.SnapshotRequest]) (
	*connect.Response[knowledgev1.ListFactsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.pageFacts(ctx, expr.In("status", LiveFactStates...), "", r.Msg.GetPage()))
}

// Diff compares the facts at two points: added, removed and changed.
func (h *Handler) Diff(ctx context.Context, r *connect.Request[knowledgev1.DiffRequest]) (
	*connect.Response[knowledgev1.DiffResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	d, err := k.st.DiffPoints(ctx, Assertions.Name, pointOf(r.Msg.GetFrom()), pointOf(r.Msg.GetTo()), true)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	conv := func(vs []store.Row) []*knowledgev1.Fact {
		out := make([]*knowledgev1.Fact, 0, len(vs))
		for _, v := range vs {
			out = append(out, c.version(v))
		}
		return out
	}
	return connect.NewResponse(&knowledgev1.DiffResponse{Added: conv(d.Added), Removed: conv(d.Removed),
		Changed: conv(d.Changed)}), nil
}

// Timeline returns how the facts about an entity changed, one band per property.
func (h *Handler) Timeline(ctx context.Context, r *connect.Request[knowledgev1.TimelineRequest]) (
	*connect.Response[knowledgev1.TimelineResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	e, bands, err := k.Timeline(ctx, r.Msg.GetEntityId())
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.TimelineResponse{Entity: c.entity(e)}
	for _, b := range bands {
		band := &knowledgev1.TimelineResponse_Band{PropertyIri: b.PropertyID}
		for _, v := range b.Versions {
			band.Versions = append(band.Versions, c.version(v))
		}
		out.Bands = append(out.Bands, band)
	}
	return connect.NewResponse(out), nil
}

// Watch streams the ABox log after a sequence number, then every change as it is made, until the call ends.
// Each event carries the op as its kind and the fact or entity it touched as it is now.
func (h *Handler) Watch(ctx context.Context, r *connect.Request[knowledgev1.WatchRequest],
	st *connect.ServerStream[knowledgev1.FactEvent]) error {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return err
	}
	after, log := r.Msg.GetAfterSeq(), &store.Patience{}
	for {
		evs, err := k.Changes(ctx, log, after, 500)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if err := st.Send(ev); err != nil {
				return err
			}
			after = ev.GetSeq()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(watchPoll):
		}
	}
}

// Changes reads at most limit ABox changes after a sequence number as events. It reads them once the writes under way
// have ended, so that no change with a lower number appears after them, and waits only when there is something to read.
// When log runs out of patience there are none, and the next call has them.
func (k *Knowledge) Changes(ctx context.Context, log *store.Patience, after int64, limit int) (
	[]*knowledgev1.FactEvent, error) {
	rows, err := k.logged(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ok, err := log.Settled(ctx, k.st, func(ctx context.Context) error {
		rows, err = k.logged(ctx, after, limit)
		return err
	})
	if err != nil || !ok {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*knowledgev1.FactEvent, 0, len(rows))
	for _, r := range rows {
		op := store.Map(r, "op")
		ev := &knowledgev1.FactEvent{Seq: store.Int(r, "seq"), Kind: store.Str(op, "op")}
		if err := k.touched(ctx, c, ev, op); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// logged reads at most limit rows of the ABox log after a sequence number.
func (k *Knowledge) logged(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	return k.st.Rows(ctx, Oplog, store.Query{Where: expr.Gt("seq", after),
		Order: []expr.Order{expr.Asc("seq")}, Limit: limit})
}

// touched fills an event with the fact or entity its op names.
func (k *Knowledge) touched(ctx context.Context, c *conv, ev *knowledgev1.FactEvent, op map[string]any) error {
	ids := []string{store.Str(op, "id"), store.Str(op, "target"), store.Str(op, "source")}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if a, err := k.get(ctx, Assertions, id); err != nil || a != nil {
			if a != nil {
				ev.Fact, err = c.fact(ctx, a)
			}
			return err
		}
		if e, err := k.get(ctx, Entities, id); err != nil || e != nil {
			ev.Entity = c.entity(e)
			return err
		}
	}
	return nil
}

// In-memory implementations of the ports: an ontology built in code, a review store and a document source. Tests
// use them, and so does a process that runs knowledge without the registry, review or ingest domains.

// MemOntology is an ontology held in memory.
type MemOntology struct {
	mu      sync.RWMutex
	classes map[string]Class
	props   map[string]Property
	order   []string
	version string
}

// NewMemOntology makes an empty ontology at version 0.0.1.
func NewMemOntology() *MemOntology {
	return &MemOntology{classes: map[string]Class{}, props: map[string]Property{}, version: "0.0.1"}
}

// AddClass adds or replaces a class.
func (m *MemOntology) AddClass(c Class) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.Status == "" {
		c.Status = "accepted"
	}
	m.classes[c.ID] = c
	return m
}

// AddProperty adds or replaces a property, cardinality defaults to many.
func (m *MemOntology) AddProperty(p Property) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.Cardinality == "" {
		p.Cardinality = "many"
	}
	if p.Status == "" {
		p.Status = "accepted"
	}
	if _, ok := m.props[p.ID]; !ok {
		m.order = append(m.order, p.ID)
	}
	m.props[p.ID] = p
	return m
}

// SetKey declares the identifying property of a class.
func (m *MemOntology) SetKey(class, property string) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.classes[class]
	c.Key = property
	m.classes[class] = c
	return m
}

// Ontology returns the ontology itself (it does not change with the point of view).
func (m *MemOntology) Ontology(context.Context) (Ontology, error) {
	return m, nil
}

// Class looks up a class.
func (m *MemOntology) Class(id string) (Class, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.classes[id]
	return c, ok
}

// Property looks up a property.
func (m *MemOntology) Property(id string) (Property, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.props[id]
	return p, ok
}

// Classes lists the ids of the classes in order.
func (m *MemOntology) Classes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.classes))
}

// Properties lists the properties in the order they were added.
func (m *MemOntology) Properties() []Property {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Property, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.props[id])
	}
	return out
}

// Ancestors lists the parents of a class, nearest first.
func (m *MemOntology) Ancestors(id string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	seen := map[string]bool{id: true}
	cur, ok := m.classes[id]
	for ok && cur.Parent != "" && !seen[cur.Parent] {
		out = append(out, cur.Parent)
		seen[cur.Parent] = true
		cur, ok = m.classes[cur.Parent]
	}
	return out
}

// Descendants lists every class below one, among the accepted classes.
func (m *MemOntology) Descendants(id string) []string {
	m.mu.RLock()
	ids := slices.Sorted(maps.Keys(m.classes))
	classes := maps.Clone(m.classes)
	m.mu.RUnlock()
	var out []string
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range ids {
			if classes[c].Parent == cur && classes[c].Status != "deprecated" && !slices.Contains(out, c) {
				out = append(out, c)
				stack = append(stack, c)
			}
		}
	}
	return out
}

// IsA tells whether a class is the ancestor or one of its descendants.
func (m *MemOntology) IsA(class, ancestor string) bool {
	return class != "" && ancestor != "" && (class == ancestor || slices.Contains(m.Ancestors(class), ancestor))
}

// Version is the ontology version.
func (m *MemOntology) Version() string {
	return m.version
}

// MemReview keeps review items, tags and rules in memory.
type MemReview struct {
	mu    sync.Mutex
	items []Item
	tags  map[string]string
	rules []memRule
}

type memRule struct {
	Rule
	active bool
}

// NewMemReview makes an empty review store.
func NewMemReview() *MemReview {
	return &MemReview{tags: map[string]string{}}
}

// AddItem stores an item as open.
func (m *MemReview) AddItem(_ context.Context, it Item) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it.ID == "" {
		it.ID = textutil.NewID("rev")
	}
	if it.Status == "" {
		it.Status = "open"
	}
	m.items = append(m.items, it)
	return it.ID, nil
}

// Items lists the items of a kind (every kind when empty), oldest first.
func (m *MemReview) Items(_ context.Context, kind string) ([]Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Item
	for _, it := range m.items {
		if kind == "" || it.Kind == kind {
			out = append(out, it)
		}
	}
	return out, nil
}

// SupersedeOpen marks the open items about a target as superseded.
func (m *MemReview) SupersedeOpen(_ context.Context, targetID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].TargetID == targetID && m.items[i].Status == "open" {
			m.items[i].Status = "superseded"
		}
	}
	return nil
}

// Tags returns the review tag of every tagged target.
func (m *MemReview) Tags(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.tags), nil
}

// SetTag tags a target.
func (m *MemReview) SetTag(_ context.Context, _, targetID, tag, _ string) error {
	if !slices.Contains(Tags, tag) {
		return fmt.Errorf("unknown review tag %q", tag)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[targetID] = tag
	return nil
}

// AddRule adds an active rule unless the same one is active already.
func (m *MemReview) AddRule(_ context.Context, kind string, payload map[string]any, _, _ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm, _ := store.Normalize(payload).(map[string]any)
	for _, r := range m.rules {
		if r.active && r.Kind == kind && reflect.DeepEqual(r.Payload, norm) {
			return r.ID, nil
		}
	}
	r := memRule{Rule: Rule{ID: textutil.NewID("rul"), Kind: kind, Payload: norm}, active: true}
	m.rules = append(m.rules, r)
	return r.ID, nil
}

// ActiveRules lists the active rules of a kind, oldest first.
func (m *MemReview) ActiveRules(_ context.Context, kind string) ([]Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Rule
	for _, r := range m.rules {
		if r.active && (kind == "" || r.Kind == kind) {
			out = append(out, r.Rule)
		}
	}
	return out, nil
}

// DeactivateRule turns a rule off.
func (m *MemReview) DeactivateRule(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rules {
		if m.rules[i].ID == id {
			m.rules[i].active = false
		}
	}
	return nil
}

// PurgeQuotes drops the examples with a quote of purged documents and takes their words out of the items.
func (m *MemReview) PurgeQuotes(_ context.Context, docIDs, facts, quotes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = slices.DeleteFunc(m.rules, func(r memRule) bool {
		return r.Kind == "fact_example" && slices.Contains(quotes, store.Str(r.Payload, "quote"))
	})
	for i, it := range m.items {
		if slices.Contains(docIDs, store.Str(it.Payload, "doc_id")) || RaisedBy(it.Payload, facts) {
			m.items[i].Payload = Unquoted(it.Payload)
		}
	}
	return nil
}

// MemDocs is a document source held in memory.
type MemDocs struct {
	mu   sync.RWMutex
	docs map[string]Document
}

// NewMemDocs makes an empty document source.
func NewMemDocs() *MemDocs {
	return &MemDocs{docs: map[string]Document{}}
}

// Put adds or replaces a document.
func (m *MemDocs) Put(d Document) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docs[d.ID] = d
}

// Documents returns the known documents among ids.
func (m *MemDocs) Documents(_ context.Context, ids []string) (map[string]Document, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]Document{}
	for _, id := range ids {
		if d, ok := m.docs[id]; ok {
			out[id] = d
		}
	}
	return out, nil
}

// The seams to the other domains. Knowledge reads the ontology from the registry, writes review items, tags and
// rules through the review domain and reads document titles and dates from ingest. Each is a small interface, the
// in-memory implementations in knowledge.go serve tests and a process that runs without those domains.

// Class is one class of the ontology.
type Class struct {
	ID         string
	Label      string
	Definition string
	Aliases    []string
	Parent     string
	Key        string
	Status     string
	Origin     string
	Locked     bool
	MergedInto string
}

// Property is one property of the ontology.
type Property struct {
	ID          string
	Label       string
	Definition  string
	Aliases     []string
	Kind        string
	Domain      string
	Range       string
	Cardinality string
	EnumValues  []string
	Status      string
	Origin      string
	Locked      bool
	MergedInto  string
}

// Ontology answers class and property lookups and subsumption, as of the context's point of view.
type Ontology interface {
	Class(id string) (Class, bool)
	Property(id string) (Property, bool)
	Classes() []string
	Properties() []Property
	IsA(class, ancestor string) bool
	Ancestors(class string) []string
	Descendants(class string) []string
	Version() string
}

// Registry gives the ontology as of the context's view (the registry domain implements it).
type Registry interface {
	Ontology(ctx context.Context) (Ontology, error)
}

// Item is one review item.
type Item struct {
	ID         string
	Kind       string
	TargetID   string
	Payload    map[string]any
	Status     string
	Priority   float64
	Confidence float64
}

// Rule is one active review rule (cannot_link, must_link, not_contradiction, block_fact, ...).
type Rule struct {
	ID      string
	Kind    string
	Payload map[string]any
}

// Review is what knowledge writes and reads in the review domain.
type Review interface {
	AddItem(ctx context.Context, it Item) (string, error)
	Items(ctx context.Context, kind string) ([]Item, error)
	SupersedeOpen(ctx context.Context, targetID string) error
	Tags(ctx context.Context) (map[string]string, error)
	SetTag(ctx context.Context, kind, targetID, tag, by string) error
	AddRule(ctx context.Context, kind string, payload map[string]any, by, source string) (string, error)
	ActiveRules(ctx context.Context, kind string) ([]Rule, error)
	DeactivateRule(ctx context.Context, id string) error
	// PurgeQuotes erases what items, suggestions and examples quote from documents that were purged, and the wording in
	// questions that a fact read from them raised.
	PurgeQuotes(ctx context.Context, docIDs, facts, quotes []string) error
}

// Document is what knowledge needs of a source document.
type Document = documents.Document

// Docs reads documents by id. The scope and the point in time are the context's, and ids that do not exist are left
// out.
type Docs interface {
	Documents(ctx context.Context, ids []string) (map[string]Document, error)
}

// The tables of the knowledge schema, as the store reads, versions and snapshots them. Entities and assertions are
// world kinds, so a read at a valid time hides what did not hold then.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, tables...)
}

// Entities are the things the knowledge base knows about.
var Entities = &store.Table{Name: "entities", World: true, IDPrefix: "ent",
	Defaults: store.Row{"status": "active", "locked": false}, Index: []string{"norm", "class_id"}, Columns: store.Cols(
		"id", store.Text, "class_id", store.Text, "name", store.Text, "norm", store.Text, "aliases", store.JSON,
		"status", store.Text, "merged_into", store.Text, "origin", store.Text, "locked", store.Boolean,
		"ontology_version", store.Text, "created_at", store.Stamp, "valid_from", store.Moment,
		"valid_to", store.Moment)}

// Mentions are the places in a document where an entity is named.
var Mentions = &store.Table{Name: "mentions", IDPrefix: "men", ValidOf: docValid,
	Index: []string{"entity_id", "doc_id"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "start", store.Integer, "end", store.Integer, "text", store.Text,
		"entity_id", store.Text, "class_id", store.Text)}

// Assertions are the facts: a subject, a property and an object entity or a value, on both time axes.
var Assertions = &store.Table{Name: "assertions", World: true, IDPrefix: "ass", SnapshotFix: liveAtTheTime,
	Defaults: store.Row{"assertion_status": "asserted", "locked": false},
	Index:    []string{"subject_id", "object_id"}, Past: []string{"subject_id", "object_id"},
	Columns: store.Cols(
		"id", store.Text, "subject_id", store.Text, "property_id", store.Text, "object_id", store.Text,
		"value", store.JSON, "value_norm", store.Text, "assertion_status", store.Text, "confidence", store.Real,
		"status", store.Text, "speaker", store.Text, "valid_from", store.Moment, "valid_to", store.Moment,
		"ontology_version", store.Text, "origin", store.Text, "locked", store.Boolean, "features", store.JSON,
		"run_id", store.Text, "created_at", store.Stamp, "merged_into", store.Text)}

// Evidence is the exact text a fact or entity was read from.
var Evidence = &store.Table{Name: "evidence", IDPrefix: "evi", ValidOf: docValid,
	Index: []string{"target_id", "doc_id"}, Past: []string{"target_id"}, Columns: store.Cols(
		"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "doc_id", store.Text,
		"revision", store.Integer, "start", store.Integer, "end", store.Integer, "quote", store.Text,
		"speaker", store.Text, "context", store.Text, "says_from", store.Text, "says_to", store.Text,
		"dated", store.Boolean)}

// EntityMerges records every merge and exactly which rows it re-pointed, so it can be undone.
var EntityMerges = &store.Table{Name: "entity_merges", IDPrefix: "ent", Columns: store.Cols(
	"id", store.Text, "source_id", store.Text, "target_id", store.Text, "score", store.Real, "evidence", store.JSON,
	"moved", store.JSON, "status", store.Text, "author_kind", store.Text, "author", store.Text,
	"undone_by", store.Text, "undone_at", store.Stamp, "created_at", store.Stamp)}

// FactLinks records which fact ended another one and why.
var FactLinks = &store.Table{Name: "fact_links", IDPrefix: "fac", Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "a_id", store.Text, "b_id", store.Text, "reason", store.Text,
	"detail", store.Text, "confidence", store.Real, "ended_at", store.Moment, "status", store.Text,
	"author_kind", store.Text, "author", store.Text, "undone_by", store.Text, "undone_at", store.Stamp,
	"created_at", store.Stamp)}

// EntitySummaries are the quote-backed summaries, every version kept.
var EntitySummaries = &store.Table{Name: "entity_summaries", IDPrefix: "ent",
	Defaults: store.Row{"stale": false, "locked": false, "dropped": 0}, Index: []string{"entity_id"},
	Columns: store.Cols(
		"id", store.Text, "entity_id", store.Text, "version", store.Integer, "current", store.Boolean,
		"text", store.Text, "sentences", store.JSON, "proof_count", store.Integer, "fact_count", store.Integer,
		"source_hash", store.Text, "stale", store.Boolean, "locked", store.Boolean, "origin", store.Text,
		"author", store.Text, "dropped", store.Integer, "created_at", store.Stamp)}

// Oplog is the append-only ABox log: every change to entities and facts, in order.
var Oplog = &store.Table{Name: "oplog", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "changeset_id", store.Text, "op", store.JSON, "inverse", store.JSON,
	"author_kind", store.Text, "author", store.Text, "version", store.Text, "created_at", store.Stamp)}

// factFolds records what each fold of duplicate facts did, in order, so it can be taken apart.
var factFolds = &store.Table{Name: "fact_folds", Key: "seq", Serial: true, Unversioned: true,
	Index: []string{"survivor_id"}, Columns: store.Cols(
		"seq", store.Integer, "survivor_id", store.Text, "undo", store.JSON, "created_at", store.Stamp)}

// tables lists every table of the schema.
var tables = []*store.Table{Entities, Mentions, Assertions, Evidence, EntityMerges, FactLinks, EntitySummaries,
	factFolds, Oplog}

// liveAtTheTime shows a fact that was later superseded as live at a moment it held.
func liveAtTheTime(r store.Row) {
	if store.Str(r, "status") == "superseded" {
		r["status"] = "committed"
	}
}

type docsKey struct{}

// withDocs puts the document source on a context, for the valid time of mentions and evidence.
func withDocs(ctx context.Context, d Docs) context.Context {
	return context.WithValue(ctx, docsKey{}, d)
}

// docValid is the valid interval of a row cut from a document: from the day the source was said or written.
func docValid(ctx context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	d, _ := ctx.Value(docsKey{}).(Docs)
	did := store.Str(r, "doc_id")
	if d == nil || did == "" {
		return tx, ""
	}
	docs, err := d.Documents(ctx, []string{did})
	if err != nil {
		return tx, ""
	}
	if doc, ok := docs[did]; ok {
		if start := doc.Start(); start != "" {
			return start, ""
		}
		if doc.CreatedAt != "" {
			return doc.CreatedAt, ""
		}
	}
	return tx, ""
}

// Factview says how a fact, its ends, its property and its evidence read in an answer. Search, review, alerts,
// ask and the REST API all show facts, and all of them build them here, so a fact looks the same wherever it is read.

// maxShown is how many passages a fact carries in a list. The count beside them covers all.
const maxShown = 4

// FactValue is the value of a fact as a person reads it: the normalised form, which has one way to write a date or an
// amount, or the words of the source when normalising only changed their case.
func FactValue(d map[string]any) any {
	norm := basic.String(d["value_norm"])
	if raw := basic.String(d["value"]); norm == "" || strings.EqualFold(raw, norm) {
		return d["value"]
	}
	return norm
}

// EntityView names an entity and its class.
type EntityView struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	ClassID string     `json:"class_id"`
	Class   basic.Text `json:"class"`
}

// PropertyView names a property and what it takes. An id the ontology does not know is its own label.
type PropertyView struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Kind        basic.Text `json:"kind"`
	Range       basic.Text `json:"range"`
	Cardinality basic.Text `json:"cardinality"`
}

// FactView is one fact with its ends resolved through merges. Object is nil for a fact with a value.
type FactView struct {
	ID              string       `json:"id"`
	Subject         *EntityView  `json:"subject"`
	Object          *EntityView  `json:"object"`
	Property        PropertyView `json:"property"`
	Value           any          `json:"value"`
	ValueNorm       basic.Text   `json:"value_norm"`
	AssertionStatus string       `json:"assertion_status"`
	Confidence      float64      `json:"confidence"`
	State           string       `json:"state"`
	Review          string       `json:"review"`
	Flagged         bool         `json:"flagged"`
	Violations      []any        `json:"violations"`
	Support         any          `json:"support"`
	Locked          bool         `json:"locked"`
	Origin          basic.Text   `json:"origin"`
	Speaker         basic.Text   `json:"speaker"`
	SuggestedBy     basic.Text   `json:"suggested_by"`
	ValidFrom       basic.Text   `json:"valid_from"`
	ValidTo         basic.Text   `json:"valid_to"`
	CreatedAt       basic.Text   `json:"created_at"`
	// The fact as told to a reader who does not have the source.
	Sentence  string `json:"sentence,omitempty"`
	TimeSaid  string `json:"-"` // the words that give the start, such as "last week"
	SourceDay bool   `json:"-"` // whether ValidFrom is only the day of the source
}

// EvidenceView is one passage that says a fact.
type EvidenceView struct {
	ID         string     `json:"id"`
	TargetKind string     `json:"target_kind"`
	TargetID   string     `json:"target_id"`
	DocID      string     `json:"doc_id"`
	DocTitle   string     `json:"doc_title,omitempty"`
	Revision   int        `json:"revision"`
	Start      int        `json:"start"`
	End        int        `json:"end"`
	Quote      string     `json:"quote"`
	Speaker    basic.Text `json:"speaker"`
	Context    basic.Text `json:"context"`
}

// Cited is a fact with passages that say it, and how many there are.
type Cited struct {
	FactView
	Evidence      []EvidenceView `json:"evidence"`
	EvidenceCount int            `json:"evidence_count"`
}

// Vocabulary looks up the classes and properties facts are written in.
type Vocabulary interface {
	Class(id string) (Class, bool)
	Property(id string) (Property, bool)
}

// GraphView is what one read loads once to show facts: the vocabulary, every entity and the review tags.
type GraphView struct {
	Words    Vocabulary
	Entities map[string]store.Row
	Tags     map[string]string
}

// Resolve follows merges to the entity that stands for an id now, nil when there is none.
func (g *GraphView) Resolve(id string) store.Row {
	return Survivor(g.Entities, id)
}

// ReviewTag is the review tag of a fact or an entity.
func (g *GraphView) ReviewTag(r store.Row) string {
	return ReviewTag(r, g.Tags)
}

// ClassLabel is the label of a class, empty when the ontology does not know it.
func (g *GraphView) ClassLabel(id string) string {
	c, _ := g.Words.Class(id)
	return c.Label
}

// Entity names an entity, nil for none.
func (g *GraphView) Entity(e store.Row) *EntityView {
	if e == nil {
		return nil
	}
	cid := store.Str(e, "class_id")
	return &EntityView{ID: store.Str(e, "id"), Name: store.Str(e, "name"), ClassID: cid,
		Class: basic.Text(g.ClassLabel(cid))}
}

// Property names a property.
func (g *GraphView) Property(id string) PropertyView {
	p, ok := g.Words.Property(id)
	if !ok {
		return PropertyView{ID: id, Label: id}
	}
	return PropertyView{ID: id, Label: p.Label, Kind: basic.Text(p.Kind), Range: basic.Text(p.Range),
		Cardinality: basic.Text(p.Cardinality)}
}

// Fact shows one fact.
func (g *GraphView) Fact(a store.Row) FactView {
	features := store.Map(a, "features")
	f := FactView{ID: store.Str(a, "id"), Subject: g.Entity(g.Resolve(store.Str(a, "subject_id"))),
		Object: g.Entity(g.Resolve(store.Str(a, "object_id"))), Property: g.Property(store.Str(a, "property_id")),
		Value: a["value"], ValueNorm: text(a, "value_norm"), AssertionStatus: store.Str(a, "assertion_status"),
		Confidence: store.Float(a, "confidence"), State: store.Str(a, "status"), Review: g.ReviewTag(a),
		Flagged: basic.Present(features["flagged"]), Violations: store.List(features, "violations"),
		Support: features["support"], Locked: store.Bool(a, "locked"), Origin: text(a, "origin"),
		Speaker: text(a, "speaker"), SuggestedBy: text(features, "suggested_by"), ValidFrom: text(a, "valid_from"),
		ValidTo: text(a, "valid_to"), CreatedAt: text(a, "created_at")}
	f.Sentence = store.Str(features, "sentence")
	f.TimeSaid = store.Str(store.Map(features, "temporal"), "phrase")
	f.SourceDay = f.ValidFrom != "" && !f.Locked && !basic.Present(features["temporal"])
	if f.Value == nil {
		f.Value = basic.OrNil(string(f.ValueNorm))
	}
	if f.Violations == nil {
		f.Violations = []any{}
	}
	return f
}

// Cite adds the first passages that say a fact, and counts all of them.
func (f FactView) Cite(evidence []EvidenceView) Cited {
	return f.CiteAll(evidence).short()
}

// CiteAll adds every passage that says a fact.
func (f FactView) CiteAll(evidence []EvidenceView) Cited {
	if evidence == nil {
		evidence = []EvidenceView{}
	}
	return Cited{FactView: f, Evidence: evidence, EvidenceCount: len(evidence)}
}

// short keeps the passages a list shows.
func (c Cited) short() Cited {
	c.Evidence = c.Evidence[:min(maxShown, len(c.Evidence))]
	return c
}

// Live tells whether a fact is in use: committed, or held for review.
func (f FactView) Live() bool {
	return f.State == "committed" || f.State == "pending"
}

// SubjectID is the id of what a fact is about, empty when it is gone.
func (f FactView) SubjectID() string {
	return f.Subject.id()
}

// ObjectID is the id of what a fact points to, empty for a fact with a value.
func (f FactView) ObjectID() string {
	return f.Object.id()
}

// SubjectName is the name of what a fact is about, empty when it is gone.
func (f FactView) SubjectName() string {
	return f.Subject.name()
}

// ObjectName is the name of what a fact points to, empty for a fact with a value.
func (f FactView) ObjectName() string {
	return f.Object.name()
}

// TouchesClass tells whether an end of a fact is of one of the classes. Every fact is when there is no set.
func (f FactView) TouchesClass(classes map[string]bool) bool {
	return classes == nil || f.Subject.in(classes) || f.Object.in(classes)
}

// Says is what a fact says of its subject: the name of its object, else its value.
func (f FactView) Says() any {
	if f.Object != nil {
		return f.Object.Name
	}
	return f.Value
}

// id is an entity's id, empty for none.
func (e *EntityView) id() string {
	if e == nil {
		return ""
	}
	return e.ID
}

// name is an entity's name, empty for none.
func (e *EntityView) name() string {
	if e == nil {
		return ""
	}
	return e.Name
}

// in tells whether an entity is of one of the classes.
func (e *EntityView) in(classes map[string]bool) bool {
	return e != nil && classes[e.ClassID]
}

// EvidenceViewOf reads an evidence row.
func EvidenceViewOf(r store.Row) EvidenceView {
	return EvidenceView{ID: store.Str(r, "id"), TargetKind: store.Str(r, "target_kind"),
		TargetID: store.Str(r, "target_id"), DocID: store.Str(r, "doc_id"), Revision: int(store.Int(r, "revision")),
		Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Quote: store.Str(r, "quote"),
		Speaker: text(r, "speaker"), Context: text(r, "context")}
}

// text reads a text that may be missing.
func text(r store.Row, k string) basic.Text {
	return basic.Text(store.Str(r, k))
}

// Ontoview shows the registry's ontology as the knowledge domain reads it: classes, properties and
// subsumption through its Registry port. A run fixes the ontology it read on the context, so every write of the run
// sees the same version without reading the registry again.

// OntologySource implements knowledge.Registry over the registry domain.
type OntologySource struct {
	Reg *registry.Store
}

var _ Registry = OntologySource{}

type fixedKey struct{}

// FixOntology fixes the ontology the knowledge writes under ctx see.
func FixOntology(ctx context.Context, o *registry.Ontology) context.Context {
	return context.WithValue(ctx, fixedKey{}, o)
}

// Ontology returns the ontology fixed on the context, else the registry's latest in the context's scope.
func (s OntologySource) Ontology(ctx context.Context) (Ontology, error) {
	if o, ok := ctx.Value(fixedKey{}).(*registry.Ontology); ok && o != nil {
		return OntologyView{O: o}, nil
	}
	reg := s.Reg
	if sc, ok := scope.From(ctx); ok && sc != reg.St.Scope() {
		st, err := reg.St.For(ctx, sc)
		if err != nil {
			return nil, err
		}
		reg = registry.NewStore(st)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	return OntologyView{O: o}, nil
}

// OntologyView adapts a registry ontology to knowledge.Ontology.
type OntologyView struct {
	O *registry.Ontology
}

// Class returns a class by id.
func (v OntologyView) Class(id string) (Class, bool) {
	c, ok := v.O.Classes[id]
	if !ok {
		return Class{}, false
	}
	return classOf(c), true
}

// Property returns a property by id.
func (v OntologyView) Property(id string) (Property, bool) {
	p, ok := v.O.Properties[id]
	if !ok {
		return Property{}, false
	}
	return propertyOf(p), true
}

// Classes lists the ids of the classes in use.
func (v OntologyView) Classes() []string {
	var out []string
	for _, c := range v.O.ActiveClasses() {
		out = append(out, c.ID)
	}
	return out
}

// Properties lists every property.
func (v OntologyView) Properties() []Property {
	var out []Property
	for _, p := range v.O.PropertyList() {
		out = append(out, propertyOf(p))
	}
	return out
}

// IsA tells whether a class is the ancestor or below it.
func (v OntologyView) IsA(class, ancestor string) bool {
	return v.O.IsA(class, ancestor)
}

// Ancestors is the parent chain of a class, nearest first.
func (v OntologyView) Ancestors(class string) []string {
	return v.O.Ancestors(class)
}

// Descendants lists the classes below one.
func (v OntologyView) Descendants(class string) []string {
	return v.O.Descendants(class)
}

// Version is the ontology's version string.
func (v OntologyView) Version() string {
	return v.O.VersionString()
}

// ClassList lists every class.
func ClassList(o *registry.Ontology) []Class {
	var out []Class
	for _, c := range o.ClassList() {
		out = append(out, classOf(c))
	}
	return out
}

// classOf converts a registry class.
func classOf(c *registry.ClassDef) Class {
	return Class{ID: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
		Parent: basic.Deref(c.Parent), Key: basic.Deref(c.Key), Status: c.Status, Origin: c.Origin, Locked: c.Locked,
		MergedInto: basic.Deref(c.MergedInto)}
}

// propertyOf converts a registry property.
func propertyOf(p *registry.PropertyDef) Property {
	return Property{ID: p.ID, Label: p.Label, Definition: p.Definition, Aliases: p.Aliases, Kind: p.Kind,
		Domain: p.Domain, Range: p.Range, Cardinality: p.Cardinality, EnumValues: p.EnumValues, Status: p.Status,
		Origin: p.Origin, Locked: p.Locked, MergedInto: basic.Deref(p.MergedInto)}
}
