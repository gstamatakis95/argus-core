// Tests of the OWL import: what goes to the registry, what becomes statements and what is listed.

package reasoner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-core/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// withRegistry is a reasoner over an empty registry of its own.
func withRegistry(t *testing.T) *Service {
	t.Helper()
	s := newService(t)
	s.Knowledge = nil
	d := dbtest.Schema(t, store.Migrations(), registry.Migrations())
	st, err := store.Open(context.Background(), d, scope.Default, registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	s.Registry = noData{registry.NewService(st)}
	return s
}

// noData is a registry with no knowledge graph behind it.
type noData struct {
	*registry.Service
}

// Export exports no instances, and everything else as the registry does.
func (n noData) Export(ctx context.Context, r *connect.Request[registryv1.ExportRequest]) (
	*connect.Response[registryv1.ExportResponse], error) {
	if r.Msg.GetFormat() == "instances" {
		return connect.NewResponse(&registryv1.ExportResponse{}), nil
	}
	return n.Service.Export(ctx, r)
}

// boats is an ontology with something for every place an axiom can go.
const boats = `@prefix : <http://boats.example/#> . @prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> . @prefix xsd: <http://www.w3.org/2001/XMLSchema#> .
@prefix skos: <http://www.w3.org/2004/02/skos/core#> .
<http://boats.example/> a owl:Ontology ; owl:imports <http://other.example/> ; owl:versionInfo "1" .
:Boat a owl:Class ; rdfs:label "Boat"@en, "Boot"@de ; skos:definition "It floats." ; skos:altLabel "Vessel" .
:SailBoat a owl:Class ; rdfs:subClassOf :Boat, :Quiet, [ a owl:Restriction ; owl:onProperty :hasPart ;
	owl:someValuesFrom :Mast ] .
:Quiet a owl:Class .
:MotorBoat rdfs:subClassOf :Boat ; owl:disjointWith :SailBoat .
:Mast a owl:Class . :Person a owl:Class .
:Skipper owl:equivalentClass [ a owl:Class ; owl:intersectionOf ( :Person [ a owl:Restriction ;
	owl:onProperty :sails ; owl:allValuesFrom :Boat ] ) ] .
:Old a owl:Class ; owl:deprecated true .
:hasPart a owl:ObjectProperty, owl:TransitiveProperty .
:sails a owl:ObjectProperty ; rdfs:domain :Person ; rdfs:range :Boat ; owl:inverseOf :sailedBy .
:sailedBy a owl:ObjectProperty ; rdfs:domain :Boat ; rdfs:range :Person .
:length a owl:DatatypeProperty, owl:FunctionalProperty ; rdfs:domain :Boat ; rdfs:range xsd:decimal .
:Trio a owl:Class ; rdfs:subClassOf [ a owl:Restriction ; owl:onProperty :hasPart ; owl:minCardinality 3 ] .
:argo a owl:NamedIndividual, :SailBoat ; rdfs:label "Argo" ; :length 31.5 ; :sailedBy :jason .
`

// importing imports a document and fails the test when it is refused.
func importing(t *testing.T, s *Service, m *reasonerv1.ImportRequest) *reasonerv1.ImportResponse {
	t.Helper()
	m.Scope, m.Author = acme, &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "m1"}
	r, err := s.Import(context.Background(), connect.NewRequest(m))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// outcomes lists the terms with one outcome by label.
func outcomes(m *reasonerv1.ImportResponse, what reasonerv1.ImportOutcome) string {
	var out []string
	for _, x := range m.GetTerms() {
		if x.GetOutcome() == what {
			out = append(out, x.GetLabel())
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// TestImport checks where each axiom goes, that the reasoner can use it at once, and that a second import of the same
// document changes nothing.
func TestImport(t *testing.T) {
	s := withRegistry(t)
	dry := importing(t, s, &reasonerv1.ImportRequest{Document: boats, DryRun: true})
	got := importing(t, s, &reasonerv1.ImportRequest{Document: boats, Source: "boats.ttl"})
	if dry.GetCommitted() || !got.GetCommitted() || got.GetChangeSetId() == "" ||
		dry.GetAddedCount() != got.GetAddedCount() {
		t.Fatalf("dry %v\ngot %v", dry, got)
	}
	added := "Boat, Mast, Motor Boat, Person, Quiet, Sail Boat, Skipper, Trio, length, sailed by, sails"
	if a := outcomes(got, reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED); a != added {
		t.Errorf("added %s", a)
	}
	if a := outcomes(got, reasonerv1.ImportOutcome_IMPORT_OUTCOME_TERM_ONLY); a != "Argo, jason" {
		t.Errorf("terms %s", a)
	}
	if a := outcomes(got, reasonerv1.ImportOutcome_IMPORT_OUTCOME_MATCHED); a != "has part" {
		t.Errorf("matched %s", a)
	}
	var said, skipped []string
	for _, st := range got.GetStatements() {
		said = append(said, st.GetText())
	}
	for _, x := range got.GetSkipped() {
		skipped = append(skipped, x.GetText()+": "+x.GetReason())
	}
	t.Logf("said\n%s\nskipped\n%s", strings.Join(said, "\n"), strings.Join(skipped, "\n"))
	if len(skipped) != 4 {
		t.Errorf("skipped %d", len(skipped))
	}
	answers(t, s, map[*reasonerv1.Statement]reasonerv1.Truth{
		isaNames("Sail Boat", "Quiet"):                                yes,
		isaNames("Skipper", "Person"):                                 yes,
		isaNames("Motor Boat", "Quiet"):                               unknown,
		engine.Typed("Argo", engine.Named("Vessel")):                  yes,
		engine.Typed("Argo", engine.Named("Motor Boat")):              no,
		engine.Linked("jason", "sails", "Argo"):                       yes,
		engine.SubClass(engine.Named("Sail Boat"), some("has part")):  yes,
		engine.SubClass(engine.Named("Motor Boat"), some("has part")): unknown,
	})
	again := importing(t, s, &reasonerv1.ImportRequest{Document: boats})
	if again.GetAddedCount() != 0 || again.GetStatementCount() != 0 {
		t.Errorf("the second import adds %v", again)
	}
}

// answers checks the answers to several questions.
func answers(t *testing.T, s *Service, wants map[*reasonerv1.Statement]reasonerv1.Truth) {
	t.Helper()
	for q, want := range wants {
		r, err := s.Ask(context.Background(), connect.NewRequest(&reasonerv1.AskRequest{Scope: acme, Statement: q}))
		if err != nil || r.Msg.GetTruth() != want {
			t.Errorf("%v: %v %v", q, r, err)
		}
	}
}

// isaNames states that every member of one class is in another.
func isaNames(a, b string) *reasonerv1.Statement {
	return engine.SubClass(engine.Named(a), engine.Named(b))
}

// some is a link to a mast.
func some(relation string) *reasonerv1.ClassExpr {
	return engine.SomeExpr(relation, engine.Named("Mast"))
}

// TestImportRefusesContradictions checks that a document that contradicts itself is not written unless asked to.
func TestImportRefusesContradictions(t *testing.T) {
	s := withRegistry(t)
	doc := boats + ":Hybrid rdfs:subClassOf :SailBoat, :MotorBoat ."
	got := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	if got.GetCommitted() || len(got.GetContradictions()) != 1 || got.GetContradictions()[0].GetText() == "" {
		t.Fatalf("got %v", got.GetContradictions())
	}
	if got := importing(t, s, &reasonerv1.ImportRequest{Document: boats, DryRun: true}); got.GetAddedCount() != 11 {
		t.Fatalf("something was written: %d", got.GetAddedCount())
	}
	got = importing(t, s, &reasonerv1.ImportRequest{Document: doc, Policy: reasonerv1.Policy_POLICY_ACCEPT_ALL})
	if !got.GetCommitted() {
		t.Fatal("it was asked to be kept")
	}
}

// TestImportNames checks terms that share a label, meet what is there, or stand in a circle.
func TestImportNames(t *testing.T) {
	s := withRegistry(t)
	doc := `@prefix a: <http://a/> . @prefix b: <http://b/> . @prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
a:Bank a owl:Class . b:Bank a owl:Class . a:x rdfs:subClassOf a:y . a:y rdfs:subClassOf a:x .
a:name a owl:DatatypeProperty . a:p a owl:ObjectProperty ; rdfs:domain a:Bank ; rdfs:range a:x .
b:p a owl:ObjectProperty ; rdfs:domain b:Bank ; rdfs:range a:x .`
	got := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	if a := outcomes(got, reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED); a != "Bank, Bank (Bank), p, p, x, y" {
		t.Fatalf("added %s", a)
	}
	r, err := s.Ask(context.Background(), connect.NewRequest(&reasonerv1.AskRequest{Scope: acme,
		Statement: isaNames("y", "x")}))
	if err != nil || r.Msg.GetTruth() != yes {
		t.Fatal(r, err)
	}
	other := importing(t, s, &reasonerv1.ImportRequest{Document: strings.ReplaceAll(doc, "http://a/", "http://c/")})
	want := "Bank, Bank (Bank), name, p, p, x, y"
	if a := outcomes(other, reasonerv1.ImportOutcome_IMPORT_OUTCOME_MATCHED); a != want {
		t.Fatalf("matched %s", a)
	}
}

// TestImportNamesAgain checks that terms the registry does not hold, and that share a label with each other and with
// a relation that it does hold, are found again.
func TestImportNamesAgain(t *testing.T) {
	s := withRegistry(t)
	doc := `@prefix a: <http://a/> . @prefix b: <http://b/> . @prefix c: <http://c/> . @prefix d: <http://d/> .
@prefix owl: <http://www.w3.org/2002/07/owl#> . @prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
a:Bank a owl:Class . a:name a owl:ObjectProperty ; rdfs:range a:Bank . b:name a owl:ObjectProperty .
c:name a owl:ObjectProperty . d:name a owl:ObjectProperty ; rdfs:domain a:Bank ; rdfs:range a:Bank .
a:z a owl:DatatypeProperty ; rdfs:domain a:Bank ; rdfs:range rdfs:Literal .`
	first := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	if len(first.GetSkipped()) > 0 || first.GetAddedCount() != 3 {
		t.Fatal(first)
	}
	again := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	for i, x := range again.GetTerms() {
		if old := first.GetTerms()[i]; x.GetName() != old.GetName() || x.GetIri() != old.GetIri() {
			t.Errorf("%s was %s and is %s", x.GetIri(), old.GetName(), x.GetName())
		}
	}
	if again.GetStatementCount() != 0 {
		t.Error(again.GetStatements())
	}
}

// TestImportXML checks that RDF/XML is recognised, and what cannot be read is refused.
func TestImportXML(t *testing.T) {
	s := withRegistry(t)
	got := importing(t, s, &reasonerv1.ImportRequest{Document: `<?xml version="1.0"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:owl="http://www.w3.org/2002/07/owl#">
<owl:Class rdf:about="http://x/Thing1"/></rdf:RDF>`})
	if got.GetAddedCount() != 1 {
		t.Fatal(got)
	}
	for _, doc := range []string{"", "<http://a> <http://b> .", "<?xml version=\"1.0\"?><a>",
		"<http://a> <http://b> 1 ."} {
		r := &reasonerv1.ImportRequest{Scope: acme, Document: doc}
		_, err := s.Import(context.Background(), connect.NewRequest(r))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%q: %v", doc, err)
		}
	}
}

// TestImportMany checks that a large ontology is imported in reasonable time.
func TestImportMany(t *testing.T) {
	s := withRegistry(t)
	var b strings.Builder
	b.WriteString("@prefix : <http://x/> . @prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .\n")
	for i := 1; i < 2000; i++ {
		fmt.Fprintf(&b, ":Kind%d rdfs:subClassOf :Kind%d .\n", i, i/3)
	}
	if got := importing(t, s, &reasonerv1.ImportRequest{Document: b.String()}); got.GetAddedCount() != 2000 {
		t.Fatal(got.GetAddedCount())
	}
}

// TestOddIDsComeBack imports the export of an ontology whose ids need encoding: every element is found again, also by
// the shapes. An IRI of ours that would give a new element such an id gets another id.
func TestOddIDsComeBack(t *testing.T) {
	s, ctx := withRegistry(t), context.Background()
	reg := s.Registry.(noData).Service
	st, err := reg.St.For(ctx, scope.Scope{Tenant: acme.GetTenant(), Namespace: acme.GetNamespace()})
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a b", "a%20b", "50%"} {
		op := map[string]any{"op": "add_class", "id": id, "label": fmt.Sprint("l", i)}
		row := store.Row{"layer": "tbox", "op": op, "author_kind": "seed", "version": "0.1.0"}
		if err := st.InsertMany(ctx, registry.OpLog, []store.Row{row}); err != nil {
			t.Fatal(err)
		}
	}
	o, err := registry.NewStore(st).Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	doc := registry.ToOWL(o, nil).Turtle()
	if got := importing(t, s, &reasonerv1.ImportRequest{Document: doc}); got.GetAddedCount() != 0 ||
		outcomes(got, reasonerv1.ImportOutcome_IMPORT_OUTCOME_MATCHED) != "l0, l1, l2" {
		t.Errorf("%v\nof %s", got, doc)
	}
	if got, said := validate(t, s, &reasonerv1.ValidateRequest{}); got.GetShapes() != 3 {
		t.Errorf("%d shapes: %s", got.GetShapes(), said)
	}
	got := importing(t, s, &reasonerv1.ImportRequest{Document: `@prefix owl: <http://www.w3.org/2002/07/owl#> .
		<https://argus.example/ont/new%20one> a owl:Class .`})
	if got.GetAddedCount() != 1 || !got.GetCommitted() {
		t.Errorf("a new class: %v", got)
	}
}
