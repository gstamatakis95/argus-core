// The in-process ports between domains that no domain package provides itself: what the knowledge layer does
// when the document store changes, search's Registry over the registry, and alerts' Team over the review domain. Each
// binds to the scope the context carries.

package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// KnowledgeIn is the knowledge domain bound to the context's scope.
func (d *Domains) KnowledgeIn(ctx context.Context) (*knowledge.Knowledge, error) {
	return d.Knowledge.For(ctx, scope.Of(ctx))
}

// ReviewIn is the review domain bound to the context's scope.
func (d *Domains) ReviewIn(ctx context.Context) (*review.Review, error) {
	return d.Review.For(ctx, scope.Of(ctx))
}

// IngestIn is the ingest domain bound to the context's scope.
func (d *Domains) IngestIn(ctx context.Context) (*ingest.Ingest, error) {
	return d.Ingest.For(ctx, scope.Of(ctx))
}

// RegistryIn is the registry store bound to the context's scope.
func (d *Domains) RegistryIn(ctx context.Context) (*registry.Store, error) {
	st, err := d.RegStore.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	return registry.NewStore(st), nil
}

// Asker binds Ask to the context's scope.
func (d *Domains) Asker(ctx context.Context) (*ask.Asker, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return &ask.Asker{B: b, Gen: d.Gen, Loop: d.loop(), Infer: logic{d: d}, Docs: writings{d}}, nil
}

// loop runs models that work with tools, nil when there is no gateway to ask.
func (d *Domains) loop() agentloop.Runner {
	if d.Gen == nil {
		return nil
	}
	return agentloop.Loop{Gen: d.Gen}
}

// logic is Ask's port to what follows by logic, over the reasoner.
type logic struct {
	d *Domains
}

// Inferred lists what follows about an entity at a point.
func (l logic) Inferred(ctx context.Context, entityID string, at bitemporal.Point, limit int) ([]ask.Inference, error) {
	p, err := reasoner.PointOf(at.ValidAt, at.TxAt)
	if err != nil {
		return nil, err
	}
	got, err := l.d.Reasoner.Derived(ctx, scope.Of(ctx), entityID, p, limit)
	if errors.Is(err, reasoner.ErrTooMuch) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]ask.Inference, len(got))
	for i, x := range got {
		out[i] = ask.Inference{ID: x.Subject + " " + x.Relation + " " + x.Object, Text: x.Text, Reason: x.Reason,
			FactIDs: x.FactIDs}
	}
	return out, nil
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
		return review.Source{}, fmt.Errorf("%w: %s", fault.ErrNotFound, id)
	}
	if err != nil {
		return review.Source{}, err
	}
	if doc.Body == "" {
		return review.Source{}, review.ErrNoText
	}
	return review.Source{Title: doc.Title, Body: doc.Body, Revision: doc.Revision,
		About: knowledge.AboutDocument(doc)}, nil
}

// searchRegistry is search's Registry port over the registry store.
type searchRegistry struct {
	St *store.Store
}

// Schema reads the latest ontology of the context's scope as search reads it.
func (s searchRegistry) Schema(ctx context.Context) (*search.Schema, error) {
	st, err := s.St.For(ctx, scope.Of(ctx))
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
	return search.NewSchema(o.VersionString(), ontoview.ClassList(o), ontoview.View{O: o}.Properties())
}
