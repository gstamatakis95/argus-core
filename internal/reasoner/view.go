// Views: everything known in one scope at one point in time, as statements: the ontology read from the registry, the
// statements added here and, for questions about individuals, the part of the knowledge graph around them.

package reasoner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

const (
	graphDepth = 3
	graphLimit = 500
)

// view is what is known in a scope at a point.
type view struct {
	s     *Service
	sc    scope.Scope
	at    *commonv1.TimePoint
	names *names
	onto  *registryv1.Ontology
	sts   []*reasonerv1.Statement
	seen  map[string]bool
}

// open reads the ontology and the added statements of a scope at a point.
func (s *Service) open(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) (*view, error) {
	o, err := s.ontology(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	added, err := s.Store.At(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	return s.viewFrom(ctx, sc, at, o, added)
}

// ontology reads the ontology of a scope at a point.
func (s *Service) ontology(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) (*registryv1.Ontology,
	error) {
	r, err := s.Registry.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{Scope: scopeMsg(sc),
		At: at}))
	if err != nil {
		return nil, err
	}
	return r.Msg.GetOntology(), nil
}

// viewFrom makes a view of an ontology and the added statements that hold with it.
func (s *Service) viewFrom(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint, o *registryv1.Ontology,
	added []*reasonerv1.Statement) (*view, error) {
	v := &view{s: s, sc: sc, at: at, names: newNames(o), onto: o, seen: map[string]bool{}}
	v.names.lookup = func(id string) string { return v.nameOf(ctx, id) }
	v.sts = append(engine.Axioms(), ontologyStatements(o)...)
	v.sts = append(v.sts, added...)
	for _, st := range added {
		if err := v.learn(st); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// nameOf is the name of an entity that only an added statement speaks of, so that nothing around it was read. Empty
// when the graph has no such entity.
func (v *view) nameOf(ctx context.Context, id string) string {
	if v.s.Knowledge == nil {
		return ""
	}
	r, err := v.s.Knowledge.GetEntity(ctx, connect.NewRequest(&knowledgev1.GetEntityRequest{Scope: v.scope(), Id: id,
		At: v.at}))
	if err != nil {
		return ""
	}
	return r.Msg.GetEntity().GetName()
}

// learn makes the names of a statement known.
func (v *view) learn(st *reasonerv1.Statement) error {
	return visit(st, func(k reasonerv1.TermKind, name *string) error {
		if k == anyTerm {
			k = classTerm
		}
		v.names.add(k, *name, "")
		return nil
	})
}

// ontologyStatements says an ontology: its classes and properties, the hierarchy, disjointness, domains, ranges and
// opposites. Cardinalities and keys are left to validation, because as axioms they would make two entities one
// wherever extraction found a value too many.
func ontologyStatements(o *registryv1.Ontology) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	add := func(id string, st *reasonerv1.Statement) {
		st.Id = "registry:" + id
		out = append(out, st)
	}
	declare := func(id string, k reasonerv1.TermKind) {
		add(id, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Declare{
			Declare: &reasonerv1.Term{Name: id, Kind: k}}})
	}
	for _, c := range o.GetClasses() {
		declare(c.GetId(), classTerm)
		if c.GetParent() != "" {
			add(c.GetId()+"/parent", engine.SubClass(engine.Named(c.GetId()), engine.Named(c.GetParent())))
		}
		for _, d := range c.GetDisjointWith() {
			add(c.GetId()+"/disjoint/"+d, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointClasses{
				DisjointClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{engine.Named(c.GetId()),
					engine.Named(d)}}}})
		}
	}
	for _, p := range o.GetProperties() {
		declare(p.GetId(), relationTerm)
		if p.GetDomain() != "" {
			add(p.GetId()+"/domain", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
				Domain: &reasonerv1.PropertyDomain{Property: p.GetId(), Domain: engine.Named(p.GetDomain())}}})
		}
		if p.GetKind() != registryv1.PropertyKind_PROPERTY_KIND_OBJECT {
			continue
		}
		if p.GetRange() != "" {
			add(p.GetId()+"/range", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
				Range: &reasonerv1.PropertyRange{Property: p.GetId(), Range: engine.Named(p.GetRange())}}})
		}
		if p.GetInverse() != "" {
			add(p.GetId()+"/inverse", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
				InverseOf: &reasonerv1.InverseOf{Property: p.GetId(), Inverse: p.GetInverse()}}})
		}
	}
	return out
}

// term finds the id a caller's name stands for. Individuals are also looked up in the knowledge graph, by id and by
// name, and what the graph knows around them is added to the view.
func (v *view) term(ctx context.Context, k reasonerv1.TermKind, name string) (reasonerv1.TermKind, string, error) {
	id, err := "", error(nil)
	if k == anyTerm {
		k, id, err = v.names.kindOf(name)
	} else {
		id, err = v.names.find(k, name)
	}
	if err != nil || k == classTerm || k == relationTerm {
		return k, cmp.Or(id, name), err
	}
	entity, err := v.around(ctx, cmp.Or(id, name))
	if err != nil {
		return k, "", err
	}
	if entity != "" {
		return nodeTerm, entity, nil
	}
	return k, cmp.Or(id, name), nil
}

// around adds an entity and the facts around it to the view, once, and returns its id. Empty when the graph has no
// such entity. What a source denies, plans or asks for is no link, so only stated facts count.
func (v *view) around(ctx context.Context, name string) (string, error) {
	if v.s.Knowledge == nil {
		return "", nil
	}
	id, err := v.entity(ctx, name)
	if err != nil || id == "" || v.seen["around:"+id] {
		return id, err
	}
	v.seen["around:"+id] = true
	r, err := v.s.Knowledge.Neighbours(ctx, connect.NewRequest(&knowledgev1.NeighboursRequest{Scope: v.scope(),
		EntityId: id, Depth: graphDepth, Limit: graphLimit, At: v.at}))
	if err != nil {
		return "", err
	}
	for _, e := range r.Msg.GetEntities() {
		v.names.add(nodeTerm, e.GetId(), e.GetName(), e.GetAliases()...)
		if e.GetClassIri() != "" {
			v.extra("entity:"+e.GetId(), engine.Typed(e.GetId(), engine.Named(e.GetClassIri())))
		}
	}
	for _, e := range r.Msg.GetEdges() {
		if cmp.Or(e.GetAssertionStatus(), "asserted") != "asserted" {
			continue
		}
		v.extra("fact:"+e.GetFactId(), engine.Linked(e.GetFrom(), e.GetPropertyIri(), e.GetTo()))
	}
	return id, nil
}

// extra adds a statement read from the graph, once.
func (v *view) extra(id string, st *reasonerv1.Statement) {
	if !v.seen[id] {
		v.seen[id] = true
		st.Id = id
		v.sts = append(v.sts, st)
	}
}

// scope is the view's scope as a message.
func (v *view) scope() *commonv1.Scope {
	return scopeMsg(v.sc)
}

// scopeMsg is a scope as a message.
func scopeMsg(sc scope.Scope) *commonv1.Scope {
	return &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}
}

// entity finds an entity by id, or by its exact name or alias when only one has it.
func (v *view) entity(ctx context.Context, name string) (string, error) {
	if v.names.known(nodeTerm, name) && v.seen["entity:"+name] {
		return name, nil
	}
	got, err := v.s.Knowledge.GetEntity(ctx, connect.NewRequest(&knowledgev1.GetEntityRequest{Scope: v.scope(),
		Id: name, At: v.at}))
	if err == nil {
		return got.Msg.GetEntity().GetId(), nil
	}
	if !errors.Is(err, fault.ErrNotFound) {
		return "", err
	}
	list, err := v.s.Knowledge.ListEntities(ctx, connect.NewRequest(&knowledgev1.ListEntitiesRequest{Scope: v.scope(),
		Query: name, At: v.at, Page: &commonv1.PageRequest{Size: 50}}))
	if err != nil {
		return "", err
	}
	var ids []string
	for _, e := range list.Msg.GetEntities() {
		if slices.ContainsFunc(append([]string{e.GetName()}, e.GetAliases()...), func(s string) bool {
			return spoken(s) == spoken(name)
		}) {
			ids = append(ids, e.GetId())
		}
	}
	if len(ids) > 1 {
		return "", errors.Join(errName, errors.New(name+" is the name of "+strings.Join(ids, " and ")+", use the id"))
	}
	return strings.Join(ids, ""), nil
}

// resolve rewrites a statement's names to ids and a part-whole statement about individuals to the links it means.
// Names that are in neither the ontology nor the graph nor an earlier statement are returned.
func (v *view) resolve(ctx context.Context, in *reasonerv1.Statement) ([]*reasonerv1.Statement, []string, error) {
	st := proto.CloneOf(in)
	var fresh []string
	kinds := map[*string]reasonerv1.TermKind{}
	err := visit(st, func(k reasonerv1.TermKind, name *string) error {
		found, id, err := v.term(ctx, k, *name)
		if err != nil {
			return err
		}
		if found == anyTerm {
			found = classTerm
		}
		if !v.names.known(found, id) {
			fresh = append(fresh, id)
			v.names.add(found, id, "")
		}
		*name = id
		kinds[name] = found
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if p := st.GetPartOf(); p != nil {
		return partStatements(st, kinds[&p.Part], kinds[&p.Whole]), fresh, nil
	}
	return []*reasonerv1.Statement{st}, fresh, nil
}

// partStatements writes "A is part of B" for what A and B are: every member of a class, or one individual.
func partStatements(st *reasonerv1.Statement, part, whole reasonerv1.TermKind) []*reasonerv1.Statement {
	p := st.GetPartOf()
	if part == classTerm && whole == classTerm {
		return []*reasonerv1.Statement{st}
	}
	relation := engine.RelationOf(p)
	target := engine.SomeExpr(relation, engine.Named(p.GetWhole()))
	if whole == nodeTerm {
		target = &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: relation, Individual: p.GetWhole()}}}
	}
	switch {
	case part == nodeTerm && whole == nodeTerm:
		st.Axiom = engine.Linked(p.GetPart(), relation, p.GetWhole()).Axiom
	case part == nodeTerm:
		st.Axiom = engine.Typed(p.GetPart(), target).Axiom
	default:
		st.Axiom = engine.SubClass(engine.Named(p.GetPart()), target).Axiom
	}
	out := []*reasonerv1.Statement{st}
	if relation != engine.PartOf {
		kind := engine.KindOf(relation, engine.PartOf)
		kind.Validity, kind.Provenance = st.GetValidity(), st.GetProvenance()
		out = append(out, kind)
	}
	return out
}

// base is the model of the view's statements, from the cache when the same statements were asked about before.
func (v *view) base() (*engine.Base, error) {
	return v.s.cache.base(v.sts)
}

const cachedModels = 64

// cache keeps the models of the last views, by their statements.
type cache struct {
	mu    sync.Mutex
	bases map[[32]byte]*engine.Base
	order [][32]byte
}

// base returns the model of some statements, building it when it is not kept.
func (c *cache) base(sts []*reasonerv1.Statement) (*engine.Base, error) {
	h := sha256.New()
	for _, st := range sts {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(st)
		if err != nil {
			return nil, err
		}
		_, _ = h.Write(append(b, 0xff, 0x00))
	}
	var key [32]byte
	h.Sum(key[:0])
	c.mu.Lock()
	b := c.bases[key]
	c.mu.Unlock()
	if b != nil {
		return b, nil
	}
	b, err := engine.NewBase(slices.Clone(sts))
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bases == nil {
		c.bases = map[[32]byte]*engine.Base{}
	}
	if len(c.order) >= cachedModels {
		delete(c.bases, c.order[0])
		c.order = c.order[1:]
	}
	c.bases[key] = b
	c.order = append(c.order, key)
	return b, nil
}
