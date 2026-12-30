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

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/shacl"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
		return nil, fault.TooLarge("the namespace has %d triples, and at most %d can be validated at once",
			stated.Len(),
			maxTriples)
	}
	v.meet(stated)
	c := &checking{v: v, m: r.Msg, stated: stated}
	return rpc.Reply(c.run(ctx))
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
func (c *checking) run(ctx context.Context) (_ *reasonerv1.ValidateResponse, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "validate")
	defer func() { done(err) }()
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
			before[faultOf(r)] = true
		}
	}
	out := &reasonerv1.ValidateResponse{Conforms: rep.Conforms(), Total: int32(len(rep.Results)),
		Shapes: int32(shapes.Len()), Checked: int32(rep.Focused), Inferred: int32(c.full.Len() - c.stated.Len()),
		Contradictory: c.contradictory}
	limit := min(limitOf(c.m.GetLimit(), 200), maxResults)
	for _, r := range rep.Results[:min(limit, len(rep.Results))] {
		w := c.result(r)
		w.AfterReasoning = !c.m.GetStatedOnly() && !before[faultOf(r)]
		out.Results = append(out.Results, w)
	}
	return out, nil
}

// faultOf says what a result is about, to find the same one in another report.
func faultOf(r shacl.Result) string {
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

// classPlaces and relationPlaces are the predicates whose objects are classes, and those whose objects are relations or
// paths of relations.
var (
	classPlaces = map[string]bool{rdf.SH + "class": true, rdf.SH + "targetClass": true, rdfType: true,
		rdf.RDFS + "subClassOf": true}
	relationPlaces = map[string]bool{rdf.SH + "path": true, rdf.SH + "inversePath": true,
		rdf.SH + "alternativePath": true, rdf.SH + "zeroOrMorePath": true, rdf.SH + "oneOrMorePath": true,
		rdf.SH + "zeroOrOnePath": true, rdf.SH + "equals": true, rdf.SH + "disjoint": true, rdf.SH + "lessThan": true,
		rdf.SH + "lessThanOrEquals": true, rdf.SH + "ignoredProperties": true, rdf.SH + "targetSubjectsOf": true,
		rdf.SH + "targetObjectsOf": true}
)

// relationLists finds the blank nodes of the lists whose members are relations or paths.
func relationLists(g *rdf.Graph) map[rdf.Term]bool {
	out := map[rdf.Term]bool{}
	var walk func(n rdf.Term)
	walk = func(n rdf.Term) {
		if n.Kind != rdf.BNode || out[n] {
			return
		}
		out[n] = true
		for _, t := range g.About(n) {
			walk(t.O)
		}
	}
	for _, t := range g.Triples() {
		if relationPlaces[t.P.Value] {
			walk(t.O)
		}
	}
	return out
}

// adopt adds the caller's shapes to the others, with every name replaced by the id it stands for. Blank nodes get
// names of their own.
func (c *checking) adopt(g, own *rdf.Graph) error {
	blank, lists := map[rdf.Term]rdf.Term{}, relationLists(own)
	resolve := func(t rdf.Term, kinds ...reasonerv1.TermKind) (rdf.Term, error) {
		if t.Kind == rdf.BNode {
			if _, ok := blank[t]; !ok {
				blank[t] = g.NewBNode()
			}
			return blank[t], nil
		}
		if t.Kind == rdf.Literal || len(own.About(t)) > 0 {
			return t, nil
		}
		return c.known(t, kinds)
	}
	for _, t := range own.Triples() {
		s, err := resolve(t.S)
		if err != nil {
			return err
		}
		kinds := []reasonerv1.TermKind{classTerm, relationTerm}
		switch {
		case classPlaces[t.P.Value]:
			kinds = kinds[:1]
		case relationPlaces[t.P.Value] || lists[t.S] && t.P.Value == rdf.RDF+"first":
			kinds = kinds[1:]
		}
		o, err := resolve(t.O, kinds...)
		if err != nil {
			return err
		}
		g.Add(s, t.P, o)
	}
	return nil
}

// known finds the element or entity an IRI of this scope names, other IRIs stay as they are. kinds are the kinds of
// element that its place in the shapes allows.
func (c *checking) known(t rdf.Term, kinds []reasonerv1.TermKind) (rdf.Term, error) {
	if name, ok := strings.CutPrefix(t.Value, rdf.RES); ok {
		id, err := c.v.names.find(nodeTerm, name)
		if err == nil && id == "" {
			err = fmt.Errorf("%w: nothing is called %q", errName, name)
		}
		return rdf.I(rdf.RES + id), err
	}
	name, ok := strings.CutPrefix(t.Value, rdf.ONT)
	if !ok {
		return t, nil
	}
	id, err := c.element(c.v.names.element(name, kinds...), kinds)
	return rdf.I(rdf.ONT + id), err
}

// element finds the class or relation of a name. An id wins over a label, and a label that a class and a relation share
// is an error where both could be meant.
func (c *checking) element(name string, kinds []reasonerv1.TermKind) (string, error) {
	for _, k := range kinds {
		if c.v.names.known(k, name) {
			return name, nil
		}
	}
	var ids []string
	for _, k := range kinds {
		id, err := c.v.names.find(k, name)
		if err != nil {
			return "", err
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], nil
	case len(ids) > 1:
		return "", fmt.Errorf("%w: %q is the class %s and the relation %s, use the id", errName, name, ids[0], ids[1])
	case len(kinds) > 1:
		return "", fmt.Errorf("%w: nothing is called %q", errName, name)
	}
	among := map[reasonerv1.TermKind]string{classTerm: "classes", relationTerm: "relations"}[kinds[0]]
	return "", fmt.Errorf("%w: nothing is called %q among the %s", errName, name, among)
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
			return nil, fmt.Errorf("%w: no entity is called %q", errName, n)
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
	w := &written{terms: map[string]rdf.Term{}, value: map[string]string{}, own: map[[2]string]rdf.Term{},
		said: map[[3]string]bool{}}
	for _, t := range c.stated.Triples() {
		if st := w.statementOf(t); st != nil {
			sts = append(sts, st)
		}
	}
	for _, st := range c.v.sts {
		if p := st.GetPropertyAssertion(); p.GetLiteral() != nil {
			w.literal(p.GetLiteral(), literalTerm(p.GetLiteral()))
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
		w.addFact(c.full, f)
	}
	return nil
}

// written remembers how the data writes what the engine only knows by name: the terms that are no entities, and for the
// literals, by subject and value, how a subject writes a value and which of its links to values are stated.
type written struct {
	terms map[string]rdf.Term
	value map[string]string
	own   map[[2]string]rdf.Term
	said  map[[3]string]bool
}

// literal remembers a literal's term and value and returns the value.
func (w *written) literal(l *reasonerv1.Literal, t rdf.Term) string {
	name, value := engine.LiteralKey(l), engine.ValueKey(l)
	if _, ok := w.terms[name]; !ok {
		w.terms[name], w.value[name] = t, value
	}
	return value
}

// name is what the engine calls a node: the id of an entity, else a name that no id is.
func (w *written) name(t rdf.Term) string {
	if id, ok := strings.CutPrefix(t.Value, rdf.RES); ok && t.Kind == rdf.IRI {
		return id
	}
	name := "<" + t.Value + ">"
	if t.Kind == rdf.BNode {
		name = "_:" + name
	}
	w.terms[name] = t
	return name
}

// term is the term of a name.
func (w *written) term(name string) rdf.Term {
	if t, ok := w.terms[name]; ok {
		return t
	}
	return rdf.I(rdf.RES + name)
}

// statementOf writes a triple of the data as a statement, nil for triples that say nothing about how entities relate.
func (w *written) statementOf(t rdf.Triple) *reasonerv1.Statement {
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
		return engine.Linked(s, p, w.name(t.O))
	}
	l := &reasonerv1.Literal{Lexical: t.O.Value, Datatype: t.O.Datatype, Lang: t.O.Lang}
	if short, ok := strings.CutPrefix(l.GetDatatype(), rdf.XSD); ok {
		l.Datatype = "xsd:" + short
	}
	value := w.literal(l, t.O)
	w.said[[3]string{s, p, value}] = true
	if _, ok := w.own[[2]string{s, value}]; !ok {
		w.own[[2]string{s, value}] = t.O
	}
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
func (w *written) addFact(g *rdf.Graph, f engine.Fact) {
	switch {
	case f.Relation == engine.IsA:
		g.Add(rdf.I(rdf.ONT+f.Subject), rdf.I(rdf.RDFS+"subClassOf"), rdf.I(rdf.ONT+f.Object))
	case f.Relation == engine.InstanceOf:
		g.Add(w.term(f.Subject), rdf.I(rdfType), rdf.I(rdf.ONT+f.Object))
	case f.Every || f.Relation == engine.SameAs:
	default:
		w.addLink(g, f)
	}
}

// addLink adds a link that follows. A value that the subject has already is not added again in another spelling, and a
// new one is spelled as the subject spells it elsewhere.
func (w *written) addLink(g *rdf.Graph, f engine.Fact) {
	o := w.term(f.Object)
	if value, ok := w.value[f.Object]; ok {
		if w.said[[3]string{f.Subject, f.Relation, value}] {
			return
		}
		if own, ok := w.own[[2]string{f.Subject, value}]; ok {
			o = own
		}
	}
	g.Add(w.term(f.Subject), rdf.I(rdf.ONT+f.Relation), o)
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
