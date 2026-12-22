// Validating: the instance data of a scope, with everything that follows from it, against SHACL shapes. The data and
// the ontology's shapes come from the registry's exports. Domains and ranges of the ontology are not used to derive
// types here, because an entity would then get the very class the shapes ask it to have.

package reasoner

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"connectrpc.com/connect"

	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-core/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-core/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-core/internal/reasoner/shacl"
	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

const (
	maxTriples = 200_000
	maxShapes  = 1 << 20
	maxResults = 1000
	rdfType    = rdf.RDF + "type"
	rdfsLabel  = rdf.RDFS + "label"
)

// shapePrefixes are known in the caller's shapes without declaring them. They stay on one line, so that the lines in
// messages are the caller's.
const shapePrefixes = "@prefix sh: <" + rdf.SH + "> . @prefix ont: <" + rdf.ONT + "> . @prefix id: <" + rdf.RES +
	"> . @prefix xsd: <" + rdf.XSD + "> . @prefix rdf: <" + rdf.RDF + "> . @prefix rdfs: <" + rdf.RDFS +
	"> . @prefix owl: <" + rdf.OWL + "> . "

// Validate checks the instance data against the ontology's shapes and the caller's own.
func (s *Service) Validate(ctx context.Context, r *connect.Request[reasonerv1.ValidateRequest]) (
	*connect.Response[reasonerv1.ValidateResponse], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	stated, err := v.export(ctx, "instances")
	if err != nil {
		return nil, err
	}
	if stated.Len() > maxTriples {
		return nil, connect.NewError(connect.CodeResourceExhausted, fmt.Errorf(
			"the namespace has %d triples, and at most %d can be validated at once", stated.Len(), maxTriples))
	}
	v.meet(stated)
	c := &checking{v: v, m: r.Msg, stated: stated}
	return respond(c.run(ctx))
}

// export reads one of the registry's exports as a graph.
func (v *view) export(ctx context.Context, format string) (*rdf.Graph, error) {
	plain := false
	r, err := v.s.Registry.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Scope: v.scope(), At: v.at,
		Format: format, Mappings: "none", Review: &plain}))
	if err != nil {
		return nil, err
	}
	return rdf.ReadTurtle(string(r.Msg.GetBody()), "")
}

// checking is one validation: the view, the request, the data as stated and the data with what follows.
type checking struct {
	v             *view
	m             *reasonerv1.ValidateRequest
	stated        *rdf.Graph
	full          *rdf.Graph
	contradictory bool
}

// meet makes the entities of the data known by name.
func (v *view) meet(data *rdf.Graph) {
	for _, t := range data.Triples() {
		if id, ok := strings.CutPrefix(t.S.Value, rdf.RES); ok && t.P.Value == rdfsLabel {
			v.names.add(nodeTerm, id, t.O.Value)
		}
	}
}

// run validates and writes the answer.
func (c *checking) run(ctx context.Context) (*reasonerv1.ValidateResponse, error) {
	shapes, err := c.shapes(ctx)
	if err != nil {
		return nil, invalid(err)
	}
	only, err := c.only()
	if err != nil {
		return nil, invalid(err)
	}
	c.full = c.stated
	if !c.m.GetStatedOnly() {
		if err := c.reason(); err != nil {
			return nil, invalid(err)
		}
	}
	rep, err := shacl.Validate(ctx, c.full, shapes, only)
	if err != nil {
		return nil, invalid(err)
	}
	before := map[string]bool{}
	if !c.m.GetStatedOnly() && !rep.Conforms() {
		old, err := shacl.Validate(ctx, c.stated, shapes, only)
		if err != nil {
			return nil, invalid(err)
		}
		for _, r := range old.Results {
			before[fault(r)] = true
		}
	}
	out := &reasonerv1.ValidateResponse{Conforms: rep.Conforms(), Total: int32(len(rep.Results)),
		Shapes: int32(shapes.Len()), Checked: int32(rep.Focused), Inferred: int32(c.full.Len() - c.stated.Len()),
		Contradictory: c.contradictory}
	limit := min(limitOf(c.m.GetLimit(), 200), maxResults)
	for _, r := range rep.Results[:min(limit, len(rep.Results))] {
		w := c.result(r)
		w.AfterReasoning = !c.m.GetStatedOnly() && !before[fault(r)]
		out.Results = append(out.Results, w)
	}
	return out, nil
}

// fault says what a result is about, to find the same one in another report.
func fault(r shacl.Result) string {
	value := ""
	if r.Value != nil {
		value = fmt.Sprint(*r.Value)
	}
	return strings.Join([]string{r.Focus.Value, r.Path.String(), value, r.Component, r.Shape.Value}, "\x00")
}

// shapes reads the shapes to check: the ontology's, unless they are left out, and the caller's.
func (c *checking) shapes(ctx context.Context) (*shacl.Shapes, error) {
	g := rdf.NewGraph()
	if !c.m.GetOwnShapesOnly() {
		var err error
		if g, err = c.v.export(ctx, "shacl"); err != nil {
			return nil, err
		}
	}
	if text := c.m.GetShapes(); text != "" {
		if len(text) > maxShapes {
			return nil, fmt.Errorf("the shapes are longer than %d bytes", maxShapes)
		}
		own, err := rdf.ReadTurtle(shapePrefixes+text, "")
		if err != nil {
			return nil, fmt.Errorf("the shapes cannot be read: %w", err)
		}
		if err := c.adopt(g, own); err != nil {
			return nil, err
		}
	}
	return shacl.Parse(g)
}

// adopt adds the caller's shapes to the others, with every name replaced by the id it stands for. Blank nodes get
// names of their own.
func (c *checking) adopt(g, own *rdf.Graph) error {
	blank := map[rdf.Term]rdf.Term{}
	resolve := func(t rdf.Term) (rdf.Term, error) {
		if t.Kind == rdf.BNode {
			if _, ok := blank[t]; !ok {
				blank[t] = g.NewBNode()
			}
			return blank[t], nil
		}
		if t.Kind == rdf.Literal || len(own.About(t)) > 0 {
			return t, nil
		}
		return c.known(t)
	}
	for _, t := range own.Triples() {
		s, err := resolve(t.S)
		if err != nil {
			return err
		}
		o, err := resolve(t.O)
		if err != nil {
			return err
		}
		g.Add(s, t.P, o)
	}
	return nil
}

// known finds the element or entity an IRI of this scope names, other IRIs stay as they are.
func (c *checking) known(t rdf.Term) (rdf.Term, error) {
	space, kinds := rdf.ONT, []reasonerv1.TermKind{classTerm, relationTerm}
	name, ok := strings.CutPrefix(t.Value, rdf.ONT)
	if !ok {
		space, kinds = rdf.RES, []reasonerv1.TermKind{nodeTerm}
		if name, ok = strings.CutPrefix(t.Value, rdf.RES); !ok {
			return t, nil
		}
	}
	for _, k := range kinds {
		id, err := c.v.names.find(k, name)
		if err != nil {
			return t, err
		}
		if id != "" {
			return rdf.I(space + id), nil
		}
	}
	return t, fmt.Errorf("%w: nothing is called %q", ErrName, name)
}

// only is the filter for the entities the request names, nil when it names none.
func (c *checking) only() (func(rdf.Term) bool, error) {
	if len(c.m.GetNames()) == 0 {
		return nil, nil
	}
	keep := map[rdf.Term]bool{}
	for _, n := range c.m.GetNames() {
		id, err := c.v.names.find(nodeTerm, n)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, fmt.Errorf("%w: no entity is called %q", ErrName, n)
		}
		keep[rdf.I(rdf.RES+id)] = true
	}
	return func(t rdf.Term) bool { return keep[t] }, nil
}

// reason adds what follows to the data.
func (c *checking) reason() error {
	sts := make([]*reasonerv1.Statement, 0, len(c.v.sts)+c.stated.Len())
	for _, st := range c.v.sts {
		read := strings.HasPrefix(st.GetId(), "registry:")
		if read && (st.GetDomain() != nil || st.GetRange() != nil) {
			continue
		}
		sts = append(sts, st)
	}
	literals := map[string]rdf.Term{}
	for _, t := range c.stated.Triples() {
		if st := statementOf(t, literals); st != nil {
			sts = append(sts, st)
		}
	}
	for _, st := range c.v.sts {
		if p := st.GetPropertyAssertion(); p.GetLiteral() != nil {
			literals[engine.LiteralKey(p.GetLiteral())] = literalTerm(p.GetLiteral())
		}
	}
	m, err := engine.Build(sts)
	if err != nil {
		return err
	}
	c.contradictory = !m.Consistent()
	c.full = rdf.NewGraph()
	for _, t := range c.stated.Triples() {
		c.full.Add(t.S, t.P, t.O)
	}
	for f := range m.Facts() {
		addFact(c.full, f, literals)
	}
	return nil
}

// statementOf writes a triple of the data as a statement, and remembers its literal, nil for triples that say nothing
// about how entities relate.
func statementOf(t rdf.Triple, literals map[string]rdf.Term) *reasonerv1.Statement {
	s, entity := strings.CutPrefix(t.S.Value, rdf.RES)
	if !entity {
		return nil
	}
	if t.P.Value == rdfType {
		if class, ok := strings.CutPrefix(t.O.Value, rdf.ONT); ok {
			return engine.Typed(s, engine.Named(class))
		}
		return nil
	}
	p, ours := strings.CutPrefix(t.P.Value, rdf.ONT)
	if !ours {
		return nil
	}
	if t.O.Kind != rdf.Literal {
		return engine.Linked(s, p, strings.TrimPrefix(t.O.Value, rdf.RES))
	}
	l := &reasonerv1.Literal{Lexical: t.O.Value, Datatype: t.O.Datatype, Lang: t.O.Lang}
	if short, ok := strings.CutPrefix(l.GetDatatype(), rdf.XSD); ok {
		l.Datatype = "xsd:" + short
	}
	literals[engine.LiteralKey(l)] = t.O
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{
		PropertyAssertion: &reasonerv1.PropertyAssertion{Subject: s, Property: p,
			Object: &reasonerv1.PropertyAssertion_Literal{Literal: l}}}}
}

// literalTerm writes a literal of a statement as a term. Its datatype may be short, as in xsd:date.
func literalTerm(l *reasonerv1.Literal) rdf.Term {
	t := rdf.Term{Kind: rdf.Literal, Value: l.GetLexical(), Lang: l.GetLang(), Datatype: l.GetDatatype()}
	if short, ok := strings.CutPrefix(t.Datatype, "xsd:"); ok {
		t.Datatype = rdf.XSD + short
	}
	if t.Datatype == rdf.XSD+"string" {
		t.Datatype = ""
	}
	return t
}

// addFact adds what follows between named terms to the data.
func addFact(g *rdf.Graph, f engine.Fact, literals map[string]rdf.Term) {
	switch {
	case f.Relation == engine.IsA:
		g.Add(rdf.I(rdf.ONT+f.Subject), rdf.I(rdf.RDFS+"subClassOf"), rdf.I(rdf.ONT+f.Object))
	case f.Relation == engine.InstanceOf:
		g.Add(rdf.I(rdf.RES+f.Subject), rdf.I(rdfType), rdf.I(rdf.ONT+f.Object))
	case f.Every || f.Relation == engine.SameAs:
	default:
		o, ok := literals[f.Object]
		if !ok {
			o = rdf.I(rdf.RES + f.Object)
		}
		g.Add(rdf.I(rdf.RES+f.Subject), rdf.I(rdf.ONT+f.Relation), o)
	}
}

// iriRef finds the IRIs in a message.
var iriRef = regexp.MustCompile(`<([^<>]*)>`)

// result writes a result with the names people know.
func (c *checking) result(r shacl.Result) *reasonerv1.ValidationResult {
	component := strings.TrimSuffix(strings.TrimPrefix(r.Component, rdf.SH), "ConstraintComponent")
	out := &reasonerv1.ValidationResult{Focus: shortTerm(r.Focus), FocusLabel: c.label(r.Focus.Value),
		Path: r.Path.Words(shortTerm), Component: component, Severity: r.Severity}
	if short, ok := strings.CutPrefix(r.Severity, rdf.SH); ok {
		out.Severity = strings.ToLower(short)
	}
	if r.Shape.Kind == rdf.IRI {
		out.Shape = shortTerm(r.Shape)
	}
	said := iriRef.ReplaceAllStringFunc(r.Message, func(m string) string { return c.label(m[1 : len(m)-1]) })
	if r.Path != nil {
		said = r.Path.Words(func(t rdf.Term) string { return c.label(t.Value) }) + ": " + said
	}
	if r.Value != nil {
		out.Value = shortTerm(*r.Value)
		shown := out.Value
		if r.Value.Kind == rdf.Literal {
			shown = strconv.Quote(shown)
		} else {
			shown = c.label(r.Value.Value)
		}
		if *r.Value != r.Focus {
			said += " (" + shown + ")"
		}
	}
	out.Text = out.FocusLabel + ": " + said
	return out
}

// shortTerm writes a term as an id where it has one.
func shortTerm(t rdf.Term) string {
	for _, space := range []string{rdf.RES, rdf.ONT} {
		if id, ok := strings.CutPrefix(t.Value, space); ok && t.Kind == rdf.IRI {
			return id
		}
	}
	return t.Value
}

// label is what people call the term of an IRI.
func (c *checking) label(iri string) string {
	id := shortTerm(rdf.I(iri))
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		if l := c.v.names.labels[k][id]; l != "" {
			return l
		}
	}
	return id
}
