// The in-process ports between domains that no domain package provides itself: what the knowledge layer does
// when the document store changes, search's Registry over the registry, and alerts' Team over the review domain. Each
// binds to the scope the context carries.

package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/ports/documents"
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
	return &ask.Asker{B: b, Gen: d.Gen}, nil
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
