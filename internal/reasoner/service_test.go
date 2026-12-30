// Tests of the reasoner domain over Postgres, with a small ontology and a small knowledge graph behind the ports the
// registry and the knowledge domain serve.

package reasoner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

const (
	yes     = reasonerv1.Truth_TRUTH_YES
	no      = reasonerv1.Truth_TRUTH_NO
	unknown = reasonerv1.Truth_TRUTH_UNKNOWN
)

// cars is a registry with one ontology.
type cars struct {
	registryv1connect.UnimplementedRegistryServiceHandler
}

// GetOntology returns vehicles, engines and people.
func (cars) GetOntology(context.Context, *connect.Request[registryv1.GetOntologyRequest]) (
	*connect.Response[registryv1.GetOntologyResponse], error) {
	object := registryv1.PropertyKind_PROPERTY_KIND_OBJECT
	return connect.NewResponse(&registryv1.GetOntologyResponse{Ontology: &registryv1.Ontology{
		Classes: []*registryv1.ClassDef{
			{Id: "c_vehicle", Label: "Vehicle"},
			{Id: "c_car", Label: "Car", Aliases: []string{"Automobile"}, Parent: "c_vehicle"},
			{Id: "c_engine", Label: "Engine"},
			{Id: "c_person", Label: "Person", DisjointWith: []string{"c_vehicle"}},
			{Id: "c_bank1", Label: "Bank"}, {Id: "c_bank2", Label: "bank"},
		},
		Properties: []*registryv1.PropertyDef{
			{Id: "p_comp", Label: "component of", Kind: object, Domain: "c_engine"},
			{Id: "p_owned", Label: "owned by", Kind: object, Range: "c_person"},
		}}}), nil
}

// garage is a knowledge graph of one engine in one car.
type garage struct {
	knowledgev1connect.UnimplementedKnowledgeServiceHandler
}

var garageEntities = []*knowledgev1.Entity{
	{Id: "e_1", Name: "Engine 42", ClassIri: "c_engine"}, {Id: "e_2", Name: "Red car", ClassIri: "c_car"},
	{Id: "e_3", Name: "Ann"},
}

// GetEntity finds an entity by id.
func (garage) GetEntity(_ context.Context, r *connect.Request[knowledgev1.GetEntityRequest]) (
	*connect.Response[knowledgev1.EntityView], error) {
	for _, e := range garageEntities {
		if e.GetId() == r.Msg.GetId() {
			return connect.NewResponse(&knowledgev1.EntityView{Entity: e}), nil
		}
	}
	return nil, fault.NotFound("no such entity")
}

// ListEntities finds entities by a part of their name.
func (garage) ListEntities(_ context.Context, r *connect.Request[knowledgev1.ListEntitiesRequest]) (
	*connect.Response[knowledgev1.ListEntitiesResponse], error) {
	out := &knowledgev1.ListEntitiesResponse{}
	for _, e := range garageEntities {
		if strings.Contains(strings.ToLower(e.GetName()), strings.ToLower(r.Msg.GetQuery())) {
			out.Entities = append(out.Entities, e)
		}
	}
	return connect.NewResponse(out), nil
}

// Neighbours returns the whole graph.
func (garage) Neighbours(context.Context, *connect.Request[knowledgev1.NeighboursRequest]) (
	*connect.Response[knowledgev1.NeighboursResponse], error) {
	return connect.NewResponse(&knowledgev1.NeighboursResponse{Entities: garageEntities, Edges: []*knowledgev1.Edge{
		{From: "e_1", To: "e_2", PropertyIri: "p_comp", FactId: "f_1"},
		{From: "e_2", To: "e_3", PropertyIri: "p_owned", FactId: "f_2"}}}), nil
}

// newService opens a fresh schema.
func newService(t *testing.T) *Service {
	t.Helper()
	return &Service{Store: &Store{DB: dbtest.Schema(t, Migrations()...)}, Registry: cars{},
		Knowledge: garage{}}
}

var acme = &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}

// assert adds statements and fails the test when they are refused.
func assert(t *testing.T, s *Service, sts ...*reasonerv1.Statement) *reasonerv1.ChangeResponse {
	t.Helper()
	r, err := s.Assert(context.Background(), connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme, Statements: sts,
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "m1"}}))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Msg.GetCommitted() {
		t.Fatalf("refused: %v", r.Msg.GetContradictions())
	}
	return r.Msg
}

// isPart asks whether a is part of b.
func isPart(t *testing.T, s *Service, sc *commonv1.Scope, a, b string, at *commonv1.TimePoint) *reasonerv1.Answer {
	t.Helper()
	r, err := s.IsPartOf(context.Background(), connect.NewRequest(&reasonerv1.IsPartOfRequest{Scope: sc, Part: a,
		Whole: b, At: at}))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// TestPartOf follows "is A a component of B" from a partial entry to an answer with its reasons.
func TestPartOf(t *testing.T) {
	s := newService(t)
	if a := isPart(t, s, acme, "Engine", "Car", nil); a.GetTruth() != unknown {
		t.Fatalf("before: %v", a)
	}
	got := assert(t, s, partOf("piston", "Engine", "component of"), partOf("Engine", "automobile", ""))
	if !slices.Equal(got.GetNewTerms(), []string{"piston"}) || len(got.GetGained()) < 4 {
		t.Fatalf("change %v", got)
	}
	a := isPart(t, s, acme, "Piston", "vehicle", nil)
	if a.GetTruth() != yes || a.GetText() != "Yes: every piston is part of some Vehicle." || a.GetReading() != "every" {
		t.Fatalf("answer %v", a)
	}
	var because []string
	for _, st := range a.GetBecause() {
		because = append(because, st.GetText())
	}
	want := []string{`"is part of" can be followed step by step`, "every Car is a Vehicle",
		"every piston is component of some Engine", "every Engine is part of some Car"}
	if !slices.Equal(because, want) {
		t.Fatalf("because %q", because)
	}
	if a := isPart(t, s, &commonv1.Scope{Tenant: "acme", Namespace: "kb2"}, "piston", "Car", nil); a.GetTruth() !=
		unknown {
		t.Fatalf("another namespace sees the statements: %v", a)
	}
}

// TestArticle writes "an" before a word that starts with a vowel.
func TestArticle(t *testing.T) {
	r, err := newService(t).IsA(context.Background(), connect.NewRequest(&reasonerv1.IsARequest{Scope: acme,
		Sub: "e_1", Sup: "Engine"}))
	if err != nil || r.Msg.GetText() != "Yes: Engine 42 is an Engine." {
		t.Fatalf("an engine: %v %v", r, err)
	}
}

// TestIndividuals answers about entities by name, with the facts of the graph as reasons.
func TestIndividuals(t *testing.T) {
	s := newService(t)
	if a := isPart(t, s, acme, "engine 42", "Red Car", nil); a.GetTruth() != unknown {
		t.Fatalf("component of is not known to be a part relation yet: %v", a)
	}
	assert(t, s, engine.KindOf("component of", "part of"))
	a := isPart(t, s, acme, "engine 42", "Red Car", nil)
	if a.GetTruth() != yes || a.GetReading() != "instance" || !slices.ContainsFunc(a.GetBecause(),
		func(st *reasonerv1.Statement) bool { return st.GetId() == "fact:f_1" }) {
		t.Fatalf("instances: %v", a)
	}
	r, err := s.IsA(context.Background(), connect.NewRequest(&reasonerv1.IsARequest{Scope: acme, Sub: "ann",
		Sup: "Person"}))
	if err != nil || r.Msg.GetTruth() != yes {
		t.Fatalf("an owner is a person: %v %v", r, err)
	}
	r, err = s.IsA(context.Background(), connect.NewRequest(&reasonerv1.IsARequest{Scope: acme, Sub: "e_3",
		Sup: "Car"}))
	if err != nil || r.Msg.GetTruth() != no || r.Msg.GetProof() == nil {
		t.Fatalf("a person is no car: %v %v", r, err)
	}
	d, err := s.Describe(context.Background(), connect.NewRequest(&reasonerv1.DescribeRequest{Scope: acme,
		Name: "e_1"}))
	said := func(e *reasonerv1.Entailment) bool { return e.GetText() == "Engine 42 is part of Red car" }
	if err != nil || d.Msg.GetKind() != nodeTerm || d.Msg.GetLabel() != "Engine 42" ||
		!slices.ContainsFunc(d.Msg.GetEntailments(), said) {
		t.Fatalf("describe: %v %v", d, err)
	}
}

// TestContradictionsAreRefused writes nothing for a change that contradicts, unless it is told to.
func TestContradictionsAreRefused(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	req := &reasonerv1.AssertRequest{Scope: acme, Statements: []*reasonerv1.Statement{
		engine.SubClass(engine.Named("Car"), engine.Named("Person"))}}
	r, err := s.Assert(ctx, connect.NewRequest(req))
	if err != nil || r.Msg.GetCommitted() || len(r.Msg.GetContradictions()) != 1 ||
		r.Msg.GetContradictions()[0].GetText() != "there can be no Car" {
		t.Fatalf("%v %v", r, err)
	}
	req.Policy = reasonerv1.Policy_POLICY_ACCEPT_ALL
	if r, err = s.Assert(ctx, connect.NewRequest(req)); err != nil || !r.Msg.GetCommitted() {
		t.Fatalf("accept all: %v %v", r, err)
	}
	c, err := s.Consistency(ctx, connect.NewRequest(&reasonerv1.ConsistencyRequest{Scope: acme}))
	if err != nil || c.Msg.GetConsistent() || len(c.Msg.GetContradictions()[0].GetBecause()) != 3 {
		t.Fatalf("%v %v", c, err)
	}
}

// TestRulesThatDoNotGoTogether gives a relation rules that fit badly. That is said when they are added and when the
// ontology is checked, and it is no contradiction.
func TestRulesThatDoNotGoTogether(t *testing.T) {
	s := newService(t)
	is := func(property string, c reasonerv1.Characteristic) *reasonerv1.Statement {
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Characteristic{
			Characteristic: &reasonerv1.PropertyCharacteristic{Property: property, Characteristic: c}}}
	}
	if r := assert(t, s, is("owned by", transitive), is("component of", symmetric)); len(r.GetWarnings()) != 0 {
		t.Fatalf("warned too early: %v", r.GetWarnings())
	}
	r := assert(t, s, is("owned by", oneTarget))
	if len(r.GetWarnings()) != 1 || r.GetWarnings()[0].GetText() != `"is owned by" can be followed step by step but `+
		`leads to one thing at most, so whatever comes after the first step counts as the same thing` ||
		len(r.GetWarnings()[0].GetBecause()) != 2 {
		t.Fatalf("%v", r.GetWarnings())
	}
	if r := assert(t, s, is("component of", asymmetric)); len(r.GetWarnings()) != 1 {
		t.Fatalf("only the new warning is meant: %v", r.GetWarnings())
	}
	assert(t, s, is("next to", symmetric), is("next to", transitive), is("next to", irreflexive),
		is(engine.PartOf, oneSource))
	c, err := s.Consistency(t.Context(), connect.NewRequest(&reasonerv1.ConsistencyRequest{Scope: acme}))
	if err != nil || !c.Msg.GetConsistent() || len(c.Msg.GetWarnings()) != 4 {
		t.Fatalf("%v %v", c, err)
	}
}

// TestBothTimeAxes asks about a statement before it was known, after it was retracted and outside its validity.
func TestBothTimeAxes(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	day := func(y int) *timestamppb.Timestamp { return timestamppb.New(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)) }
	st := partOf("Engine", "Car", "")
	st.Validity = &commonv1.Validity{From: day(2000), To: day(2100)}
	id := assert(t, s, st).GetStatements()[0].GetId()
	if again := assert(t, s, st); again.GetStatements()[0].GetId() != id || len(again.GetGained()) != 0 {
		t.Fatalf("the same statement twice: %v", again)
	}
	known := timestamppb.Now()
	r, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: []string{id}}))
	if err != nil || !r.Msg.GetCommitted() || len(r.Msg.GetLost()) == 0 {
		t.Fatalf("%v %v", r, err)
	}
	for _, c := range []struct {
		at   *commonv1.TimePoint
		want reasonerv1.Truth
	}{
		{nil, unknown}, {&commonv1.TimePoint{KnownAt: known}, yes},
		{&commonv1.TimePoint{KnownAt: known, ValidAt: day(1990)}, unknown},
		{&commonv1.TimePoint{KnownAt: day(2001)}, unknown},
	} {
		if a := isPart(t, s, acme, "Engine", "Car", c.at); a.GetTruth() != c.want {
			t.Fatalf("at %v: %v, want %v", c.at, a.GetTruth(), c.want)
		}
	}
	for _, id := range []string{id, "registry:c_car/parent", "fact:f_1"} {
		_, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: []string{id}}))
		if rpc.CodeOf(err) != connect.CodeNotFound {
			t.Fatalf("retracting %s: %v", id, err)
		}
	}
}

// TestWhyAndWhyNot explains an answer, and turns a missing one into a yes with the first repair.
func TestWhyAndWhyNot(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	assert(t, s, engine.SubClass(engine.Named("Engine"), engine.SomeExpr("fitted in", engine.Named("Car"))))
	w, err := s.WhyNot(ctx, connect.NewRequest(&reasonerv1.WhyNotRequest{Scope: acme,
		Statement: partOf("Engine", "Vehicle", "")}))
	if err != nil || len(w.Msg.GetRepairs()) < 2 {
		t.Fatalf("%v %v", w, err)
	}
	i := slices.IndexFunc(w.Msg.GetRepairs(), func(r *reasonerv1.Repair) bool {
		return r.GetAdd().GetText() == `"is fitted in" means "is part of"`
	})
	if i < 0 {
		t.Fatalf("repairs %v", w.Msg.GetRepairs())
	}
	assert(t, s, w.Msg.GetRepairs()[i].GetAdd())
	e, err := s.Explain(ctx, connect.NewRequest(&reasonerv1.ExplainRequest{Scope: acme,
		Statement: partOf("Engine", "Vehicle", "")}))
	if err != nil || e.Msg.GetTruth() != yes || !e.Msg.GetComplete() || len(e.Msg.GetReasons()) != 1 ||
		len(e.Msg.GetReasons()[0].GetStatements()) != 3 {
		t.Fatalf("%v %v", e, err)
	}
}

// TestListAndRefusals lists what was added, and refuses names that mean two things and empty statements.
func TestListAndRefusals(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	assert(t, s, partOf("Engine", "Car", ""), partOf("Wheel", "Car", ""), partOf("Spoke", "Wheel", ""))
	l, err := s.ListStatements(ctx, connect.NewRequest(&reasonerv1.ListStatementsRequest{Scope: acme, About: "wheel",
		Page: &commonv1.PageRequest{Size: 1}}))
	if err != nil || l.Msg.GetPage().GetTotal() != 2 || l.Msg.GetPage().GetNext() != "1" ||
		l.Msg.GetStatements()[0].GetProvenance().GetAuthor().GetId() != "m1" {
		t.Fatalf("%v %v", l, err)
	}
	for _, st := range []*reasonerv1.Statement{partOf("Bank", "Car", ""), partOf("", "Car", ""), {}, nil} {
		if _, err := s.Ask(ctx, connect.NewRequest(&reasonerv1.AskRequest{Scope: acme,
			Statement: st})); rpc.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("%v: %v", st, err)
		}
	}
}

// TestStatementsSayNames lists a statement about two entities that nobody asked about: it has their names, not ids.
func TestStatementsSayNames(t *testing.T) {
	s := newService(t)
	assert(t, s, partOf("e_1", "e_3", ""), partOf("Wheel 7", "e_2", ""))
	r, err := s.ListStatements(context.Background(), connect.NewRequest(&reasonerv1.ListStatementsRequest{Scope: acme}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, st := range r.Msg.GetStatements() {
		got = append(got, st.GetText())
	}
	said := strings.Join(got, "; ")
	if strings.Contains(said, "e_") || !strings.Contains(said, "Engine 42 is part of Ann") {
		t.Errorf("the statements say %s", said)
	}
}
