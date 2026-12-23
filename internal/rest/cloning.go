// How each domain clones its part of a namespace, and the routes of the namespace list.

package rest

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// storePart clones the bitemporal store of a domain. passive marks a domain that writes on its own accord, whose rows
// do not make a namespace used. after settles what must not be copied as it was.
type storePart struct {
	name    string
	st      *store.Store
	passive bool
	keep    func(ctx context.Context, from scope.Scope, asOf string) (func(kind string, r store.Row) bool, error)
	after   func(ctx context.Context, from, to *store.Store) error
}

// Name names the domain.
func (p storePart) Name() string { return p.name }

// First is the time of the domain's oldest version.
func (p storePart) First(ctx context.Context, s scope.Scope) (string, error) {
	if p.passive {
		return "", nil
	}
	st, err := p.st.For(ctx, s)
	if err != nil {
		return "", err
	}
	return st.FirstKnown(ctx)
}

// Clone copies the domain's rows and versions.
func (p storePart) Clone(ctx context.Context, from, to scope.Scope, asOf string) (int, error) {
	dst, err := p.st.For(ctx, to)
	if err != nil {
		return 0, err
	}
	o := store.CloneOptions{AsOf: asOf}
	if p.keep != nil {
		if o.Keep, err = p.keep(ctx, from, asOf); err != nil {
			return 0, err
		}
	}
	n, err := dst.CloneFrom(ctx, from, o)
	if err != nil || p.after == nil {
		return n, err
	}
	src, err := p.st.For(ctx, from)
	if err != nil {
		return n, err
	}
	return n, p.after(dst.Acting(ctx, "system", "clone", "cloned from "+from.Namespace, false), src, dst)
}

// timedPart clones a domain that keeps its rows by instants of its own.
type timedPart struct {
	name  string
	first func(ctx context.Context, s scope.Scope) (time.Time, error)
	clone func(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error)
}

// Name names the domain.
func (p timedPart) Name() string { return p.name }

// First is the time of the domain's oldest row.
func (p timedPart) First(ctx context.Context, s scope.Scope) (string, error) {
	t, err := p.first(ctx, s)
	if err != nil || t.IsZero() {
		return "", err
	}
	return bitemporal.Micros(t), nil
}

// Clone copies the domain's rows.
func (p timedPart) Clone(ctx context.Context, from, to scope.Scope, asOf string) (int, error) {
	at, err := time.Parse(time.RFC3339Nano, asOf)
	if err != nil {
		return 0, err
	}
	return p.clone(ctx, from, to, at)
}

// openNamespaces opens the namespaces domain over every other one, as two layers: the documents, and the knowledge read
// from them. The spend ledger is left out, since a clone spent nothing, and so are the queue and the search documents,
// which are built from the clone's own rows.
func (d *Domains) openNamespaces(context.Context, Options) error {
	documents := namespaces.Layer{Name: "documents", Parts: []namespaces.Part{
		storePart{name: "ingest", st: d.Ingest.Store(), after: ingest.CloseClonedRuns},
	}}
	knowledge := namespaces.Layer{Name: "knowledge", Parts: []namespaces.Part{
		timedPart{name: "settings", first: d.Settings.Store.First, clone: d.Settings.Store.Clone},
		storePart{name: "registry", st: d.RegStore, keep: withoutList},
		storePart{name: "knowledge", st: d.Knowledge.Store()},
		storePart{name: "extraction", st: d.Extraction.St, after: extraction.CloseClonedRuns,
			keep: ofKnownDocs(d.knownDocs)},
		storePart{name: "review", st: d.Review.Store(), after: review.TeamOfToday},
		storePart{name: "alerts", st: d.Alerts.Store(), passive: true},
		storePart{name: "align", st: d.Aligner.St, passive: true},
		timedPart{name: "reasoner", first: d.Reasoner.Store.First, clone: d.Reasoner.Store.Clone},
	}}
	d.Namespaces = &namespaces.Service{Home: d.RegStore, Jobs: d.Jobs, Done: d.cloned,
		Layers: []namespaces.Layer{documents, knowledge}}
	return nil
}

// withoutList leaves the tenant's list of namespaces out of a clone of the default namespace.
func withoutList(context.Context, scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(kind string, r store.Row) bool {
		return kind != store.KV.Name || store.Str(r, "key") != namespaces.ListKey
	}, nil
}

// knownDocs returns the ids of the documents that a scope knew at a moment, or knows now when the document store keeps
// no history.
func (d *Domains) knownDocs(ctx context.Context, s scope.Scope, asOf string) (map[string]bool, error) {
	p := bitemporal.Point{TxAt: asOf}
	if !d.Docs.Store.Capabilities().History {
		p = bitemporal.Point{}
	}
	docs, err := d.Docs.List(store.WithView(scope.With(ctx, s), p), documents.Query{})
	have := make(map[string]bool, len(docs))
	for _, x := range docs {
		have[x.ID] = true
	}
	return have, err
}

// ofKnownDocs keeps, of the unmapped words, which carry no time, those of documents that were known at the moment. The
// document store is asked by id only.
func ofKnownDocs(at func(context.Context, scope.Scope, string) (map[string]bool, error)) func(context.Context,
	scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(ctx context.Context, from scope.Scope, asOf string) (func(string, store.Row) bool, error) {
		have, err := at(ctx, from, asOf)
		return func(kind string, r store.Row) bool {
			return kind != extraction.Unmapped.Name || r["doc_id"] == nil || have[store.Str(r, "doc_id")]
		}, err
	}
}

// cloned makes a filled clone known to the rest: its search documents are built and its settings read afresh.
func (d *Domains) cloned(ctx context.Context, s scope.Scope) error {
	d.Settings.Resolver.Forget(s)
	ctx = scope.With(ctx, s)
	if err := d.Search.Touch(ctx, s); err != nil {
		return err
	}
	b, err := d.Search.For(ctx)
	if err != nil {
		return err
	}
	_, err = b.Reindex(ctx, nil)
	return err
}

// namespaceRoutes registers the routes of the namespace list.
func (g *API) namespaceRoutes() {
	g.handle("GET /ui/namespaces", g.namespaces)
	g.handle("POST /ui/namespaces", g.addNamespace)
	g.handle("POST /ui/namespaces/clone", g.cloneNamespace)
}

// nsAnswer is the picker's answer: the tenant, the current namespace and every namespace.
func (g *API) nsAnswer(ctx context.Context) (any, error) {
	s := scoped(ctx)
	list, err := g.D.Namespaces.List(ctx, s.Tenant)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(list))
	for i, n := range list {
		n.Attempt, n.Job = "", 0
		out[i] = toMap(n)
	}
	return map[string]any{"tenant": s.Tenant, "current": s.Namespace, "namespaces": out}, nil
}

// namespaces answers GET /ui/namespaces.
func (g *API) namespaces(c *call) (any, error) {
	return g.nsAnswer(c.ctx)
}

// addNamespace answers POST /ui/namespaces: it records a new namespace of the tenant.
func (g *API) addNamespace(c *call) (any, error) {
	var in struct {
		Name  any `json:"name"`
		Title any `json:"title"`
	}
	if err := c.decode(&in); err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	_, err := g.D.Namespaces.Create(c.ctx, scoped(c.ctx).Tenant, loose.String(in.Name), loose.String(in.Title),
		c.actor())
	if err != nil {
		return nil, nsError(err)
	}
	return g.nsAnswer(c.ctx)
}

// cloneNamespace answers POST /ui/namespaces/clone: it starts copying the request's own namespace, the one whose rights
// were checked, into every target.
func (g *API) cloneNamespace(c *call) (any, error) {
	var in struct {
		Targets []struct {
			Name  string `json:"name"`
			Title string `json:"title"`
			AsOf  string `json:"as_of"`
		} `json:"targets"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	targets := make([]namespaces.Target, len(in.Targets))
	for i, t := range in.Targets {
		targets[i] = namespaces.Target{Name: t.Name, Title: t.Title, AsOf: t.AsOf}
	}
	if _, err := g.D.Namespaces.Clone(c.ctx, scoped(c.ctx), targets, c.actor()); err != nil {
		return nil, nsError(err)
	}
	v, err := g.nsAnswer(c.ctx)
	return &Raw{Status: http.StatusAccepted, JSON: v}, err
}

// nsError gives a refusal its status.
func nsError(err error) error {
	switch {
	case errors.Is(err, namespaces.ErrInvalid):
		return status(http.StatusBadRequest, "%s", err.Error())
	case errors.Is(err, namespaces.ErrTaken):
		return status(http.StatusConflict, "%s", err.Error())
	}
	return err
}
