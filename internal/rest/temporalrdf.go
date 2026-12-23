// The version log as RDF (export.py's kb_history_graph and schema_history_graph) and the statement a snapshot is
// read with: every version of every fact is a reified rdf:Statement, every version of a class or property a
// bt:ElementVersion, each with both of its intervals. A missing bt:validTo or bt:txTo means the interval is open.

package rest

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/rdf"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// allVersions is a limit no version log reaches.
const allVersions = 10_000_000

// bt is a term of the bitemporal vocabulary.
func bt(name string) rdf.Term { return rdf.I(rdf.BT + name) }

// intervals writes both intervals of a version and who made it.
func intervals(g *rdf.Graph, u rdf.Term, v store.Row) {
	for _, k := range [][2]string{{"valid_from", "validFrom"}, {"valid_to", "validTo"}, {"tx_from", "txFrom"},
		{"tx_to", "txTo"}} {
		if at := store.Str(v, k[0]); at != "" {
			g.Add(u, bt(k[1]), rdf.TimeLiteral(at))
		}
	}
	g.Add(u, rdf.I(rdf.PROV+"wasAttributedTo"), rdf.L(loose.Show(v["author_kind"])+":"+loose.Show(v["author"])))
}

// factObject is the object of a fact version: an entity, or its value typed by the property's range.
func factObject(o *registry.Ontology, d map[string]any) (rdf.Term, bool) {
	if id := loose.String(d["object_id"]); id != "" {
		return rdf.I(rdf.RES + id), true
	}
	if d["value_norm"] == nil {
		return rdf.Term{}, false
	}
	p, ok := o.Get(o.Resolve(loose.String(d["property_id"]))).(*registry.PropertyDef)
	if ok && p != nil && p.Kind == "data" {
		return literalOf(p.Range, loose.String(d["value_norm"])), true
	}
	return rdf.L(loose.String(d["value_norm"])), true
}

// factVersion writes one version of a fact as a statement.
func factVersion(g *rdf.Graph, o *registry.Ontology, v store.Row) {
	d, u := store.Map(v, "data"), rdf.I(rdf.RES+store.Str(v, "vid"))
	obj, ok := factObject(o, d)
	if !ok || loose.String(d["subject_id"]) == "" {
		return
	}
	pid := o.Resolve(loose.String(d["property_id"]))
	if pid == "" {
		pid = loose.String(d["property_id"])
	}
	typ := rdf.I(rdf.RDF + "type")
	g.Add(u, typ, rdf.I(rdf.RDF+"Statement"))
	g.Add(u, typ, bt("FactVersion"))
	g.Add(u, rdf.I(rdf.RDF+"subject"), rdf.I(rdf.RES+loose.String(d["subject_id"])))
	g.Add(u, rdf.I(rdf.RDF+"predicate"), registry.IRI(pid))
	g.Add(u, rdf.I(rdf.RDF+"object"), obj)
	g.Add(u, bt("versionOf"), rdf.I(rdf.RES+store.Str(v, "id")))
	intervals(g, u, v)
	g.Add(u, bt("state"), rdf.L(loose.Show(d["status"])))
	g.Add(u, bt("assertionStatus"), rdf.L(loose.Show(d["assertion_status"])))
	if c, ok := d["confidence"].(float64); ok {
		g.Add(u, bt("confidence"), rdf.Typed(strconv.FormatFloat(c, 'f', -1, 64), rdf.XSD+"double"))
	}
	if r := store.Str(v, "reason"); r != "" {
		g.Add(u, bt("reason"), rdf.L(r))
	}
	if p := store.Str(v, "prev_vid"); p != "" {
		g.Add(u, bt("previousVersion"), rdf.I(rdf.RES+p))
	}
}

// factHistory writes every version of every fact, and returns the open version of each fact by the fact's id.
func (g *API) factHistory(ctx context.Context, out *rdf.Graph) (map[string]rdf.Term, error) {
	reg, err := g.D.Reg(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(live(ctx), "")
	if err != nil {
		return nil, err
	}
	k, err := g.D.K(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := k.Store().Range(ctx, store.Window{Kind: "assertions", Limit: allVersions})
	if err != nil {
		return nil, err
	}
	for _, p := range []string{"validFrom", "validTo", "txFrom", "txTo"} {
		out.Add(bt(p), rdf.I(rdf.RDF+"type"), rdf.I(rdf.OWL+"DatatypeProperty"))
	}
	open := map[string]rdf.Term{}
	for _, v := range vs {
		factVersion(out, o, v)
		if u := rdf.I(rdf.RES + store.Str(v, "vid")); store.Str(v, "tx_to") == "" &&
			out.Has(u, rdf.I(rdf.RDF+"type"), bt("FactVersion")) {
			open[store.Str(v, "id")] = u
		}
	}
	return open, nil
}

// schemaHistory writes every version of every class and property.
func (g *API) schemaHistory(ctx context.Context, out *rdf.Graph) error {
	reg, err := g.D.Reg(ctx)
	if err != nil {
		return err
	}
	for _, kind := range []string{"class", "property"} {
		vs, err := reg.St.Range(ctx, store.Window{Kind: kind, Limit: allVersions})
		if err != nil {
			return err
		}
		for _, v := range vs {
			elementVersion(out, kind, v)
		}
	}
	return nil
}

// elementVersion writes one version of a class or property.
func elementVersion(g *rdf.Graph, kind string, v store.Row) {
	d := store.Map(v, "data")
	u := registry.IRI(store.Str(v, "id") + "/v/" + store.Str(v, "vid"))
	g.Add(u, rdf.I(rdf.RDF+"type"), bt("ElementVersion"))
	g.Add(u, bt("versionOf"), registry.IRI(store.Str(v, "id")))
	g.Add(u, rdf.I(rdf.RDFS+"label"), rdf.L(loose.String(d["label"])))
	g.Add(u, bt("state"), rdf.L(loose.Show(d["status"])))
	if s := loose.String(d["definition"]); s != "" {
		g.Add(u, rdf.I(rdf.SKOS+"definition"), rdf.L(s))
	}
	if p := loose.String(d["parent"]); kind == "class" && p != "" {
		g.Add(u, rdf.I(rdf.RDFS+"subClassOf"), registry.IRI(p))
	}
	if kind == "property" {
		rng := registry.Datatype(loose.String(d["range"]))
		if d["kind"] == "object" {
			rng = registry.IRI(loose.String(d["range"]))
		}
		g.Add(u, rdf.I(rdf.RDFS+"domain"), registry.IRI(loose.String(d["domain"])))
		g.Add(u, rdf.I(rdf.RDFS+"range"), rng)
	}
	intervals(g, u, v)
}

// exportHistory answers GET /temporal/export: the whole bitemporal knowledge base as Turtle, with the review state
// of each fact on its current version. Turtle is also valid TriG, so both formats get the same text.
func (g *API) exportHistory(c *call) (any, error) {
	out := registry.Bind(rdf.NewGraph())
	if err := g.schemaHistory(c.ctx, out); err != nil {
		return nil, err
	}
	open, err := g.factHistory(c.ctx, out)
	if err != nil {
		return nil, err
	}
	k, err := g.D.K(c.ctx)
	if err != nil {
		return nil, err
	}
	facts, err := k.Store().Rows(c.ctx, knowledge.Assertions, store.Query{
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	tags, err := (&instances{d: g.D}).tags(c.ctx)
	if err != nil {
		return nil, err
	}
	annotate(out, facts, tags, func(id string) (rdf.Term, bool) { u, ok := open[id]; return u, ok })
	return &Raw{Media: "text/turtle", Body: out.Turtle()}, nil
}

// snapshotQuery answers GET /temporal/query: the statement a snapshot is read with, and one version as an example.
func (g *API) snapshotQuery(c *call) (any, error) {
	va, err := bitemporal.NormTime(c.q("valid_at", "2026-05-01"))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	ta, err := bitemporal.NormTime(c.q("tx_at", "2026-06-05T00:00:00+00:00"))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	k, err := g.D.K(c.ctx)
	if err != nil {
		return nil, err
	}
	vs, err := k.Store().Range(c.ctx, store.Window{Kind: "assertions", Limit: 1})
	if err != nil {
		return nil, err
	}
	var example any
	if len(vs) > 0 {
		example = vs[0]
	}
	s := scoped(c.ctx)
	return map[string]any{"query": k.Store().ExplainSnapshot("assertions", va, ta), "example_version": example,
		"store": map[string]any{"engine": k.Store().DB().Engine(), "tenant": s.Tenant, "namespace": s.Namespace}}, nil
}
