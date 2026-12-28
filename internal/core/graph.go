// The knowledge base as an RDF graph, and SPARQL over it at one point in time.

package core

import (
	"context"
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/sparql"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Graph is kb_graph: committed, asserted facts that hold now, with every entity typed with its class and all its
// ancestors.
func (a *abox) Graph(ctx context.Context, o *registry.Ontology) (*rdf.Graph, error) {
	data, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	g := registry.Bind(rdf.NewGraph())
	typ, lab := rdf.I(rdf.RDF+"type"), rdf.I(rdf.RDFS+"label")
	for _, id := range data.order {
		e := data.ents[id]
		cid := o.Resolve(store.Str(e, "class_id"))
		if c, ok := o.Get(cid).(*registry.ClassDef); !ok || c == nil {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			g.Add(rdf.I(rdf.RES+id), typ, registry.IRI(c))
		}
		g.Add(rdf.I(rdf.RES+id), lab, rdf.L(store.Str(e, "name")))
	}
	for _, f := range data.facts {
		addFact(ctx, g, o, data, f)
	}
	return g, nil
}

// addFact adds one fact to the instance graph when it is asserted, holds now and names live terms.
func addFact(ctx context.Context, g *rdf.Graph, o *registry.Ontology, data *aboxData, f store.Row) {
	if store.Str(f, "assertion_status") != "asserted" || !store.Holds(ctx, f, "") {
		return
	}
	p := activeProperty(o, store.Str(f, "property_id"))
	sid := store.Str(f, "subject_id")
	if _, ok := data.ents[sid]; p == nil || !ok {
		return
	}
	if p.Kind == "object" {
		if _, ok := data.ents[store.Str(f, "object_id")]; ok {
			g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), rdf.I(rdf.RES+store.Str(f, "object_id")))
		}
		return
	}
	g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), literalOf(p.Range, store.Str(f, "value_norm")))
}

// literalOf types a normalised value by the property's range.
func literalOf(rng, v string) rdf.Term {
	switch rng {
	case "integer":
		if n, err := strconv.Atoi(v); err == nil {
			return rdf.Int(n)
		}
	case "number":
		return rdf.Typed(v, rdf.XSD+"decimal")
	case "date":
		return rdf.Typed(v, rdf.XSD+"date")
	case "boolean":
		return rdf.Typed(v, rdf.XSD+"boolean")
	}
	return rdf.L(v)
}

// queryData loads what a question reads: the facts that hold at the viewed point and, with history, every version of
// every fact as a statement with both of its intervals.
func (d *Domains) queryData(ctx context.Context, history bool) (*sparql.Data, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	kb, err := (&abox{d: d}).Graph(ctx, o)
	if err != nil {
		return nil, err
	}
	if !history {
		return sparql.Load(ctx, kb)
	}
	versions := registry.Bind(rdf.NewGraph())
	if _, err := d.factHistory(ctx, versions); err != nil {
		return nil, err
	}
	return sparql.Load(ctx, kb, versions)
}

// SPARQL answers one question over the viewed point. With history it also reads every version of every fact.
func (d *Domains) SPARQL(ctx context.Context, query string, history bool) (*sparql.Answer, error) {
	data, err := d.queryData(ctx, history)
	if err != nil {
		return nil, err
	}
	return data.Query(ctx, query)
}
