// The ABox half of validate_all (validate.check_abox and export.kb_graph) over a world's knowledge domain, as the
// registry's ABox port: entities typed with an active class and no disjoint pair, committed facts in domain and
// range, well-typed values, one current value for a functional property, unique keys, resolvable evidence and no
// reviewer-rejected fact committed, and the instance graph SHACL runs over.

package pipeline

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// evalDay is the day on which an evaluation asks what holds. It is fixed, after every document of the gold sets, so
// that a score does not depend on the day of the run.
const evalDay = "2026-12-31"

// abox is a world as the registry's ABox port.
type abox struct {
	w *World
}

var _ registry.ABox = abox{}

// validate runs validate_all over a world and drops the violation list, as the results file does.
func validate(w *World) (M, error) {
	v, err := w.Reg.Validate(w.Ctx, abox{w}, true)
	if err != nil {
		return nil, err
	}
	counts := M{}
	for k, n := range v.Counts {
		counts[k] = n
	}
	return M{"version": v.Version, "counts": counts, "total": v.Total}, nil
}

// aboxState is what the checks read once.
type aboxState struct {
	ents    map[string]store.Row
	bodies  map[string]string
	evBy    map[string][]store.Row
	current map[[2]string]map[string]bool
	order   [][2]string
}

// load reads entities, document bodies and evidence.
func (a abox) load() (*aboxState, error) {
	st := &aboxState{ents: map[string]store.Row{}, bodies: map[string]string{}, evBy: map[string][]store.Row{},
		current: map[[2]string]map[string]bool{}}
	ents, err := a.w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		st.ents[store.Str(e, "id")] = e
	}
	docs, err := a.w.Library.List(a.w.Ctx, documents.Query{Body: true})
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		st.bodies[d.ID] = d.Body
	}
	ev, err := a.w.rows(knowledge.Evidence, expr.Eq("target_kind", "assertion"))
	if err != nil {
		return nil, err
	}
	for _, e := range ev {
		st.evBy[store.Str(e, "target_id")] = append(st.evBy[store.Str(e, "target_id")], e)
	}
	return st, nil
}

// CheckABox runs check_abox.
func (a abox) CheckABox(_ context.Context, o *registry.Ontology) ([]registry.Violation, error) {
	st, err := a.load()
	if err != nil {
		return nil, err
	}
	vs := entityChecks(st, o)
	rows, err := a.w.rows(knowledge.Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		more, err := a.factChecks(st, o, r)
		if err != nil {
			return nil, err
		}
		vs = append(vs, more...)
	}
	for _, k := range st.order {
		if p := o.Properties[k[1]]; p.Cardinality == "one" && len(st.current[k]) > 1 {
			vs = append(vs, registry.Violation{Check: "cardinality", Target: k[0],
				Detail: fmt.Sprintf("%d current values for functional %s", len(st.current[k]), p.Label)})
		}
	}
	return append(vs, keyChecks(st, o, rows)...), nil
}

// entityChecks types every entity.
func entityChecks(st *aboxState, o *registry.Ontology) []registry.Violation {
	var vs []registry.Violation
	for _, e := range st.ents {
		cid := o.Resolve(store.Str(e, "class_id"))
		c := o.Classes[cid]
		if c == nil || c.Status != "accepted" {
			vs = append(vs, registry.Violation{Check: "tbox_refs", Target: store.Str(e, "id"),
				Detail: "entity " + store.Str(e, "name") + " has no active class"})
			continue
		}
		chain := append([]string{cid}, o.Ancestors(cid)...)
		for _, x := range chain {
			for _, d := range o.Classes[x].DisjointWith {
				if slices.Contains(chain, d) {
					vs = append(vs, registry.Violation{Check: "disjoint", Target: store.Str(e, "id"),
						Detail: store.Str(e, "name") + " is typed with disjoint classes"})
					break
				}
			}
		}
	}
	return vs
}

// factChecks checks one committed fact.
func (a abox) factChecks(st *aboxState, o *registry.Ontology, r store.Row) ([]registry.Violation, error) {
	id := store.Str(r, "id")
	viol := func(check, detail string) registry.Violation {
		return registry.Violation{Check: check, Target: id, Detail: detail}
	}
	p := o.Properties[o.Resolve(store.Str(r, "property_id"))]
	s := st.ents[store.Str(r, "subject_id")]
	if p == nil || p.Status != "accepted" || s == nil {
		return []registry.Violation{viol("tbox_refs", "assertion references a missing property or entity")}, nil
	}
	var vs []registry.Violation
	if !o.IsA(o.Resolve(store.Str(s, "class_id")), p.Domain) {
		vs = append(vs, viol("domain", store.Str(s, "name")+" is not in the domain of "+p.Label))
	}
	vs = append(vs, valueChecks(st, o, p, r, viol)...)
	st.noteCurrent(r, p.ID)
	vs = append(vs, provenanceChecks(st, r, viol)...)
	if store.Bool(r, "locked") {
		return vs, nil
	}
	items, err := a.w.Rv.Store().Rows(a.w.Ctx, review.Items, store.Query{Where: expr.And(expr.Eq("target_id", id),
		expr.Eq("status", "rejected"))})
	if err != nil {
		return nil, err
	}
	if len(items) > 0 {
		vs = append(vs, viol("human_locks", "a fact rejected by a reviewer is committed"))
	}
	return vs, nil
}

// noteCurrent records the value of a fact that holds on evalDay, for the cardinality check.
func (st *aboxState) noteCurrent(r store.Row, pid string) {
	if store.Str(r, "assertion_status") != "asserted" || !holdsNow(r) || store.Str(r, "valid_from") > evalDay {
		return
	}
	k := [2]string{store.Str(r, "subject_id"), pid}
	if st.current[k] == nil {
		st.current[k] = map[string]bool{}
		st.order = append(st.order, k)
	}
	v := store.Str(r, "object_id")
	if v == "" {
		v = store.Str(r, "value_norm")
	}
	st.current[k][v] = true
}

// provenanceChecks checks that a fact has evidence and that every span resolves to its quote.
func provenanceChecks(st *aboxState, r store.Row, viol func(string, string) registry.Violation) []registry.Violation {
	var vs []registry.Violation
	evs := st.evBy[store.Str(r, "id")]
	if len(evs) == 0 {
		vs = append(vs, viol("provenance", "no evidence span"))
	}
	for _, e := range evs {
		body, ok := st.bodies[store.Str(e, "doc_id")]
		s0, e0 := int(store.Int(e, "start")), int(store.Int(e, "end"))
		if !ok || s0 < 0 || e0 > len(body) || s0 > e0 || body[s0:e0] != store.Str(e, "quote") {
			vs = append(vs, viol("provenance", "evidence span does not resolve to its quote"))
		}
	}
	return vs
}

// valueChecks checks a fact's object or value against the property's range.
func valueChecks(st *aboxState, o *registry.Ontology, p *registry.PropertyDef, r store.Row,
	viol func(string, string) registry.Violation) []registry.Violation {
	var vs []registry.Violation
	if p.Kind == "object" {
		ob := st.ents[store.Str(r, "object_id")]
		if ob == nil || !o.IsA(o.Resolve(store.Str(ob, "class_id")), p.Range) {
			label := p.Range
			if c := o.Classes[p.Range]; c != nil {
				label = c.Label
			}
			vs = append(vs, viol("range", "object of "+p.Label+" is not a "+label))
		}
		return vs
	}
	dtArg := p.Range
	if dtArg == "string" {
		dtArg = ""
	}
	dtype, _ := knowledge.Normalize(r["value"], dtArg)
	if p.Range != "string" && !knowledge.Compatible(p.Range, dtype) {
		vs = append(vs, viol("datatype", fmt.Sprintf("%s: %v is not %s", p.Label, r["value"], p.Range)))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, store.Str(r, "value_norm")) {
		vs = append(vs, viol("enum", p.Label+": "+store.Str(r, "value_norm")+" not allowed"))
	}
	return vs
}

// keyChecks finds key values two entities share.
func keyChecks(st *aboxState, o *registry.Ontology, committed []store.Row) []registry.Violation {
	var vs []registry.Violation
	for _, c := range o.ActiveClasses() {
		if c.Key == nil || *c.Key == "" {
			continue
		}
		seen := map[string]string{}
		for _, a := range committed {
			if store.Str(a, "property_id") != *c.Key || store.Str(a, "assertion_status") != "asserted" {
				continue
			}
			sid := store.Str(a, "subject_id")
			if st.ents[sid] == nil {
				continue
			}
			v := store.Str(a, "value_norm")
			if other, ok := seen[v]; !ok {
				seen[v] = sid
			} else if other != sid {
				vs = append(vs, registry.Violation{Check: "identity", Target: sid,
					Detail: "key " + v + " shared with " + other})
			}
		}
	}
	return vs
}

// Graph is the instance graph SHACL runs over (export.kb_graph).
func (a abox) Graph(_ context.Context, o *registry.Ontology) (*rdf.Graph, error) {
	g := registry.Bind(rdf.NewGraph())
	ents, err := a.w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, e := range ents {
		id := store.Str(e, "id")
		in[id] = true
		cid := o.Resolve(store.Str(e, "class_id"))
		if _, ok := o.Classes[cid]; !ok {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			g.Add(rdf.I(rdf.RES+id), rdf.I(rdf.RDF+"type"), registry.IRI(c))
		}
		g.Add(rdf.I(rdf.RES+id), rdf.I(rdf.RDFS+"label"), rdf.L(store.Str(e, "name")))
	}
	rows, err := a.w.rows(knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.Eq("assertion_status", "asserted")))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		p := o.Properties[o.Resolve(store.Str(r, "property_id"))]
		sid := store.Str(r, "subject_id")
		if p == nil || p.Status != "accepted" || !in[sid] || !holdsNow(r) {
			continue
		}
		if p.Kind == "object" {
			if ob := store.Str(r, "object_id"); in[ob] {
				g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), rdf.I(rdf.RES+ob))
			}
			continue
		}
		g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), literal(store.Str(r, "value_norm"), p.Range))
	}
	return g, nil
}

// xsdOf is the XSD datatype of a data range ("" for a plain string literal).
var xsdOf = map[string]string{"number": "decimal", "integer": "integer", "date": "date", "boolean": "boolean"}

// literal is the literal the export writes for a value.
func literal(v, rng string) rdf.Term {
	if rng == "integer" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return rdf.Int(n)
		}
		return rdf.L(v)
	}
	if dt := xsdOf[rng]; dt != "" {
		return rdf.Typed(v, rdf.XSD+dt)
	}
	return rdf.L(v)
}
