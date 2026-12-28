// What the registry's exports say besides the ontology: the instances in standard terms, with their review state.

package core

import (
	"cmp"
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// instances is the export extras behind alignment: the instance formats.
type instances struct {
	d *Domains
}

var _ registry.Extras = (*instances)(nil)

// ReviewTags returns the review tags of classes and properties.
func (x *instances) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	return review.RegistryExtras{Review: x.d.Review}.ReviewTags(ctx)
}

// AddMappings writes nothing: alignment writes the mappings.
func (x *instances) AddMappings(context.Context, *rdf.Graph, *registry.Ontology, string) error {
	return nil
}

// ExportData writes the instance graph restated in standard terms, as Turtle or JSON-LD.
func (x *instances) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	withReview bool) (string, error) {
	kb, err := (&abox{d: x.d}).Graph(ctx, o)
	if err != nil {
		return "", err
	}
	rows, err := x.mappings(ctx, mappings)
	if err != nil {
		return "", err
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return "", err
	}
	g := align.Restate(kb, reg, rows)
	if withReview {
		if err := x.review(ctx, g); err != nil {
			return "", err
		}
	}
	if format == "instances" {
		return cmp.Or(g.Turtle(), "\n"), nil
	}
	return rdf.JSONLD(g)
}

// mappings reads the mapping rows an export carries.
func (x *instances) mappings(ctx context.Context, mappings string) ([]align.Mapping, error) {
	if mappings == "none" {
		return nil, nil
	}
	a, err := x.d.Aligner.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	if mappings == "all" {
		return a.Mappings(ctx, "accepted", "suggested")
	}
	return a.Mappings(ctx, "accepted")
}

// review says on every entity of the graph what review state it is in (instance_review).
func (x *instances) review(ctx context.Context, g *rdf.Graph) error {
	k, err := x.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return err
	}
	tags, err := x.tags(ctx)
	if err != nil {
		return err
	}
	typ := rdf.I(rdf.RDF + "type")
	annotate(g, ents, tags, func(id string) (rdf.Term, bool) {
		u := rdf.I(rdf.RES + id)
		return u, len(g.Objects(u, typ)) > 0
	})
	return nil
}

// tags reads the review tag rows by their target.
func (x *instances) tags(ctx context.Context) (map[string]store.Row, error) {
	r, err := x.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{})
	if err != nil {
		return nil, err
	}
	tags := map[string]store.Row{}
	for _, t := range rows {
		tags[store.Str(t, "target_id")] = t
	}
	return tags, nil
}

// annotate writes the review state of every row (an entity or a fact) that node finds in the graph.
func annotate(g *rdf.Graph, rows []store.Row, tags map[string]store.Row, node func(id string) (rdf.Term, bool)) {
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	first := true
	for _, e := range rows {
		u, ok := node(store.Str(e, "id"))
		if !ok {
			continue
		}
		if first {
			registry.ReviewVocabulary(g)
			first = false
		}
		t, ok := tags[store.Str(e, "id")]
		tag := registry.TagOf(store.Str(e, "id"), store.Str(e, "origin"), store.Str(e, "status"), nil)
		if ok {
			tag = store.Str(t, "tag")
		}
		g.Add(u, rev("status"), rev(tag))
		if ok && store.Str(t, "by") != "" {
			g.Add(u, rev("reviewedBy"), rdf.L(store.Str(t, "by")))
		}
		if ok && store.Str(t, "at") != "" {
			g.Add(u, rev("reviewedAt"), rdf.DateTime(store.Str(t, "at")))
		}
	}
}
