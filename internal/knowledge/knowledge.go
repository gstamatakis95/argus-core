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
	"context"
	"errors"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Tags are the review tags, in order.
var Tags = []string{"UNREVIEWED", "REVIEWED", "ACCEPTED", "REJECTED"}

// ErrNotFound is returned for an entity, fact or merge that does not exist.
var ErrNotFound = errors.New("not found")

// notFound wraps ErrNotFound with the id that was looked for.
func notFound(id string) error {
	return fmt.Errorf("%w: %s", ErrNotFound, id)
}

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
	kind = handOf(ctx, kind)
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
	_, err := k.st.Insert(ctx, Oplog, store.Row{"layer": "abox", "op": op, "author_kind": handOf(ctx, kind),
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
		"valid_from": nullable(e.ValidFrom), "valid_to": nullable(e.ValidTo)}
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
		"start": sp.Start, "end": sp.End, "quote": sp.Quote, "speaker": nullable(sp.Speaker),
		"context": nullable(sp.Context)}
	if sp.Dated {
		r["dated"], r["says_from"], r["says_to"] = true, nullable(sp.From), nullable(sp.To)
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
	op := map[string]any{"op": "supersede", "id": id, "valid_to": validTo, "by": nullable(byID), "reason": reason}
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

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// aliasesOf reads the aliases of an entity row.
func aliasesOf(e store.Row) []string {
	return store.Strings(e, "aliases")
}

// namesOf is the name of an entity followed by its aliases.
func namesOf(e store.Row) []string {
	return append([]string{store.Str(e, "name")}, aliasesOf(e)...)
}

// anyList turns strings into a JSON array value.
func anyList(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
