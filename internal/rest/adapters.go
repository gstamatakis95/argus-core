// The in-process ports between domains that no domain package provides itself: what the knowledge layer does
// when the document store changes, search's Registry over the registry, and alerts' Team over the review domain. Each
// binds to the scope the context carries.

package rest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/ports/documents"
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

// DocumentsChanged follows the document store after it changed, and queues the documents that facts are read from
// without being asked. A failure is logged: the next change, or the next dropped file, catches up.
func (d *Domains) DocumentsChanged(ctx context.Context, s scope.Scope) {
	if d.Extraction == nil {
		return
	}
	ctx = scope.With(ctx, s)
	waiting, err := d.Extraction.Follow(ctx)
	if ctx.Value(learnHere{}) != nil {
		waiting = nil
	}
	for _, id := range waiting {
		err = errors.Join(err, d.learnFrom(ctx, id, ""))
	}
	if err != nil {
		slog.Warn("following the document store", "scope", s.Key(), "error", err)
	}
}

// sourceText is review's Sources port over the document store.
type sourceText struct {
	d *Domains
}

var _ review.Sources = sourceText{}

// Source reads one document's text.
func (x sourceText) Source(ctx context.Context, id string) (review.Source, error) {
	doc, err := x.d.Docs.Get(ctx, id)
	if errors.Is(err, documents.ErrNotFound) {
		return review.Source{}, fmt.Errorf("%w: %s", review.ErrNotFound, id)
	}
	if err != nil {
		return review.Source{}, err
	}
	if doc.Body == "" {
		return review.Source{}, review.ErrNoText
	}
	return review.Source{Title: doc.Title, Body: doc.Body, Revision: doc.Revision}, nil
}

// learnHere marks a context whose caller reads the facts itself.
type learnHere struct{}

// LearnHere returns a context in which a new document is not queued for reading, because the caller reads it with
// LearnUpload.
func LearnHere(ctx context.Context) context.Context {
	return context.WithValue(ctx, learnHere{}, true)
}

// LearnUpload reads the facts out of an upload that was just stored, and returns it with what was found.
func (d *Domains) LearnUpload(ctx context.Context, u ingest.UploadView) (UploadView, error) {
	if u.DocID != nil {
		if _, err := d.Extraction.Follow(ctx); err != nil {
			return UploadView{}, err
		}
		if err := d.Extraction.Learn(ctx, *u.DocID); err != nil {
			return UploadView{}, err
		}
	}
	vs, err := d.UploadViews(ctx, []ingest.UploadView{u})
	if err != nil {
		return UploadView{}, err
	}
	return vs[0], nil
}

// learnFrom queues the reading of a document that is still unread. The same text is queued once, which is no error for
// who asks again, and again names a further try for one that was held back or failed.
func (d *Domains) learnFrom(ctx context.Context, docID, again string) error {
	ps, err := d.Extraction.Progress(ctx, []string{docID})
	if err != nil || !ps[docID].Unread() {
		return err
	}
	key := ps[docID].Stamp
	if !ps[docID].Waiting() {
		key += "@" + again
	}
	if _, err = d.Jobs.Enqueue(ctx, scoped(ctx), extraction.LearnJob(docID, key)); errors.Is(err, jobs.ErrDuplicate) {
		return nil
	}
	return err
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
