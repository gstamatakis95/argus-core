// The in-process ports between domains that no domain package provides itself: ingest's DerivedData and Extractor
// over knowledge and extraction, search's Registry and Sources over the registry and ingest, and alerts' Team over
// the review domain. Each binds to the scope the context carries.

package gateway

import (
	"context"
	"fmt"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// scoped returns the context's scope, else the default.
func scoped(ctx context.Context) scope.Scope {
	if s, ok := scope.From(ctx); ok {
		return s
	}
	return scope.Default
}

// K is the knowledge domain bound to the context's scope.
func (d *Domains) K(ctx context.Context) (*knowledge.Knowledge, error) {
	return d.Knowledge.For(ctx, scoped(ctx))
}

// R is the review domain bound to the context's scope.
func (d *Domains) R(ctx context.Context) (*review.Review, error) {
	return d.Review.For(ctx, scoped(ctx))
}

// G is the ingest domain bound to the context's scope.
func (d *Domains) G(ctx context.Context) (*ingest.Ingest, error) {
	return d.Ingest.For(ctx, scoped(ctx))
}

// Reg is the registry store bound to the context's scope.
func (d *Domains) Reg(ctx context.Context) (*registry.Store, error) {
	st, err := d.RegStore.For(ctx, scoped(ctx))
	if err != nil {
		return nil, err
	}
	return registry.NewStore(st), nil
}

// sourceText is review's Sources port over the ingest domain.
type sourceText struct {
	d *Domains
}

var _ review.Sources = sourceText{}

// Source reads one document's text.
func (x sourceText) Source(ctx context.Context, id string) (review.Source, error) {
	g, err := x.d.G(ctx)
	if err != nil {
		return review.Source{}, err
	}
	row, err := g.Store().Get(ctx, ingest.Documents, id)
	if err != nil {
		return review.Source{}, err
	}
	if row == nil {
		return review.Source{}, fmt.Errorf("%w: %s", review.ErrNotFound, id)
	}
	body := store.Str(row, "body")
	if body == "" {
		return review.Source{}, review.ErrNoText
	}
	return review.Source{Title: store.Str(row, "title"), Body: body, Revision: int(store.Int(row, "revision"))}, nil
}

// derived is ingest's DerivedData port over the knowledge and review domains.
type derived struct {
	d *Domains
}

var _ ingest.DerivedData = (*derived)(nil)

// SourcesRemoved settles what was derived from deleted documents.
func (x *derived) SourcesRemoved(ctx context.Context, docIDs []string, sourceRef, kind, author string,
	purge bool) (*ingest.Removal, error) {
	k, err := x.d.K(ctx)
	if err != nil {
		return nil, err
	}
	r, err := k.SourcesRemoved(ctx, docIDs, sourceRef, kind, author, purge)
	if err != nil {
		return nil, err
	}
	return &ingest.Removal{Evidence: r.Evidence, Mentions: r.Mentions, FactsRetracted: r.FactsRetracted,
		FactsKept: r.FactsKept, FactsFlagged: r.FactsFlagged, EntitiesOrphaned: r.EntitiesOrphaned,
		TimelinesRejoined: r.TimelinesRejoined, Reopened: r.Reopened, PurgedVersions: r.PurgedVersions}, nil
}

// Revised re-points the evidence whose quote survives in the new revision; a fact that lost its quote goes to
// review (revalidate_evidence).
func (x *derived) Revised(ctx context.Context, oldDoc, newDoc, newBody string, revision int) error {
	k, err := x.d.K(ctx)
	if err != nil {
		return err
	}
	evs, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("doc_id", oldDoc)})
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if err := x.revise(ctx, k, ev, newDoc, newBody, revision); err != nil {
			return err
		}
	}
	return nil
}

// revise re-points one evidence row or queues its fact for review.
func (x *derived) revise(ctx context.Context, k *knowledge.Knowledge, ev store.Row, newDoc, newBody string,
	revision int) error {
	q := store.Str(ev, "quote")
	if pos := strings.Index(newBody, q); pos >= 0 {
		start := len([]rune(newBody[:pos]))
		_, err := k.Store().Update(ctx, knowledge.Evidence, expr.Eq("id", store.Str(ev, "id")), "", store.Row{
			"doc_id": newDoc, "revision": revision, "start": start, "end": start + len([]rune(q))})
		return err
	}
	if store.Str(ev, "target_kind") != "assertion" {
		return nil
	}
	items, err := k.Review().Items(ctx, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.TargetID == store.Str(ev, "target_id") && it.Status == "open" {
			return nil
		}
	}
	_, err = k.Review().AddItem(ctx, knowledge.Item{Kind: "revalidate", TargetID: store.Str(ev, "target_id"),
		Status: "open", Priority: 0.6, Payload: map[string]any{"reason": "source revision no longer contains the quote",
			"quote": q, "doc_id": newDoc}})
	return err
}

// Counts says how many facts and entities a document gave.
func (x *derived) Counts(ctx context.Context, docID string) (int, int, error) {
	k, err := x.d.K(ctx)
	if err != nil {
		return 0, 0, err
	}
	evs, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.And(expr.Eq("doc_id", docID),
		expr.Eq("target_kind", "assertion"))})
	if err != nil {
		return 0, 0, err
	}
	ms, err := k.Store().Rows(ctx, knowledge.Mentions, store.Query{Where: expr.Eq("doc_id", docID)})
	if err != nil {
		return 0, 0, err
	}
	facts, ents := map[string]bool{}, map[string]bool{}
	for _, e := range evs {
		facts[store.Str(e, "target_id")] = true
	}
	for _, m := range ms {
		ents[store.Str(m, "entity_id")] = true
	}
	return len(facts), len(ents), nil
}

// HasOntology tells whether the registry has an active class.
func (l lateExtractor) HasOntology(ctx context.Context) (bool, error) {
	e, err := l.ext()
	if err != nil {
		return false, err
	}
	return e.HasOntology(ctx)
}

// Discover runs discovery over the documents.
func (l lateExtractor) Discover(ctx context.Context, docIDs []string, models *commonv1.Models) (ingest.Run, error) {
	e, err := l.ext()
	if err != nil {
		return ingest.Run{}, err
	}
	return e.Discover(ctx, docIDs, models)
}

// Populate runs population over the documents.
func (l lateExtractor) Populate(ctx context.Context, docIDs []string, models *commonv1.Models) (ingest.Run, error) {
	e, err := l.ext()
	if err != nil {
		return ingest.Run{}, err
	}
	return e.Populate(ctx, docIDs, models)
}

// searchRegistry is search's Registry port over the registry store.
type searchRegistry struct {
	St *store.Store
}

// Schema reads the latest ontology of the context's scope as search reads it.
func (s searchRegistry) Schema(ctx context.Context) (*search.Schema, error) {
	st, err := s.St.For(ctx, scoped(ctx))
	if err != nil {
		return nil, err
	}
	o, err := registry.NewStore(st).Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	return SchemaOf(o), nil
}

// SchemaOf converts a registry ontology to search's schema.
func SchemaOf(o *registry.Ontology) *search.Schema {
	var cs []search.Class
	for _, c := range o.ClassList() {
		cs = append(cs, search.Class{ID: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
			Parent: deref(c.Parent), Status: c.Status, Origin: c.Origin, Locked: c.Locked,
			MergedInto: deref(c.MergedInto)})
	}
	var ps []search.Property
	for _, p := range o.PropertyList() {
		ps = append(ps, search.Property{ID: p.ID, Label: p.Label, Definition: p.Definition, Aliases: p.Aliases,
			Kind: p.Kind, Domain: p.Domain, Range: p.Range, Cardinality: p.Cardinality, Status: p.Status,
			Origin: p.Origin, Locked: p.Locked, MergedInto: deref(p.MergedInto)})
	}
	return search.NewSchema(o.VersionString(), cs, ps)
}

// deref reads an optional string.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ingestSources is search's Sources port over the ingest domain.
type ingestSources struct {
	G *ingest.Ingest
}

// bind returns ingest bound to the context's scope.
func (s ingestSources) bind(ctx context.Context) (*ingest.Ingest, error) {
	return s.G.For(ctx, scoped(ctx))
}

// Documents lists every stored document.
func (s ingestSources) Documents(ctx context.Context) ([]search.Document, error) {
	g, err := s.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := g.Store().Rows(ctx, ingest.Documents, store.Query{Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	out := make([]search.Document, 0, len(rows))
	for _, r := range rows {
		out = append(out, search.Document{ID: store.Str(r, "id"), Title: store.Str(r, "title"),
			SourceRef: store.Str(r, "source_ref"), SourceType: store.Str(r, "source_type"), Body: store.Str(r, "body"),
			Status: store.Str(r, "status"), Date: store.Str(store.Map(r, "meta"), "date"),
			Revision: int(store.Int(r, "revision")), CreatedAt: store.Str(r, "created_at")})
	}
	return out, nil
}

// Chunks lists every passage.
func (s ingestSources) Chunks(ctx context.Context) ([]search.Chunk, error) {
	g, err := s.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := g.Store().Rows(ctx, ingest.Chunks, store.Query{Order: []expr.Order{expr.Asc("doc_id"),
		expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	out := make([]search.Chunk, 0, len(rows))
	for _, r := range rows {
		out = append(out, search.Chunk{ID: store.Str(r, "id"), DocID: store.Str(r, "doc_id"),
			Idx: int(store.Int(r, "idx")), Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")),
			Text: store.Str(r, "text")})
	}
	return out, nil
}

// Stamp changes whenever a document is added, revised or deleted.
func (s ingestSources) Stamp(ctx context.Context) (string, error) {
	g, err := s.bind(ctx)
	if err != nil {
		return "", err
	}
	n, err := g.Store().Count(ctx, ingest.Documents, nil)
	if err != nil {
		return "", err
	}
	agg, err := g.Store().Aggregate(ctx, ingest.DocEvents, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%v", n, agg[0]), nil
}

// reviewTeam is the alerts domain's Team port over the review domain's team tables.
type reviewTeam struct {
	R *review.Review
}

var _ alerts.Team = reviewTeam{}

// bind returns review bound to the context's scope.
func (t reviewTeam) bind(ctx context.Context) (*review.Review, error) {
	return t.R.For(ctx, scoped(ctx))
}

// Members lists the active members by name.
func (t reviewTeam) Members(ctx context.Context) ([]alerts.Member, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	var out []alerts.Member
	for _, m := range rows {
		if store.Bool(m, "active") {
			out = append(out, alerts.Member{Name: store.Str(m, "name"), Role: store.Str(m, "role")})
		}
	}
	return out, nil
}

// Tagged returns the ACCEPTED and REVIEWED tags by target.
func (t reviewTeam) Tagged(ctx context.Context) (map[string]alerts.Tag, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{Where: expr.In("tag", "ACCEPTED", "REVIEWED")})
	if err != nil {
		return nil, err
	}
	out := map[string]alerts.Tag{}
	for _, row := range rows {
		out[store.Str(row, "target_id")] = alerts.Tag{Tag: store.Str(row, "tag"), By: store.Str(row, "by")}
	}
	return out, nil
}

// Assigned returns the open assignments: target to assignees.
func (t reviewTeam) Assigned(ctx context.Context) (map[string][]string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Assignments, store.Query{Where: expr.Eq("status", "open")})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, a := range rows {
		id := store.Str(a, "target_id")
		out[id] = append(out[id], store.Str(a, "assignee"))
	}
	return out, nil
}

// Owners returns the owner of each owned class or property.
func (t reviewTeam) Owners(ctx context.Context) (map[string]string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, o := range rows {
		out[store.Str(o, "target_id")] = store.Str(o, "owner")
	}
	return out, nil
}

// Notify stores an unread notification and returns its id.
func (t reviewTeam) Notify(ctx context.Context, n alerts.Notification) (string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return "", err
	}
	row := store.Row{"member": n.Member, "kind": n.Kind, "text": n.Text, "link": n.Link, "actor": n.Actor,
		"read": n.Read}
	if n.ID != "" {
		row["id"] = n.ID
	}
	return r.Store().Insert(ctx, review.Notifications, row)
}

// ReadState returns whether each known notification was read.
func (t reviewTeam) ReadState(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Notifications, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	for _, n := range rows {
		out[store.Str(n, "id")] = store.Bool(n, "read")
	}
	return out, nil
}

// MarkRead marks notifications read and returns how many were unread.
func (t reviewTeam) MarkRead(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	r, err := t.bind(ctx)
	if err != nil {
		return 0, err
	}
	return r.Store().Update(ctx, review.Notifications, expr.And(expr.In("id", ids...), expr.Eq("read", false)), "",
		store.Row{"read": true})
}

// Event appends to the team's event feed.
func (t reviewTeam) Event(ctx context.Context, kind, actor, text, link, targetID string) error {
	r, err := t.bind(ctx)
	if err != nil {
		return err
	}
	_, err = r.Store().Insert(ctx, review.Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": targetID})
	return err
}
