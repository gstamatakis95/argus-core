// How each domain clones its part of a namespace and erases it, and how a namespace is filled with a sample.

package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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

// Erase deletes the domain's rows and versions.
func (p storePart) Erase(ctx context.Context, s scope.Scope) error {
	st, err := p.st.For(ctx, s)
	if err != nil {
		return err
	}
	return st.Clear(ctx)
}

// timedPart clones a domain that keeps its rows by instants of its own.
type timedPart struct {
	name  string
	first func(ctx context.Context, s scope.Scope) (time.Time, error)
	clone func(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error)
	erase func(ctx context.Context, s scope.Scope) error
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

// Erase deletes the domain's rows.
func (p timedPart) Erase(ctx context.Context, s scope.Scope) error { return p.erase(ctx, s) }

// rulesPart erases the rules of a namespace. A clone starts without rules, so there is nothing to clone.
type rulesPart struct{ d *Domains }

// Name names the domain.
func (p rulesPart) Name() string { return "rules" }

// First is empty: rules alone do not make a namespace used.
func (p rulesPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p rulesPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes the rules with their runs and connections.
func (p rulesPart) Erase(ctx context.Context, s scope.Scope) error {
	r, err := p.d.Rules.For(ctx, s)
	if err != nil {
		return err
	}
	return r.Erase(ctx)
}

// limitsPart erases the rate limits of a namespace. A clone starts without them, so there is nothing to clone.
type limitsPart struct{ d *Domains }

// Name names the domain.
func (p limitsPart) Name() string { return "llm" }

// First is empty: limits alone do not make a namespace used.
func (p limitsPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p limitsPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes the limits.
func (p limitsPart) Erase(ctx context.Context, s scope.Scope) error { return p.d.LLM.Erase(ctx, s) }

// testsPart erases the answer tests that belong to a namespace. A clone starts without them.
type testsPart struct{ d *Domains }

// Name names the domain.
func (p testsPart) Name() string { return "answertests" }

// First is empty: tests alone do not make a namespace used.
func (p testsPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p testsPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes them with their runs.
func (p testsPart) Erase(ctx context.Context, s scope.Scope) error { return p.d.Tests.Leave(ctx, s) }

// accessPart is who has a role on a namespace. A clone gets the roles of today, whatever moment it is a clone of: one
// of last month must not give back a role that somebody has lost since.
type accessPart struct{ d *Domains }

// Name names the domain.
func (p accessPart) Name() string { return "access" }

// First is empty: roles alone do not make a namespace used.
func (p accessPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies the roles.
func (p accessPart) Clone(ctx context.Context, from, to scope.Scope, _ string) (int, error) {
	return p.d.Access.CopyNamespace(ctx, from.Tenant, from.Namespace, to.Namespace)
}

// Erase takes the roles back.
func (p accessPart) Erase(ctx context.Context, s scope.Scope) error {
	return p.d.Access.LeaveNamespace(ctx, s.Tenant, s.Namespace)
}

// openNamespaces opens the namespaces domain over every other one, as two layers: the documents, and the knowledge read
// from them. The spend ledger is left out, since a clone spent nothing, and so are the queue and the search documents,
// which are built from the clone's own rows.
func (d *Domains) openNamespaces(context.Context, Options) error {
	documents := namespaces.Layer{Name: "documents", Parts: []namespaces.Part{
		storePart{name: "ingest", st: d.Ingest.Store(), after: ingest.CloseClonedRuns},
	}}
	knowledge := namespaces.Layer{Name: "knowledge", Parts: []namespaces.Part{
		timedPart{name: "settings", first: d.Settings.Store.First, clone: d.Settings.Store.Clone,
			erase: d.Settings.Store.Erase},
		storePart{name: "registry", st: d.RegStore, keep: withoutList},
		storePart{name: "knowledge", st: d.Knowledge.Store()},
		storePart{name: "extraction", st: d.Extraction.St, after: extraction.CloseClonedRuns,
			keep: ofKnownDocs(d.knownDocs)},
		storePart{name: "review", st: d.Review.Store()},
		storePart{name: "alerts", st: d.Alerts.Store(), passive: true},
		storePart{name: "livedocs", st: d.LiveDocs.Home, passive: true, after: livedocs.CloseCloned},
		storePart{name: "clusters", st: d.Clusters.Home, passive: true, keep: withoutWordings,
			after: clusters.CloseCloned},
		storePart{name: "records", st: d.Records.Home, passive: true, after: records.CloseCloned},
		storePart{name: "taxonomies", st: d.Taxonomies.Home, passive: true, after: taxonomies.CloseCloned},
		storePart{name: "align", st: d.Aligner.St, passive: true},
		timedPart{name: "reasoner", first: d.Reasoner.Store.First, clone: d.Reasoner.Store.Clone,
			erase: d.Reasoner.Store.Erase},
		accessPart{d},
	}}
	d.Namespaces = &namespaces.Service{Home: d.RegStore, Jobs: d.Jobs, Done: d.cloned,
		Layers:   []namespaces.Layer{documents, knowledge},
		Uncloned: []namespaces.Part{rulesPart{d}, limitsPart{d}, testsPart{d}},
		Leaving:  d.leaving, Left: d.left}
	d.Namespaces.Served = func(ctx context.Context) ([]scope.Scope, error) { return d.Search.Scopes(ctx) }
	return nil
}

// withoutList leaves the tenant's list of namespaces out of a clone of the default namespace.
func withoutList(context.Context, scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(kind string, r store.Row) bool {
		return kind != store.KV.Name || store.Str(r, "key") != namespaces.ListKey
	}, nil
}

// withoutWordings leaves out of a clone what the clusters make again from its documents.
func withoutWordings(context.Context, scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(kind string, _ store.Row) bool { return clusters.ClonedTables(kind) }, nil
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

// Enter notes that the context's scope is served, before a request does anything in it, and returns the context to go
// on with. In a namespace that nobody made or filled, one that only reads is a visit, which leaves nothing there. One
// that writes makes the namespace, which takes the same right as making it by name.
func (d *Domains) Enter(ctx context.Context, reads bool) (context.Context, error) {
	sc := scope.Of(ctx)
	if d.Search.Touched(sc) {
		return ctx, nil
	}
	used, err := d.used(ctx, sc)
	if err != nil {
		return ctx, err
	}
	if !used && reads {
		return scope.Visit(ctx), nil
	}
	if !used {
		if err := mayMake(ctx, sc); err != nil {
			return ctx, err
		}
	}
	return ctx, d.Search.Touch(ctx, sc)
}

// mayMake refuses whoever may not make a namespace.
func mayMake(ctx context.Context, sc scope.Scope) error {
	ok, _, err := access.May(ctx, access.OntologyEdit, access.Resource{Tenant: sc.Tenant, Namespace: sc.Namespace})
	if err != nil || ok {
		return err
	}
	return connect.NewError(connect.CodeNotFound, fmt.Errorf("there is no namespace %q, and making one needs the "+
		"right to edit the ontology", sc.Namespace))
}

// used tells whether a scope is on its tenant's list, was written into before, or has documents, which another document
// store may hold for a namespace that nobody listed.
func (d *Domains) used(ctx context.Context, sc scope.Scope) (bool, error) {
	if listed, err := d.Namespaces.Listed(ctx, sc); listed || err != nil {
		return listed, err
	}
	served, err := d.Search.Scopes(ctx)
	if err != nil || slices.Contains(served, sc) {
		return err == nil, err
	}
	docs, err := d.Docs.List(ctx, documents.Query{Limit: 1})
	return len(docs) > 0, err
}

// leaving takes the words of a namespace that is about to be erased out of the answers that quote them.
func (d *Domains) leaving(ctx context.Context, s scope.Scope) error {
	have, err := d.knownDocs(ctx, s, bitemporal.Today())
	if err != nil {
		return err
	}
	return d.Tests.Erase(ctx, s, slices.Collect(maps.Keys(have)))
}

// left empties the search documents of an erased namespace, and forgets that it was ever served.
func (d *Domains) left(ctx context.Context, s scope.Scope) error {
	if err := d.filled(ctx, s); err != nil {
		return err
	}
	return d.Search.Leave(ctx, s)
}

// cloned makes a namespace that was copied or filled with a sample known to the rest, and has what is worked out from
// documents made for it.
func (d *Domains) cloned(ctx context.Context, s scope.Scope) error {
	if err := d.filled(ctx, s); err != nil {
		return err
	}
	return d.checkDocuments(ctx, s)
}

// filled makes a namespace that was filled known to the rest: its search documents are built and its settings read
// afresh.
func (d *Domains) filled(ctx context.Context, s scope.Scope) error {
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
