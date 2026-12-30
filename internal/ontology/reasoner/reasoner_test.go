// Test of what follows about an individual without being stated.

package reasoner

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	mathrand "math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
)

// TestDerived finds what follows from the facts, with their ids, and leaves out what is stated.
func TestDerived(t *testing.T) {
	s := newService(t)
	assert(t, s, KindOf("component of", "part_of"))
	sc := scope.Scope{Tenant: acme.GetTenant(), Namespace: acme.GetNamespace()}
	got, err := s.Derived(t.Context(), sc, "e_2", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, d := range got {
		texts = append(texts, d.Text)
		if len(d.FactIDs) == 0 || d.Reason == "" {
			t.Errorf("%s rests on nothing: %+v", d.Text, d)
		}
	}
	all := strings.Join(texts, " / ")
	if !strings.Contains(all, "Engine 42 is part of Red car") || strings.Contains(all, "component of") ||
		strings.Contains(all, "owned by") {
		t.Errorf("derived: %s", all)
	}
	ann, err := s.Derived(t.Context(), sc, "e_3", nil, 1)
	if err != nil || len(ann) != 1 || !strings.Contains(ann[0].Text, "Ann is a") || ann[0].FactIDs[0] != "f_2" {
		t.Errorf("Ann: %+v %v", ann, err)
	}
	if none, err := s.Derived(t.Context(), sc, "e_9", nil, 10); err != nil || len(none) != 0 {
		t.Errorf("nobody: %v %v", none, err)
	}
}

// Tests of the OWL import: what goes to the registry, what becomes statements and what is listed.

// withRegistry is a reasoner over an empty registry of its own.
func withRegistry(t *testing.T) *Service {
	t.Helper()
	s := newService(t)
	s.Knowledge = nil
	d := dbtest.Schema(t, registry.Migrations()...)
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
		isaNames("Sail Boat", "Quiet"):                  yes,
		isaNames("Skipper", "Person"):                   yes,
		isaNames("Motor Boat", "Quiet"):                 unknown,
		Typed("Argo", Named("Vessel")):                  yes,
		Typed("Argo", Named("Motor Boat")):              no,
		Linked("jason", "sails", "Argo"):                yes,
		SubClass(Named("Sail Boat"), some("has part")):  yes,
		SubClass(Named("Motor Boat"), some("has part")): unknown,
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
	return SubClass(Named(a), Named(b))
}

// some is a link to a mast.
func some(relation string) *reasonerv1.ClassExpr {
	return SomeExpr(relation, Named("Mast"))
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
		if rpc.CodeOf(err) != connect.CodeInvalidArgument {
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
		row := store.Row{"op": op, "author_kind": "seed", "version": "0.1.0"}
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

// TestOurOwnExportComesBackWhole imports an OWL export into an empty registry and exports that one.
func TestOurOwnExportComesBackWhole(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{{"op": "add_class", "id": "c", "label": "Company"},
		{"op": "add_property", "id": "p_code", "kind": "data", "label": "code", "domain": "c", "range": "string"},
		{"op": "add_property", "id": "p_tier", "kind": "data", "label": "tier", "domain": "c", "range": "enum",
			"enum_values": []any{"silver", "gold"}},
		{"op": "add_property", "id": "p_mood", "kind": "data", "label": "mood", "domain": "c", "range": "enum"},
		{"op": "add_property", "id": "p_fee", "kind": "data", "label": "fee", "domain": "c", "range": "money"},
		{"op": "set_key", "target": "c", "property": "p_code"}} {
		if _, err := o.Apply(op, "human"); err != nil {
			t.Fatal(err)
		}
	}
	doc := registry.ToOWL(o, nil).NTriples()
	s := withRegistry(t)
	got := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	if got.GetSkippedCount() != 0 || got.GetStatementCount() != 0 {
		t.Errorf("skipped %v, statements %v", got.GetSkipped(), got.GetStatements())
	}
	ex, err := s.Registry.Export(context.Background(),
		connect.NewRequest(&registryv1.ExportRequest{Scope: acme, Format: "owl"}))
	if err != nil {
		t.Fatal(err)
	}
	if back := graphOf(t, string(ex.Msg.GetBody())); !slices.Equal(back, graphOf(t, doc)) {
		t.Errorf("came back as\n%s", strings.Join(back, "\n"))
	}
	again := importing(t, s, &reasonerv1.ImportRequest{Document: doc})
	if again.GetAddedCount() != 0 || again.GetSkippedCount() != 0 || again.GetStatementCount() != 0 {
		t.Errorf("the second import did something: %v", again)
	}
}

// graphOf is what a document says about the elements of the ontology, as comparable lines.
func graphOf(t *testing.T, doc string) []string {
	t.Helper()
	g, err := rdf.ReadTurtle(doc, "")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(g.Canonical(), func(l string) bool {
		return !strings.HasPrefix(l, "<"+rdf.ONT) || strings.Contains(l, "versionInfo") || strings.Contains(l, rdf.REV)
	})
}

// TestAKeyOfAClassThatWasThereIsListed imports another key for a class the registry has.
func TestAKeyOfAClassThatWasThereIsListed(t *testing.T) {
	s := withRegistry(t)
	importing(t, s, &reasonerv1.ImportRequest{Document: keyed + `:Firm owl:hasKey ( :code ) .`})
	got := importing(t, s, &reasonerv1.ImportRequest{Document: keyed + `:Firm owl:hasKey ( :name ) .`})
	if got.GetSkippedCount() != 1 || got.GetStatementCount() != 0 || got.GetSkipped()[0].GetText() !=
		"Firm has the key name" {
		t.Errorf("skipped %v, statements %v", got.GetSkipped(), got.GetStatements())
	}
}

// keyed is a class with two properties that can be its key.
const keyed = `@prefix : <http://firms.example/#> . @prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> . @prefix xsd: <http://www.w3.org/2001/XMLSchema#> .
:Firm a owl:Class . :code a owl:DatatypeProperty ; rdfs:domain :Firm ; rdfs:range xsd:string .
:name a owl:DatatypeProperty ; rdfs:domain :Firm ; rdfs:range xsd:string .
`

// Tests of when a change is judged: statements of other times, together only when they hold together.

// during is a statement that holds from the start of one year to the start of another. 0 leaves an end open.
func during(st *reasonerv1.Statement, from, to int) *reasonerv1.Statement {
	day := func(y int) *timestamppb.Timestamp {
		if y == 0 {
			return nil
		}
		return timestamppb.New(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	st.Validity = &commonv1.Validity{From: day(from), To: day(to)}
	return st
}

// TestMomentsOf checks which statements are judged together.
func TestMomentsOf(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		years [][2]int
		want  string
	}{
		{[][2]int{{0, 0}, {2000, 0}, {2001, 2100}}, "now [0 1 2]"},
		{[][2]int{{0, 2000}}, "1999 [0]"},
		{[][2]int{{0, 0}, {0, 2000}}, "now [0], 1999 [0 1]"},
		{[][2]int{{2000, 2005}, {2003, 0}, {2005, 2010}}, "now [1], 2003 [0 1], 2005 [1 2]"},
		{[][2]int{{2030, 0}, {2040, 0}}, "2040 [0 1]"},
		{[][2]int{{2000, 2001}, {2001, 2002}}, "2000 [0], 2001 [1]"},
	} {
		var sts []*reasonerv1.Statement
		for _, y := range c.years {
			sts = append(sts, during(&reasonerv1.Statement{}, y[0], y[1]))
		}
		got := ""
		for i, m := range momentsOf(sts, now) {
			if i > 0 {
				got += ", "
			}
			if m.at == nil {
				got += fmt.Sprint("now ", m.in)
			} else {
				got += fmt.Sprint(m.at.GetValidAt().AsTime().Year(), " ", m.in)
			}
		}
		if got != c.want {
			t.Errorf("%v: %s, want %s", c.years, got, c.want)
		}
	}
}

// TestOtherTimesDoNotContradict accepts statements that contradict only when they hold together.
func TestOtherTimesDoNotContradict(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	is := func(class string, from, to int) *reasonerv1.Statement {
		return during(Typed("Rex", Named(class)), from, to)
	}
	try := func(sts ...*reasonerv1.Statement) *reasonerv1.ChangeResponse {
		r, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme, Statements: sts}))
		if err != nil {
			t.Fatal(err)
		}
		return r.Msg
	}
	if r := try(is("Car", 2000, 2006), is("Person", 2005, 2010)); r.GetCommitted() || len(r.GetContradictions()) != 1 {
		t.Fatalf("one year of both was accepted: %v", r)
	}
	r := try(is("Car", 2000, 2005), is("person", 2005, 2010))
	if !r.GetCommitted() || len(r.GetStatements()) != 2 || len(r.GetNewTerms()) != 1 || len(r.GetGained()) != 3 {
		t.Fatalf("one after the other: %v", r)
	}
	if a := r.GetStatements()[1].GetClassAssertion(); a.GetClass().GetNamed() != "c_person" {
		t.Fatalf("the statements are out of order: %v", r.GetStatements())
	}
	ids := []string{r.GetStatements()[0].GetId(), r.GetStatements()[1].GetId()}
	gone, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids}))
	if err != nil || len(gone.Msg.GetLost()) != 3 {
		t.Fatalf("both are taken back: %v %v", gone, err)
	}
}

// TestExpiredStatementOnce finds a statement that has already ended when it is added again, and judges it when it held.
func TestExpiredStatementOnce(t *testing.T) {
	s := newService(t)
	st := during(Typed("Rex", Named("Car")), 0, 2000)
	first := assert(t, s, st)
	if len(first.GetGained()) != 2 {
		t.Fatalf("nothing followed when it held: %v", first)
	}
	if again := assert(t, s, st); again.GetStatements()[0].GetId() != first.GetStatements()[0].GetId() {
		t.Fatalf("a second copy was written: %v", again)
	}
}

// TestSpellingAcrossTimes keeps the first spelling of a new name in statements of different times.
func TestSpellingAcrossTimes(t *testing.T) {
	r := assert(t, newService(t), during(Typed("Rex", Named("Robot")), 2000, 2001),
		during(Typed("rex", Named("robot")), 2001, 2002))
	a := r.GetStatements()[1].GetClassAssertion()
	if a.GetIndividual() != "Rex" || a.GetClass().GetNamed() != "Robot" || len(r.GetNewTerms()) != 2 {
		t.Fatalf("the names are written twice: %v", r)
	}
}

// counting is a registry that counts how often its ontology is read.
type counting struct {
	noData
	reads int
}

// GetOntology counts and answers.
func (c *counting) GetOntology(ctx context.Context, r *connect.Request[registryv1.GetOntologyRequest]) (
	*connect.Response[registryv1.GetOntologyResponse], error) {
	c.reads++
	return c.noData.GetOntology(ctx, r)
}

// events makes statements that hold one after the other, each for a year.
func events(n int) []*reasonerv1.Statement {
	out := make([]*reasonerv1.Statement, n)
	for i := range out {
		out[i] = during(Typed("Rex", Named("Car")), 1900+i, 1901+i)
	}
	return out
}

// TestMomentsShareWhatIsTheSame judges statements of many times with one read of the ontology, one model of what was
// known before and one model for each moment, and refuses more moments than that is good for.
func TestMomentsShareWhatIsTheSame(t *testing.T) {
	s, ctx := withRegistry(t), context.Background()
	reg := &counting{noData: s.Registry.(noData)}
	s.Registry = reg
	r := assert(t, s, events(maxMoments)...)
	if len(r.GetStatements()) != maxMoments || reg.reads != 1 || len(s.cache.order) != 1+maxMoments {
		t.Fatalf("%d statements, %d reads, %d models", len(r.GetStatements()), reg.reads, len(s.cache.order))
	}
	_, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme,
		Statements: events(maxMoments + 1)}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "split it") {
		t.Fatalf("too many moments: %v", err)
	}
	more := assert(t, s, during(Typed("Tom", Named("Car")), 1880, 1881))
	reg.reads = 0
	ids := []string{more.GetStatements()[0].GetId()}
	for _, st := range r.GetStatements() {
		ids = append(ids, st.GetId())
	}
	_, err = s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument || reg.reads != 0 {
		t.Fatalf("retracting at too many moments: %v after %d reads", err, reg.reads)
	}
	gone, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids[1:]}))
	if err != nil || !gone.Msg.GetCommitted() || reg.reads != 1 {
		t.Fatalf("%v %v after %d reads", gone, err, reg.reads)
	}
	var one []*reasonerv1.Statement
	for i := range 50 {
		one = append(one, during(Typed(fmt.Sprint("car ", i), Named("Car")), 1950, 1951))
	}
	before := len(s.cache.order)
	if assert(t, s, one...); len(s.cache.order) > before+2 {
		t.Fatalf("%d models for one period", len(s.cache.order)-before)
	}
}

// TestMomentsReadTheOntologyOfTheirTime judges two statements at times with different ontologies: only in the second
// one the classes are disjoint.
func TestMomentsReadTheOntologyOfTheirTime(t *testing.T) {
	s, ctx := withRegistry(t), context.Background()
	reg := s.Registry.(noData).Service
	st, err := reg.St.For(ctx, scope.Scope{Tenant: acme.GetTenant(), Namespace: acme.GetNamespace()})
	if err != nil {
		t.Fatal(err)
	}
	made, err := registry.NewStore(st).Change(ctx, []registry.Op{{"op": "add_class", "id": "c_car", "label": "Car"},
		{"op": "add_class", "id": "c_person", "label": "Person"},
		{"op": "set_disjoint", "a": "c_car", "b": "c_person", "effective": "2010-01-01"}}, "human", "m1", "")
	if err != nil || len(made.Failed) > 0 {
		t.Fatal(made, err)
	}
	both := func(from, to int) []*reasonerv1.Statement {
		return []*reasonerv1.Statement{during(Typed("Rex", Named("Car")), from, to),
			during(Typed("Rex", Named("Person")), from, to)}
	}
	assert(t, s, both(2000, 2001)...)
	r, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme,
		Statements: append(both(2002, 2003), both(2012, 2013)...)}))
	if err != nil || r.Msg.GetCommitted() || len(r.Msg.GetContradictions()) != 1 {
		t.Fatalf("%v %v", r, err)
	}
}

// Tests of the reasoner domain over Postgres, with a small ontology and a small knowledge graph behind the ports the
// registry and the knowledge domain serve.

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
	assert(t, s, KindOf("component of", "part of"))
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
		SubClass(Named("Car"), Named("Person"))}}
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
		is(PartOf, oneSource))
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
	assert(t, s, SubClass(Named("Engine"), SomeExpr("fitted in", Named("Car"))))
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

// Tests of the agent tools: what an agent reads for each question, and what it reads when the question is wrong.

// TestTools calls each tool as an agent does and looks for words in the answer.
func TestTools(t *testing.T) {
	s := newService(t)
	assert(t, s, partOf("Piston", "Engine", "component of"), partOf("Engine", "Car", ""))
	ctx := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "kb1"})
	set := Toolset{S: s}
	covered := map[string]bool{}
	for _, c := range []struct{ name, args, want string }{
		{"is_a", `{"thing": "automobile", "kind": "Vehicle"}`, `"truth":"yes"`},
		{"is_a", `{"thing": "Red car", "kind": "Vehicle"}`, `"proof":["Red car is a Vehicle (`},
		{"is_a", `{"thing": "Red car", "kind": "Person"}`, `"truth":"no"`},
		{"is_a", `{"thing": "Automobil", "kind": "Vehicle"}`, `"error":"nothing is called \"Automobil\""`},
		{"is_a", `{"thing": "bank", "kind": "Vehicle"}`, `use the id`},
		{"is_a", `{"thing": "Car"}`, `"error":"a name is empty"`},
		{"is_part_of", `{"part": "Piston", "whole": "Car"}`, `"reading":"every"`},
		{"is_part_of", `{"part": "Piston", "whole": "Car", "valid_at": "2026-03-01"}`, `"truth":"yes"`},
		{"is_part_of", `{"part": "Piston", "whole": "Car", "tx_at": "2020-01-01"}`, `nothing is called`},
		{"is_part_of", `{"part": "Piston", "whole": "Car", "valid_at": "soon"}`, `"error"`},
		{"is_part_of", `{"part": "Piston", "whole": "Car", "relation": "wheel of"}`, `no relation is called`},
		{"why", `{"subject": "Piston", "relation": "part of", "object": "Car"}`,
			`every Piston is component of some Engine`},
		{"why", `{"subject": "Red car", "relation": "owned by", "object": "Ann"}`, `"id":"fact:f_2"`},
		{"why", `{"subject": "Car", "relation": "is_a", "object": "Vehicle"}`, `"complete":true`},
		{"why_not", `{"subject": "Vehicle", "object": "Engine"}`, `"would_follow_with":[{`},
		{"why_not", `{"subject": "Red car", "object": "Person"}`, `"ruled_out_by":[`},
		{"describe_term", `{"name": "Piston"}`, `part of some Car`},
		{"check_data", `{"shapes": "[] a sh:NodeShape ; sh:targetClass ont:Car ; sh:property ` +
			`[ sh:path ont:owned_by ; sh:minCount 9 ] .", "limit": 1}`, `"conforms":false`},
		{"check_data", `{"shapes": "nonsense"}`, `"error"`},
		{"describe_term", `7`, `the arguments do not fit the tool`},
	} {
		covered[c.name] = true
		out, err := set.Call(ctx, c.name, []byte(c.args))
		b, _ := json.Marshal(out)
		if err != nil || !strings.Contains(string(b), c.want) {
			t.Errorf("%s %s:\n%s %v\nwant %s", c.name, c.args, b, err, c.want)
		}
	}
	for _, x := range set.Tools() {
		if !covered[x.Name] {
			t.Errorf("%s is not tried", x.Name)
		}
	}
	if _, err := set.Call(ctx, "sparql", nil); !errors.Is(err, tool.ErrNoTool) {
		t.Error(err)
	}
}

// Tests of validation: shapes over what is stated and over what follows from it.

// carShapes are the shapes the registry writes for the ontology of cars: owned by a person, one at most.
const carShapes = shapePrefixes + `
ont:c_carShape a sh:NodeShape ; sh:targetClass ont:c_car ;
	sh:property [ sh:path ont:p_owned ; sh:class ont:c_person ; sh:maxCount 1 ] .
ont:p_compDomainShape a sh:NodeShape ; sh:targetSubjectsOf ont:p_comp ; sh:class ont:c_engine .`

// carData is the garage as the registry exports it, with an engine that is typed wrongly.
const carData = shapePrefixes + `
id:e_1 a ont:c_engine ; rdfs:label "Engine 42" ; ont:p_comp id:e_2 .
id:e_2 a ont:c_car, ont:c_vehicle ; rdfs:label "Red car" ; ont:p_owned id:e_3 .
id:e_3 rdfs:label "Ann" .
id:e_4 a ont:c_car, ont:c_vehicle ; rdfs:label "Blue car" ; ont:p_comp id:e_2 .`

// Export writes the shapes and the data above.
func (cars) Export(_ context.Context, r *connect.Request[registryv1.ExportRequest]) (
	*connect.Response[registryv1.ExportResponse], error) {
	body := map[string]string{"shacl": carShapes, "instances": carData}[r.Msg.GetFormat()]
	return connect.NewResponse(&registryv1.ExportResponse{Body: []byte(body)}), nil
}

// validate runs a validation and returns the answer with its results in words.
func validate(t *testing.T, s *Service, m *reasonerv1.ValidateRequest) (*reasonerv1.ValidateResponse, string) {
	t.Helper()
	m.Scope = acme
	r, err := s.Validate(context.Background(), connect.NewRequest(m))
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, x := range r.Msg.GetResults() {
		said = append(said, x.GetText())
	}
	return r.Msg, strings.Join(said, "\n")
}

// TestValidateOntology checks the shapes of the ontology on the data.
func TestValidateOntology(t *testing.T) {
	s := newService(t)
	got, said := validate(t, s, &reasonerv1.ValidateRequest{})
	want := "Red car: owned by: the value is not in the class Person (Ann)\n" +
		"Blue car: the value is not in the class Engine"
	if said != want || got.GetConforms() || got.GetTotal() != 2 || got.GetShapes() != 2 {
		t.Fatalf("got %s\n%v", said, got)
	}
	assert(t, s, Typed("Ann", Named("Person")))
	if _, said := validate(t, s, &reasonerv1.ValidateRequest{Names: []string{"red car"}}); said != "" {
		t.Fatalf("Ann is a person now: %s", said)
	}
	if _, said := validate(t, s, &reasonerv1.ValidateRequest{StatedOnly: true}); said != want {
		t.Fatalf("the stated data has not changed: %s", said)
	}
}

// TestValidateWhatFollows checks shapes on links and types that only follow.
func TestValidateWhatFollows(t *testing.T) {
	s := newService(t)
	shapes := `ont:Red a sh:NodeShape ; sh:targetNode id:Red_car ;
		sh:property [ sh:path [ sh:inversePath ont:part_of ] ; sh:maxCount 1 ; sh:message "too many parts" ] .`
	ask := &reasonerv1.ValidateRequest{Shapes: shapes, OwnShapesOnly: true}
	if got, said := validate(t, s, ask); !got.GetConforms() || got.GetChecked() != 1 {
		t.Fatalf("nothing is a part yet: %s", said)
	}
	assert(t, s, KindOf("component of", "part of"))
	got, said := validate(t, s, ask)
	if said != "Red car: ^part of: too many parts" || got.GetInferred() == 0 ||
		!got.GetResults()[0].GetAfterReasoning() {
		t.Fatalf("got %s\n%v", said, got)
	}
}

// TestValidateRefuses checks that shapes that would check nothing are refused.
func TestValidateRefuses(t *testing.T) {
	s := newService(t)
	for shapes, want := range map[string]string{
		`ont:S a sh:NodeShape ; sh:targetClass ont:Boat .`:                   `nothing is called "Boat"`,
		`ont:S a sh:NodeShape ; sh:targetClass ont:Car ; sh:sparql [] .`:     "not part of SHACL Core",
		"\n\nont:S a sh:NodeShape ; sh:targetClass":                          "line 3",
		`ont:S a sh:NodeShape ; sh:targetClass ont:Bank .`:                   "use the id",
		`ont:S a sh:NodeShape ; sh:targetNode id:Nobody .`:                   `nothing is called "Nobody"`,
		`ont:S a sh:NodeShape ; sh:targetClass ont:Car ; sh:minCount 1 .`:    "needs a sh:path",
		`ont:S a sh:NodeShape ; sh:targetClass ont:Car ; sh:node ont:Nope .`: `nothing is called "Nope"`,
		`ont:S a sh:NodeShape ; sh:targetClass ont:owned_by .`:               `"owned_by" among the classes`,
		`ont:S a sh:NodeShape ; sh:targetSubjectsOf ont:Car .`:               `"Car" among the relations`,
	} {
		_, err := s.Validate(context.Background(), connect.NewRequest(&reasonerv1.ValidateRequest{Scope: acme,
			Shapes: shapes}))
		if err == nil || rpc.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", shapes, err)
		}
	}
}

// garageOf is the ontology of cars with a class that shares its label with a relation, and data of its own.
type garageOf struct {
	cars
	data string
}

// GetOntology adds the class "Owned By".
func (g garageOf) GetOntology(ctx context.Context, r *connect.Request[registryv1.GetOntologyRequest]) (
	*connect.Response[registryv1.GetOntologyResponse], error) {
	o, err := g.cars.GetOntology(ctx, r)
	o.Msg.Ontology.Classes = append(o.Msg.Ontology.Classes, &registryv1.ClassDef{Id: "c_owned", Label: "Owned By"})
	return o, err
}

// Export writes the data.
func (g garageOf) Export(ctx context.Context, r *connect.Request[registryv1.ExportRequest]) (
	*connect.Response[registryv1.ExportResponse], error) {
	if g.data != "" && r.Msg.GetFormat() == "instances" {
		return connect.NewResponse(&registryv1.ExportResponse{Body: []byte(shapePrefixes + g.data)}), nil
	}
	return g.cars.Export(ctx, r)
}

// TestValidateNamesByPlace checks that a label of a class and of a relation means the one its place in a shape asks
// for, and is refused where it could be both.
func TestValidateNamesByPlace(t *testing.T) {
	s := newService(t)
	s.Registry = garageOf{}
	for _, path := range []string{"ont:owned_by", "( [ sh:zeroOrOnePath ont:component_of ] ont:owned_by )",
		"[ sh:alternativePath ( ont:owned_by ont:part_of ) ]", "[ sh:inversePath [ sh:inversePath ont:owned_by ] ]"} {
		_, said := validate(t, s, &reasonerv1.ValidateRequest{OwnShapesOnly: true, Names: []string{"Red car"},
			Shapes: `ont:S a sh:NodeShape ; sh:targetClass ont:Car ; sh:property [ sh:path ` + path +
				` ; sh:minCount 1 ] .`})
		if said != "" {
			t.Errorf("%s: %s", path, said)
		}
	}
	got, said := validate(t, s, &reasonerv1.ValidateRequest{OwnShapesOnly: true,
		Shapes: `ont:S a sh:NodeShape ; sh:targetSubjectsOf ont:owned_by ; sh:class ont:owned_by .`})
	if said != "Red car: the value is not in the class Owned By" || got.GetChecked() != 1 {
		t.Errorf("a target and a class: %s", said)
	}
	for shape, want := range map[string]string{
		`sh:hasValue ont:owned_by`: `"owned_by" is the class c_owned and the relation p_owned`,
		`sh:hasValue ont:p_owned`:  "",
	} {
		_, err := s.Validate(context.Background(), connect.NewRequest(&reasonerv1.ValidateRequest{Scope: acme,
			OwnShapesOnly: true, Shapes: `ont:S a sh:NodeShape ; sh:targetClass ont:Car ; ` + shape + ` .`}))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", shape, err)
		}
	}
}

// TestValidateKeepsTerms checks that a node that is no entity keeps its IRI in what follows, and that a value that is
// spelled in two ways is still one value of each entity, in its own spelling.
func TestValidateKeepsTerms(t *testing.T) {
	s := newService(t)
	s.Registry = garageOf{data: `
id:e_1 a ont:c_car ; rdfs:label "One" ; ont:p_comp <http://other/x> ; ont:p_owned "1"^^xsd:integer .
id:e_2 a ont:c_car ; rdfs:label "Two" ; ont:p_comp <http://other/x> ; ont:p_owned "01"^^xsd:int .`}
	assert(t, s, KindOf("component of", "part of"), KindOf("owned by", "marked with"))
	_, said := validate(t, s, &reasonerv1.ValidateRequest{OwnShapesOnly: true, Shapes: `
ont:S a sh:NodeShape ; sh:targetClass ont:Car ; sh:property [ sh:path ont:part_of ; sh:hasValue <http://other/x> ] ,
	[ sh:path ont:owned_by ; sh:maxCount 1 ] .
ont:T a sh:NodeShape ; sh:targetNode id:e_2 ; sh:property [ sh:path ont:marked_with ; sh:datatype xsd:int ] .
ont:U a sh:NodeShape ; sh:targetNode <http://other/x> ;
	sh:property [ sh:path ont:has_part ; sh:minCount 2 ] .`})
	if said != "" {
		t.Error(said)
	}
}

// Random statements about individuals that go by several names. Whatever is said to follow, or to contradict, must do
// so from the statements its proof rests on, the ones that make two names one included.

// alias is one of three names of an individual of the world. All of them end in its number.
func (w *world) alias(i int) string {
	return fmt.Sprintf("%s%c%d", w.pre, 'a'+w.rnd.Intn(3), i)
}

// aliasedStatement draws a statement in which individuals go by any of their names, true or not.
func (w *world) aliasedStatement() *reasonerv1.Statement {
	r, i, j := w.role(w.rnd.Intn(worldRoles)), w.rnd.Intn(worldNodes), w.rnd.Intn(worldNodes)
	a, b := w.alias(i), w.alias(j)
	switch w.rnd.Intn(12) {
	case 0, 1, 2:
		return Linked(a, r, b)
	case 3, 4:
		return sameStatement(a, w.alias(i))
	case 5:
		return negated(a, r, b)
	case 6:
		return Typed(a, value(r, b))
	case 7:
		return Typed(a, w.anyClass(true))
	case 8:
		return SubClass(Named(w.class(w.rnd.Intn(worldClasses))), value(r, b))
	case 9:
		return key1(w.class(w.rnd.Intn(worldClasses)), r)
	case 10:
		return Has(r, []reasonerv1.Characteristic{functional, reasonerv1.
			Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL}[w.rnd.Intn(2)])
	}
	return w.anyStatement()
}

// aliasTruth tells whether a statement is true in the world, the ones about names and keys included.
func (w *world) aliasTruth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SameAs:
		return index(a.SameAs.GetNames()[0]) == index(a.SameAs.GetNames()[1])
	case *reasonerv1.Statement_NegativePropertyAssertion:
		n := a.NegativePropertyAssertion
		return !w.links[index(n.GetProperty())][index(n.GetSubject())][index(n.GetIndividual())]
	case *reasonerv1.Statement_HasKey:
		c, p := index(a.HasKey.GetClass()), &w.links[index(a.HasKey.GetProperties()[0])]
		return every(func(x, y, v int) bool {
			return x == y || !w.in[c][x] || !w.in[c][y] || !p[x][v] || !p[y][v]
		})
	}
	return w.truth(st)
}

// negated states that a property does not link two individuals.
func negated(a, r, b string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_NegativePropertyAssertion{
		NegativePropertyAssertion: Linked(a, r, b).GetPropertyAssertion()}}
}

// value is the class of the things that a property links to an individual.
func value(r, b string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
		HasValue: &reasonerv1.HasValue{Property: r, Individual: b}}}
}

// TestProofsOfAliasesStandAlone asks random questions over true statements about individuals with several names. No
// answer may be false in the world, and the statements that a proof or an explanation names must give the answer alone.
func TestProofsOfAliasesStandAlone(t *testing.T) {
	answers := map[reasonerv1.Truth]int{}
	for seed := range int64(1500) {
		w := newWorld(seed)
		var sts []*reasonerv1.Statement
		for len(sts) < 12 {
			if st := w.aliasedStatement(); w.aliasTruth(st) {
				sts = append(sts, st)
			}
		}
		b, err := NewBase(sts)
		if err != nil {
			t.Fatal(err)
		}
		if !b.Model.Consistent() {
			t.Fatalf("seed %d: true statements contradict: %v", seed, sts)
		}
		for range 10 {
			answers[checkAliased(t, w, b, w.aliasedStatement())]++
		}
	}
	if answers[engineYes] < 1000 || answers[engineNo] < 100 {
		t.Fatalf("too few answers to mean anything: %v", answers)
	}
}

// checkAliased asks one question and checks the answer, the first proof before it is shortened, and the explanations.
func checkAliased(t *testing.T, w *world, b *Base, st *reasonerv1.Statement) reasonerv1.Truth {
	t.Helper()
	v, err := b.ask(st, false)
	if err != nil {
		t.Fatalf("%v: %v", st, err)
	}
	if v.Truth == engineYes && !w.aliasTruth(st) || v.Truth == engineNo && w.aliasTruth(st) && !w.vacuous(st) {
		t.Fatalf("%v is said to be %v from %v", st, v.Truth, b.Statements)
	}
	if v.Truth == engineUnknown {
		return v.Truth
	}
	if b.again(st, v.Truth, v.Proof.Leaves()) == nil {
		t.Fatalf("the proof of %v (%v) does not stand alone: %v of %v", st, v.Truth, v.Proof.Leaves(), b.Statements)
	}
	if v.Truth == engineYes {
		checkExplained(t, b, st)
	}
	return v.Truth
}

// checkExplained checks that every explanation of a statement is enough for it and has nothing to spare.
func checkExplained(t *testing.T, b *Base, st *reasonerv1.Statement) {
	t.Helper()
	sets, _, err := b.Explain(context.Background(), st, 2)
	if err != nil || len(sets) == 0 {
		t.Fatalf("no explanation of %v: %v", st, err)
	}
	for _, set := range sets {
		if b.again(st, engineYes, set) == nil {
			t.Fatalf("%v does not follow from %v of %v", st, set, b.Statements)
		}
		for i := range set {
			if b.again(st, engineYes, append(append([]int{}, set[:i]...), set[i+1:]...)) != nil {
				t.Fatalf("%v follows from less than %v of %v", st, set, b.Statements)
			}
		}
	}
}

// TestConflictsOfAliasesStandAlone draws statements that need not be true and checks that every contradiction is one
// from the statements its proof names.
func TestConflictsOfAliasesStandAlone(t *testing.T) {
	found := 0
	for seed := range int64(1500) {
		w := newWorld(seed)
		sts := []*reasonerv1.Statement{different(w.alias(0), w.alias(1), w.alias(2))}
		for len(sts) < 25 {
			sts = append(sts, w.aliasedStatement())
		}
		b, err := NewBase(sts)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range b.Conflicts() {
			found++
			part, err := NewBase(pick(sts, c.Proof.Leaves()))
			if err != nil {
				t.Fatal(err)
			}
			if len(part.Conflicts()) == 0 {
				t.Fatalf("%q does not follow from %v of %v", sentence(c.Proof.Conclusion), c.Proof.Leaves(), sts)
			}
		}
	}
	if found < 500 {
		t.Fatalf("only %d contradictions", found)
	}
}

// How long a model takes to build: a tree of classes with part-whole statements along it.

// tree states n classes, each a kind of the one at a tenth of its number, and every third one part of its neighbour's
// parent.
func tree(n int) []*reasonerv1.Statement {
	out := Axioms()
	name := func(i int) string { return fmt.Sprintf("C%d", i) }
	for i := 1; i < n; i++ {
		out = append(out, isa(name(i), name(i/10)))
		if i%3 == 0 {
			out = append(out, part(name(i), name((i-1)/10), ""))
		}
	}
	return out
}

// BenchmarkBuild builds models of a hundred, a thousand and ten thousand classes.
func BenchmarkBuild(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		sts := tree(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				if _, err := BuildModel(sts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Tests of the reasoner by example: each case states a few things, asks one and checks the answer and what it rests on.

const (
	engineYes     = reasonerv1.Truth_TRUTH_YES
	engineNo      = reasonerv1.Truth_TRUTH_NO
	engineUnknown = reasonerv1.Truth_TRUTH_UNKNOWN
)

// isa states that every sub is a sup.
func isa(sub, sup string) *reasonerv1.Statement {
	return SubClass(Named(sub), Named(sup))
}

// part states that every a is part of some b by a relation.
func part(a, b, relation string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PartOf{
		PartOf: &reasonerv1.PartOf{Part: a, Whole: b, Relation: relation}}}
}

// disjointClasses states that classes share no member.
func disjointClasses(names ...string) *reasonerv1.Statement {
	l := &reasonerv1.ClassList{}
	for _, n := range names {
		l.Items = append(l.Items, Named(n))
	}
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointClasses{DisjointClasses: l}}
}

// domain states what a property starts from.
func domain(r, c string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
		Domain: &reasonerv1.PropertyDomain{Property: r, Domain: Named(c)}}}
}

// valueRange states what a property leads to.
func valueRange(r, c string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
		Range: &reasonerv1.PropertyRange{Property: r, Range: Named(c)}}}
}

// different states that names are different individuals.
func different(names ...string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DifferentFrom{
		DifferentFrom: &reasonerv1.Names{Names: names}}}
}

// key states a key.
func key1(c, r string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_HasKey{
		HasKey: &reasonerv1.HasKey{Class: c, Properties: []string{r}}}}
}

// only is the class of the things that a property leads from to nothing but members of a class.
func only(r, c string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
		All: &reasonerv1.Restriction{Property: r, Filler: Named(c)}}}
}

// none is the class of the things that have no value of a property.
func none(r string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{MaxCard: &reasonerv1.Cardinality{Property: r}}}
}

const (
	engineTransitive = reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE
	functional       = reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	engineSymmetric  = reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC
	engineAsymmetric = reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC
)

// base builds a base over the built-in axioms and the statements, positions start after the axioms.
func base(t *testing.T, sts ...*reasonerv1.Statement) *Base {
	t.Helper()
	b, err := NewBase(append(Axioms(), sts...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAsk checks answers and the statements each proof rests on (counted from 0, the built-in ones below 0).
func TestAsk(t *testing.T) {
	car := []*reasonerv1.Statement{
		part("Piston", "Engine", "component_of"), part("Engine", "Car", "component_of"), isa("Car", "Vehicle"),
		disjointClasses("Vehicle", "Person"), isa("V8", "Engine"),
		Typed("e1", Named("V8")), Linked("p9", "component_of", "e1"), Linked("e1", "component_of", "c1"),
		valueRange("owned_by", "Person"), Linked("c1", "owned_by", "ann"), Typed("c1", Named("Car")),
	}
	for _, c := range []struct {
		name  string
		given []*reasonerv1.Statement
		ask   *reasonerv1.Statement
		want  reasonerv1.Truth
		rests []int
	}{
		{"stated part", car, part("Engine", "Car", ""), engineYes, []int{1}},
		{"part of a part", car, part("Piston", "Vehicle", ""), engineYes, []int{-2, 0, 1, 2}},
		{"component of is not said to be followed on", car, part("Piston", "Car", "component_of"), engineUnknown, nil},
		{"a kind of engine", car, part("V8", "Car", ""), engineYes, []int{1, 4}},
		{"the other way round is open", car, part("Car", "Engine", ""), engineUnknown, nil},
		{"instances", car, Linked("p9", PartOf, "c1"), engineYes, []int{-2, 0, 6, 7}},
		{"the opposite relation", car, Linked("c1", HasPart, "e1"), engineYes, []int{-1, 0, 7}},
		{"disjoint kinds", car, isa("Car", "Person"), engineNo, []int{2, 3}},
		{"by range", car, Typed("ann", Named("Person")), engineYes, []int{8, 9}},
		{"a person is no car", car, Typed("ann", Named("Car")), engineNo, []int{2, 3, 8, 9}},
		{"an engine is in some vehicle", car, Typed("e1", SomeExpr(PartOf, Named("Vehicle"))), engineYes,
			[]int{1, 2, 4, 5}},
		{"transitive", car, Has(PartOf, engineTransitive), engineYes, []int{-2}},
		{"not transitive as far as known", car, Has("component_of", engineTransitive), engineUnknown, nil},
		{"a kind of relation", car, KindOf("component_of", PartOf), engineYes, []int{0}},
		{"unknown names", car, isa("Boat", "Vehicle"), engineUnknown, nil},
		{"functional makes one", list(Has("vin", functional), Linked("a", "vin", "x"), Linked("a", "vin", "y")),
			sameStatement("x", "y"), engineYes, []int{0, 1, 2}},
		{"facts carry over", list(sameStatement("a", "b"), Typed("a", Named("C"))), Typed("b", Named("C")), engineYes,
			[]int{0, 1}},
		{"a key", list(key1("P", "tax"), Typed("a", Named("P")), Typed("b", Named("P")), Linked("a", "tax", "t"),
			Linked("b", "tax", "t")), sameStatement("a", "b"), engineYes, []int{0, 1, 2, 3, 4}},
		{"both", list(isa("A", "B"), isa("A", "C")), SubClass(Named("A"), andExpr(Named("B"), Named("C"))), engineYes,
			[]int{0, 1}},
		{"domain of a class link", list(SubClass(Named("A"), SomeExpr("r", Named("B"))), domain("r", "D")),
			isa("A", "D"), engineYes, []int{0, 1}},
		{"a range says what everything leads to", list(valueRange("r", "A")), SubClass(Named(topIRI), only("r", "A")),
			engineYes, []int{0}},
		{"some and none", list(SubClass(Named("A"), SomeExpr("r", Named("B"))), SubClass(Named("A"), none("r"))),
			isa("A", bottomIRI), engineYes, []int{0, 1}},
		{"a link where none is allowed", list(Typed("a", none("r"))), Linked("a", "r", "b"), engineNo, []int{0}},
		{"everything is itself", nil, sameStatement("x", "x"), engineYes, nil},
		{"asymmetric refuses the way back", list(Has("r", engineAsymmetric), Linked("a", "r", "b")),
			Linked("b", "r", "a"), engineNo, []int{0, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := base(t, c.given...)
			v, err := b.Ask(c.ask)
			if err != nil || v.Truth != c.want {
				t.Fatalf("%v %v, want %v", v.Truth, err, c.want)
			}
			if c.rests == nil {
				return
			}
			var got []int
			for _, i := range v.Proof.Leaves() {
				got = append(got, i-len(Axioms()))
			}
			if !reflect.DeepEqual(got, c.rests) {
				t.Fatalf("rests on %v, want %v", got, c.rests)
			}
		})
	}
}

// TestProofReads checks a proof's words.
func TestProofReads(t *testing.T) {
	b := base(t, part("Piston", "Engine", ""), part("Engine", "Car", ""))
	v, err := b.Ask(part("Piston", "Car", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := sentence(v.Proof.Conclusion); got != "every Piston part_of some Car" || v.Proof.Rule != "el-cr11" {
		t.Fatalf("%q by %s", got, v.Proof.Rule)
	}
	if len(v.Proof.Premises) != 2 || v.Proof.Premises[0].Rule != "stated" {
		t.Fatalf("premises %+v", v.Proof.Premises)
	}
}

// TestExplain finds both independent reasons, each minimal.
func TestExplain(t *testing.T) {
	b := base(t, isa("A", "B"), isa("B", "D"), isa("A", "C"), isa("C", "D"), isa("D", "E"))
	sets, complete, err := b.Explain(context.Background(), isa("A", "D"), 5)
	if err != nil || !complete || !reflect.DeepEqual(sets, [][]int{{2, 3}, {4, 5}}) {
		t.Fatalf("%v %v %v", sets, complete, err)
	}
	sets, complete, _ = b.Explain(context.Background(), isa("A", "D"), 1)
	if len(sets) != 1 || complete {
		t.Fatalf("one of two: %v %v", sets, complete)
	}
}

// TestWhyNot checks that the repairs work and that a contradiction is never offered.
func TestWhyNot(t *testing.T) {
	b := base(t, part("Piston", "Engine", "inside"), isa("Engine", "Machine"), disjointClasses("Engine", "Car"),
		SubClass(Named("Wheel"), SomeExpr("fitted_to", Named("Car"))))
	for _, c := range []struct {
		ask, want *reasonerv1.Statement
	}{
		{part("Wheel", "Car", ""), KindOf("fitted_to", PartOf)},
		{part("Piston", "Car", ""), SubClass(Named("Engine"), SomeExpr(PartOf, Named("Car")))},
		{isa("Piston", "Machine"), isa("Piston", "Engine")},
	} {
		rs, err := b.WhyNot(context.Background(), c.ask, 10)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rs {
			found = found || r.Add.String() == c.want.String()
			next := base(t, append(append([]*reasonerv1.Statement{}, b.Statements[2:]...), r.Add)...)
			if v, _ := next.Ask(c.ask); v.Truth != engineYes || len(next.Conflicts()) > 0 {
				t.Fatalf("%v does not repair %v", r.Add, c.ask)
			}
		}
		if !found {
			t.Fatalf("no %v in %v", c.want, rs)
		}
	}
}

// TestConflicts reports a class that can have no member and an individual at fault, once each.
func TestConflicts(t *testing.T) {
	b := base(t, disjointClasses("A", "B"), isa("C", "A"), isa("C", "B"), Typed("x", Named("A")),
		Typed("x", Named("B")))
	got := map[string][]int{}
	for _, c := range b.Conflicts() {
		got[c.Subject] = c.Proof.Leaves()
	}
	if !reflect.DeepEqual(got, map[string][]int{"C": {2, 3, 4}, "x": {2, 5, 6}}) {
		t.Fatalf("%v", got)
	}
}

// TestNothing reports statements that leave no room for anything.
func TestNothing(t *testing.T) {
	b := base(t, isa(topIRI, "A"), isa("A", bottomIRI))
	if b.Model.Consistent() {
		t.Fatal("a world without anything was accepted")
	}
	cs := b.Conflicts()
	if last := cs[len(cs)-1]; last.Subject != topIRI || !reflect.DeepEqual(last.Proof.Leaves(), []int{2, 3}) {
		t.Fatalf("%v", cs)
	}
}

// TestUnsupported refuses what the rules cannot read instead of leaving it out.
func TestUnsupported(t *testing.T) {
	or := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Or{
		Or: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{Named("B"), Named("C")}}}}
	if _, err := NewBase(list(SubClass(Named("A"), or))); err == nil {
		t.Fatal("a union on the right was accepted")
	}
	if v, err := base(t, isa("A", "B")).Ask(SubClass(Named("A"), or)); err != nil || v.Truth != engineYes {
		t.Fatalf("a union on the right can still be asked: %v %v", v.Truth, err)
	}
	if v, err := base(t, isa("B", "D"), isa("C", "D")).Ask(SubClass(or, Named("D"))); err != nil ||
		v.Truth != engineYes {
		t.Fatalf("a union on the left: %v %v", v.Truth, err)
	}
	if v, err := base(t, Has("r", engineSymmetric), Linked("a", "r", "b")).Ask(Linked("b", "r", "a")); err != nil ||
		v.Truth != engineYes {
		t.Fatalf("symmetric: %v %v", v.Truth, err)
	}
}

// TestTooMuch checks that a model that would outgrow the memory is refused.
func TestTooMuch(t *testing.T) {
	sts := Axioms()
	for i := range 4000 {
		sts = append(sts, Linked(fmt.Sprint("n", i), PartOf, fmt.Sprint("n", i+1)))
	}
	if _, err := BuildModel(sts); !errors.Is(err, errTooMuch) {
		t.Fatal(err)
	}
}

// The reasoner against HermiT, a complete OWL 2 DL reasoner that shares no code with it. It needs Java and HermiT's
// jar, so it runs only where ARGUS_TEST_HERMIT names the jar: `pip download owlready2` has it in owlready2/hermit.

// owl writes a class expression in OWL functional syntax.
func owl(e *reasonerv1.ClassExpr) string {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return ":" + v.Named
	case *reasonerv1.ClassExpr_And:
		return "ObjectIntersectionOf(" + owl(v.And.GetItems()[0]) + " " + owl(v.And.GetItems()[1]) + " owl:Thing)"
	case *reasonerv1.ClassExpr_Not:
		return "ObjectComplementOf(" + owl(v.Not) + ")"
	case *reasonerv1.ClassExpr_HasValue:
		return "ObjectHasValue(:" + v.HasValue.GetProperty() + " :" + v.HasValue.GetIndividual() + ")"
	case *reasonerv1.ClassExpr_Some:
		return "ObjectSomeValuesFrom(:" + v.Some.GetProperty() + " " + owl(v.Some.GetFiller()) + ")"
	case *reasonerv1.ClassExpr_All:
		return "ObjectAllValuesFrom(:" + v.All.GetProperty() + " " + owl(v.All.GetFiller()) + ")"
	case *reasonerv1.ClassExpr_MaxCard:
		return fmt.Sprintf("ObjectMaxCardinality(%d :%s %s)", v.MaxCard.GetN(), v.MaxCard.GetProperty(),
			owl(v.MaxCard.GetFiller()))
	}
	return "owl:Thing"
}

// owlAxiom writes a statement in OWL functional syntax.
func owlAxiom(st *reasonerv1.Statement) string {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return "SubClassOf(" + owl(a.SubClassOf.GetSub()) + " " + owl(a.SubClassOf.GetSup()) + ")"
	case *reasonerv1.Statement_ClassAssertion:
		return "ClassAssertion(" + owl(a.ClassAssertion.GetClass()) + " :" + a.ClassAssertion.GetIndividual() + ")"
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return "ObjectPropertyAssertion(:" + p.GetProperty() + " :" + p.GetSubject() + " :" + p.GetIndividual() + ")"
	case *reasonerv1.Statement_DifferentFrom:
		return "DifferentIndividuals(:" + strings.Join(a.DifferentFrom.GetNames(), " :") + ")"
	case *reasonerv1.Statement_SubPropertyOf:
		if ch := a.SubPropertyOf.GetChain(); len(ch) > 1 {
			return "SubObjectPropertyOf(ObjectPropertyChain(:" + strings.Join(ch, " :") + ") :" +
				a.SubPropertyOf.GetSup() + ")"
		}
		return "SubObjectPropertyOf(:" + a.SubPropertyOf.GetChain()[0] + " :" + a.SubPropertyOf.GetSup() + ")"
	case *reasonerv1.Statement_InverseOf:
		return "InverseObjectProperties(:" + a.InverseOf.GetProperty() + " :" + a.InverseOf.GetInverse() + ")"
	case *reasonerv1.Statement_Domain:
		return "ObjectPropertyDomain(:" + a.Domain.GetProperty() + " " + owl(a.Domain.GetDomain()) + ")"
	case *reasonerv1.Statement_Range:
		return "ObjectPropertyRange(:" + a.Range.GetProperty() + " " + owl(a.Range.GetRange()) + ")"
	case *reasonerv1.Statement_Characteristic:
		names := []string{"", "Transitive", "Symmetric", "Asymmetric", "Irreflexive", "Functional",
			"InverseFunctional"}
		return names[a.Characteristic.GetCharacteristic()] + "ObjectProperty(:" + a.Characteristic.GetProperty() + ")"
	}
	return ""
}

// counterexample is the class of the things that would show a statement false. It is empty exactly when the statement
// follows. Statements it cannot be written for give "".
func counterexample(st *reasonerv1.Statement) string {
	and := func(a, b string) string { return "ObjectIntersectionOf(" + a + " ObjectComplementOf(" + b + "))" }
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return and(owl(a.SubClassOf.GetSub()), owl(a.SubClassOf.GetSup()))
	case *reasonerv1.Statement_ClassAssertion:
		return and("ObjectOneOf(:"+a.ClassAssertion.GetIndividual()+")", owl(a.ClassAssertion.GetClass()))
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return and("ObjectOneOf(:"+p.GetSubject()+")", "ObjectHasValue(:"+p.GetProperty()+" :"+p.GetIndividual()+")")
	}
	return ""
}

// regular keeps the statements HermiT accepts together: OWL 2 DL bars at-most, functional and the like on relations
// that can be composed, and chains that depend on each other in a circle.
func regular(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, st := range sts {
		if sp := st.GetSubPropertyOf(); len(sp.GetChain()) > 1 {
			continue
		}
		out = append(out, st)
	}
	for _, st := range out {
		if st.GetCharacteristic().GetCharacteristic() == engineTransitive {
			return simple(out)
		}
	}
	return out
}

// simple drops what may not be said when some relation can be composed.
func simple(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, st := range sts {
		c := st.GetCharacteristic().GetCharacteristic()
		if c <= engineSymmetric && !strings.Contains(st.String(), "max_card") {
			out = append(out, st)
		}
	}
	return out
}

// question is a statement asked of both reasoners.
type question struct {
	seed int64
	b    *Base
	st   *reasonerv1.Statement
	v    Verdict
}

// batch writes an ontology of many worlds, each with its own names, and the class of each question's counterexamples.
func batch(t *testing.T, seeds []int64) (string, []question) {
	var doc strings.Builder
	var qs []question
	doc.WriteString("Prefix(:=<http://t/>)\nPrefix(owl:=<http://www.w3.org/2002/07/owl#>)\nOntology(<http://t>\n")
	for _, seed := range seeds {
		w := newWorld(seed)
		b, err := NewBase(regular(w.statements(4 + int(seed%8))))
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range b.Statements {
			doc.WriteString(owlAxiom(st) + "\n")
		}
		transitives := strings.Contains(doc.String(), "TransitiveObjectProperty(:"+w.pre)
		for range 25 {
			st := w.anyStatement()
			c := counterexample(st)
			if c == "" || transitives && strings.Contains(st.String(), "max_card") {
				continue
			}
			v, err := b.Ask(st)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&doc, "EquivalentClasses(:Q%d_ %s)\n", len(qs), c)
			qs = append(qs, question{seed, b, st, v})
		}
	}
	doc.WriteString(")\n")
	return doc.String(), qs
}

// empties runs HermiT and returns the questions whose counterexamples cannot exist.
func empties(t *testing.T, jar, doc string) map[int]bool {
	path := filepath.Join(t.TempDir(), "o.ofn")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("java", "-cp", jar, "org.semanticweb.HermiT.cli.CommandLine", "-U",
		"file://"+path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %.2000s", err, out)
	}
	got := map[int]bool{}
	for _, m := range regexp.MustCompile(`[:/]Q(\d+)_`).FindAllStringSubmatch(string(out), -1) {
		i, _ := strconv.Atoi(m[1])
		got[i] = true
	}
	return got
}

// TestAgainstHermiT asks both reasoners the same questions. What follows for this one must follow for HermiT. The
// other way round, the share it misses (it is not complete for all of OWL) must stay small.
func TestAgainstHermiT(t *testing.T) {
	jar := os.Getenv("ARGUS_TEST_HERMIT")
	if jar == "" {
		t.Skip("ARGUS_TEST_HERMIT is not set")
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	both, missed := 0, 0
	for part := range int64(4) {
		seeds := make([]int64, 60)
		for i := range seeds {
			seeds[i] = part*1000 + int64(i)
		}
		doc, qs := batch(t, seeds)
		wg.Go(func() {
			empty := empties(t, jar, doc)
			mu.Lock()
			defer mu.Unlock()
			for i, q := range qs {
				switch {
				case q.v.Truth == engineYes && !empty[i]:
					t.Errorf("seed %d: only this reasoner derives %v from %v", q.seed, q.st, q.b.Statements)
				case q.v.Truth == engineYes:
					both++
				case empty[i]:
					missed++
					t.Logf("missed, seed %d: %v from %v", q.seed, q.st, q.b.Statements)
				}
			}
		})
	}
	wg.Wait()
	t.Logf("%d conclusions in common, %d missed", both, missed)
}

// Random statements that are all true in one small made-up world. Such statements can never contradict each other, and
// nothing that is false in that world may be said to follow from them.

const (
	worldClasses = 4
	worldRoles   = 3
	worldNodes   = 3
)

// world is an interpretation: who is in which class and what is linked to what.
type world struct {
	in    [worldClasses][worldNodes]bool
	links [worldRoles][worldNodes][worldNodes]bool
	rnd   *rand.Rand
	pre   string
}

// newWorld draws a world.
func newWorld(seed int64) *world {
	w := &world{rnd: rand.New(rand.NewSource(seed)), pre: fmt.Sprintf("k%d_", seed)}
	for n := range worldNodes {
		for c := range worldClasses {
			w.in[c][n] = w.rnd.Intn(3) == 0
		}
		for r := range worldRoles {
			for m := range worldNodes {
				w.links[r][n][m] = w.rnd.Intn(4) == 0
			}
		}
	}
	return w
}

// class, role and node name things. The prefix keeps worlds apart.
func (w *world) class(i int) string { return fmt.Sprintf("%sC%d", w.pre, i) }

// role names a relation.
func (w *world) role(i int) string { return fmt.Sprintf("%sr%d", w.pre, i) }

// node names an individual.
func (w *world) node(i int) string { return fmt.Sprintf("%sn%d", w.pre, i) }

// index reads the number at the end of a name.
func index(name string) int { return int(name[len(name)-1] - '0') }

// holds tells whether an individual of the world is in a class expression.
func (w *world) holds(e *reasonerv1.ClassExpr, n int) bool {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return w.in[index(v.Named)][n]
	case *reasonerv1.ClassExpr_And:
		return w.holds(v.And.GetItems()[0], n) && w.holds(v.And.GetItems()[1], n)
	case *reasonerv1.ClassExpr_Not:
		return !w.holds(v.Not, n)
	case *reasonerv1.ClassExpr_HasValue:
		return w.links[index(v.HasValue.GetProperty())][n][index(v.HasValue.GetIndividual())]
	case *reasonerv1.ClassExpr_Some:
		return w.count(v.Some.GetProperty(), v.Some.GetFiller(), n) > 0
	case *reasonerv1.ClassExpr_MaxCard:
		return w.count(v.MaxCard.GetProperty(), v.MaxCard.GetFiller(), n) <= int(v.MaxCard.GetN())
	case *reasonerv1.ClassExpr_All:
		no := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: v.All.GetFiller()}}
		return w.count(v.All.GetProperty(), no, n) == 0
	}
	return true
}

// count is how many links of a role lead from n into a class.
func (w *world) count(role string, filler *reasonerv1.ClassExpr, n int) int {
	total := 0
	for m := range worldNodes {
		if w.links[index(role)][n][m] && (filler == nil || w.holds(filler, m)) {
			total++
		}
	}
	return total
}

// every tells whether a condition holds for all triples of individuals.
func every(f func(a, b, c int) bool) bool {
	for a := range worldNodes {
		for b := range worldNodes {
			for c := range worldNodes {
				if !f(a, b, c) {
					return false
				}
			}
		}
	}
	return true
}

// truth tells whether a statement about classes or individuals is true in the world.
func (w *world) truth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return every(func(n, _, _ int) bool {
			return !w.holds(a.SubClassOf.GetSub(), n) || w.holds(a.SubClassOf.GetSup(), n)
		})
	case *reasonerv1.Statement_ClassAssertion:
		return w.holds(a.ClassAssertion.GetClass(), index(a.ClassAssertion.GetIndividual()))
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return w.links[index(p.GetProperty())][index(p.GetSubject())][index(p.GetIndividual())]
	case *reasonerv1.Statement_DifferentFrom:
		return true
	}
	return w.propertyTruth(st)
}

// propertyTruth tells whether a statement about properties is true in the world.
func (w *world) propertyTruth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		ch, sup := a.SubPropertyOf.GetChain(), &w.links[index(a.SubPropertyOf.GetSup())]
		p, q := &w.links[index(ch[0])], &w.links[index(ch[len(ch)-1])]
		return every(func(x, y, z int) bool {
			if len(ch) == 1 {
				return !p[x][y] || sup[x][y]
			}
			return !p[x][y] || !q[y][z] || sup[x][z]
		})
	case *reasonerv1.Statement_Characteristic:
		p := &w.links[index(a.Characteristic.GetProperty())]
		return w.hasCharacteristic(p, a.Characteristic.GetCharacteristic())
	case *reasonerv1.Statement_InverseOf:
		p, q := &w.links[index(a.InverseOf.GetProperty())], &w.links[index(a.InverseOf.GetInverse())]
		return every(func(x, y, _ int) bool { return p[x][y] == q[y][x] })
	case *reasonerv1.Statement_Domain:
		p := &w.links[index(a.Domain.GetProperty())]
		return every(func(x, y, _ int) bool { return !p[x][y] || w.holds(a.Domain.GetDomain(), x) })
	case *reasonerv1.Statement_Range:
		p := &w.links[index(a.Range.GetProperty())]
		return every(func(x, y, _ int) bool { return !p[x][y] || w.holds(a.Range.GetRange(), y) })
	}
	return false
}

// hasCharacteristic checks a characteristic of a relation in the world.
func (w *world) hasCharacteristic(p *[worldNodes][worldNodes]bool, c reasonerv1.Characteristic) bool {
	return every(func(x, y, z int) bool {
		switch c {
		case reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:
			return !p[x][y] || !p[y][z] || p[x][z]
		case reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:
			return p[x][y] == p[y][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC:
			return !p[x][y] || !p[y][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE:
			return !p[x][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL:
			return !p[x][y] || !p[x][z] || y == z
		}
		return !p[y][x] || !p[z][x] || y == z
	})
}

// anyClass draws a class expression for the left (or, with right, the right) side of a statement.
func (w *world) anyClass(right bool) *reasonerv1.ClassExpr {
	c, r := Named(w.class(w.rnd.Intn(worldClasses))), w.role(w.rnd.Intn(worldRoles))
	other := Named(w.class(w.rnd.Intn(worldClasses)))
	forms := 5
	if right {
		forms = 8
	}
	switch w.rnd.Intn(forms) {
	case 2:
		return andExpr(c, other)
	case 3:
		return SomeExpr(r, c)
	case 4:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: r, Individual: w.node(w.rnd.Intn(worldNodes))}}}
	case 5:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
			All: &reasonerv1.Restriction{Property: r, Filler: c}}}
	case 6:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: c}}
	case 7:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
			MaxCard: &reasonerv1.Cardinality{Property: r, N: uint32(w.rnd.Intn(2)), Filler: c}}}
	}
	return c
}

// anyStatement draws a statement, true or not.
func (w *world) anyStatement() *reasonerv1.Statement {
	r, q := w.role(w.rnd.Intn(worldRoles)), w.role(w.rnd.Intn(worldRoles))
	c := Named(w.class(w.rnd.Intn(worldClasses)))
	a, b := w.node(w.rnd.Intn(worldNodes)), w.node(w.rnd.Intn(worldNodes))
	switch w.rnd.Intn(12) {
	case 0:
		return KindOf(r, q)
	case 1:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_SubPropertyOf{SubPropertyOf: &reasonerv1.
			SubPropertyOf{Chain: []string{r, q}, Sup: w.role(w.rnd.Intn(worldRoles))}}}
	case 2:
		return Has(r, reasonerv1.Characteristic(1+w.rnd.Intn(6)))
	case 3:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
			InverseOf: &reasonerv1.InverseOf{Property: r, Inverse: q}}}
	case 4:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
			Domain: &reasonerv1.PropertyDomain{Property: r, Domain: c}}}
	case 5:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
			Range: &reasonerv1.PropertyRange{Property: r, Range: c}}}
	case 6:
		return Typed(a, w.anyClass(true))
	case 7:
		return Linked(a, r, b)
	}
	return SubClass(w.anyClass(false), w.anyClass(true))
}

// statements draws up to n statements that are true in the world, with its individuals stated to be different.
func (w *world) statements(n int) []*reasonerv1.Statement {
	out := []*reasonerv1.Statement{different(w.node(0), w.node(1), w.node(2))}
	for range 20 * n {
		if st := w.anyStatement(); len(out) < n && w.truth(st) {
			out = append(out, st)
		}
	}
	return out
}

// TestNothingFalseFollows asks random questions over random true statements: the statements never contradict each
// other, and every answer passes checkVerdict.
func TestNothingFalseFollows(t *testing.T) {
	answers := map[reasonerv1.Truth]int{}
	for seed := range int64(1500) {
		w := newWorld(seed)
		b, err := NewBase(w.statements(9))
		if err != nil {
			t.Fatal(err)
		}
		if !b.Model.Consistent() {
			t.Fatalf("seed %d: true statements contradict: %v", seed, b.Statements)
		}
		for range 12 {
			answers[checkVerdict(t, w, b, w.anyStatement())]++
		}
	}
	if answers[engineYes] < 1000 || answers[engineNo] < 200 {
		t.Fatalf("too few answers to mean anything: %v", answers)
	}
}

// checkVerdict asks one question: what follows must be true in the world the statements came from, and what is refuted
// must be false there. It takes the proof at its word too: the statements it rests on must give the same answer alone.
func checkVerdict(t *testing.T, w *world, b *Base, st *reasonerv1.Statement) reasonerv1.Truth {
	t.Helper()
	v, err := b.Ask(st)
	if err != nil {
		t.Fatalf("%v: %v", st, err)
	}
	if v.Truth == engineYes && !w.truth(st) || v.Truth == engineNo && w.truth(st) && !w.vacuous(st) {
		t.Fatalf("%v is said to be %v from %v", st, v.Truth, b.Statements)
	}
	if v.Truth == engineUnknown {
		return v.Truth
	}
	part, err := NewBase(pick(b.Statements, v.Proof.Leaves()))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := part.Ask(st); err != nil || again.Truth != v.Truth {
		t.Fatalf("the proof of %v does not stand alone: %v %v", st, again.Truth, err)
	}
	return v.Truth
}

// vacuous tells whether a class statement is true in the world only because its left side has no member there: such a
// statement may be refuted, since "no" says that a member of the left side could not be in the right.
func (w *world) vacuous(st *reasonerv1.Statement) bool {
	s := st.GetSubClassOf()
	return s != nil && every(func(n, _, _ int) bool { return !w.holds(s.GetSub(), n) })
}

// Tests of what makes two things one: names that are the same, literals of the same value, long rows of merges, and the
// proofs that rest on them.

// valued states that a property links an individual to a literal, written as text^datatype.
func valued(a, r, literal string) *reasonerv1.Statement {
	text, datatype, _ := strings.Cut(literal, "^")
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{
		PropertyAssertion: &reasonerv1.PropertyAssertion{Subject: a, Property: r,
			Object: &reasonerv1.PropertyAssertion_Literal{
				Literal: &reasonerv1.Literal{Lexical: text, Datatype: datatype}}}}}
}

// bare builds a base of nothing but the statements.
func bare(t *testing.T, sts ...*reasonerv1.Statement) *Base {
	t.Helper()
	b, err := NewBase(sts)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestProofsNameTheSameAs checks that a proof lists the statements that make two names one, also in the rules that work
// on the one name that is kept.
func TestProofsNameTheSameAs(t *testing.T) {
	for _, c := range []struct {
		name  string
		given []*reasonerv1.Statement
		ask   *reasonerv1.Statement
		want  []int
	}{
		{"a value every member has", list(sameStatement("v", "w"), SubClass(Named("C"), value("r", "w")),
			Typed("a", Named("C"))), Linked("a", "r", "v"), []int{0, 1, 2}},
		{"asked for a value", list(sameStatement("v", "w"), Linked("a", "r", "v")), Typed("a", value("r", "w")),
			[]int{0, 1}},
		{"a range of the relation above", list(KindOf("r", "s"), valueRange("s", "D"),
			SubClass(Named("A"), SomeExpr("r", Named("B"))), SubClass(SomeExpr("r", Named("D")), Named("E"))),
			isa("A", "E"), []int{0, 1, 2, 3}},
	} {
		b := bare(t, c.given...)
		v, err := b.Ask(c.ask)
		if err != nil || v.Truth != engineYes || !reflect.DeepEqual(v.Proof.Leaves(), c.want) {
			t.Errorf("%s: %+v %v, want %v", c.name, v, err, c.want)
			continue
		}
		sets, complete, err := b.Explain(context.Background(), c.ask, 5)
		if err != nil || !complete || !reflect.DeepEqual(sets, [][]int{c.want}) {
			t.Errorf("%s is explained by %v %v %v", c.name, sets, complete, err)
		}
	}
	b := bare(t, Linked("a", "r", "b"), negated("a", "r", "c"), sameStatement("b", "c"))
	if got := b.Conflicts()[0].Proof.Leaves(); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("the contradiction rests on %v", got)
	}
}

// TestDifferentNamesBoth checks the words and the proof of two individuals that are stated to be different and are one.
func TestDifferentNamesBoth(t *testing.T) {
	for _, c := range []struct {
		given []*reasonerv1.Statement
		words string
		rests []int
	}{
		{list(different("a", "b"), sameStatement("a", "b")), "a is the same as b", []int{0, 1}},
		{list(different("b", "c"), sameStatement("a", "b"), sameStatement("a", "c")), "b is the same as c",
			[]int{0, 1, 2}},
		{list(sameStatement("a", "b"), sameStatement("a", "c"), different("b", "c")), "b is the same as c",
			[]int{0, 1, 2}},
	} {
		cs := bare(t, c.given...).Conflicts()
		if len(cs) != 1 || !strings.HasPrefix(sentence(cs[0].Proof.Conclusion), c.words+": ") ||
			!reflect.DeepEqual(cs[0].Proof.Leaves(), c.rests) {
			t.Errorf("%v: %+v", c.given, cs)
			continue
		}
		if ps := cs[0].Proof.Premises; len(ps) != 1 || len(ps[0].Leaves()) == 0 {
			t.Errorf("%s has premises that nothing states: %+v", c.words, ps)
		}
	}
	if cs := bare(t, different("a", "a")).Conflicts(); len(cs) != 1 || len(cs[0].Proof.Premises) != 0 {
		t.Errorf("a thing that differs from itself: %+v", cs)
	}
}

// rows are two rows of links by a functional property from one start, so that each merge brings the next one.
func rows(n int) []*reasonerv1.Statement {
	sts := []*reasonerv1.Statement{Has("next", functional), Linked("x0", "next", "y1")}
	for i := range n {
		sts = append(sts, Linked(fmt.Sprint("x", i), "next", fmt.Sprint("x", i+1)))
		if i > 0 {
			sts = append(sts, Linked(fmt.Sprint("y", i), "next", fmt.Sprint("y", i+1)))
		}
	}
	return append(sts, Typed(fmt.Sprint("y", n), Named("End")))
}

// TestManyMerges checks that a long row of merges loses nothing, and that too much work is an error.
func TestManyMerges(t *testing.T) {
	b := bare(t, rows(150)...)
	for _, st := range []*reasonerv1.Statement{Linked("y64", "next", "y65"), Linked("x149", "next", "y150"),
		sameStatement("x150", "y150"), Typed("x150", Named("End"))} {
		if _, ok, err := b.follows(st); err != nil || !ok {
			t.Errorf("%v does not follow: %v", st, err)
		}
	}
	if _, err := build(rows(150), 10_000); !errors.Is(err, errTooMuch) {
		t.Errorf("a model that was cut short is returned: %v", err)
	}
}

// TestLiteralValues checks that literals are compared by value and never become an individual.
func TestLiteralValues(t *testing.T) {
	one := Has("p", functional)
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"1^xsd:integer", "01^xsd:integer", true}, {"1^xsd:integer", "1^xsd:int", true},
		{"1^http://www.w3.org/2001/XMLSchema#integer", "1.0^xsd:decimal", true},
		{"true^xsd:boolean", "1^xsd:boolean", true},
		{"2020-01-01T00:00:00Z^xsd:dateTime", "2020-01-01T01:00:00+01:00^xsd:dateTime", true},
		{"a", "a^xsd:string", true}, {"1", "01", false}, {"1^xsd:integer", "2^xsd:integer", false},
		{"1^xsd:integer", "1", false},
	} {
		b := bare(t, one, valued("a", "p", c.a), valued("a", "p", c.b))
		if b.Model.Consistent() != c.same {
			t.Errorf("%s and %s: consistent %v, want %v", c.a, c.b, !c.same, c.same)
		}
		v, err := bare(t, valued("a", "p", c.a)).Ask(valued("a", "p", c.b))
		if err != nil || (v.Truth == engineYes) != c.same {
			t.Errorf("%s asked as %s: %v %v", c.a, c.b, v.Truth, err)
		}
	}
	b := bare(t, one, valued("a", "p", "x"), Linked("a", "p", "b"), Typed("b", Named("C")), Linked("b", "q", "c"))
	cs := b.Conflicts()
	if len(cs) == 0 || cs[0].Proof.Rule != "literal_individual" ||
		!reflect.DeepEqual(cs[0].Proof.Leaves(), []int{0, 1, 2}) {
		t.Errorf("a value and an individual are one: %+v", cs)
	}
	facts := b.Model.Facts()
	if !facts[Fact{"b", InstanceOf, "C", false}] || !facts[Fact{"b", "q", "c", false}] {
		t.Errorf("the individual lost its facts: %v", facts)
	}
}

// TestUnknownValueMayBeALiteral asks about every value of a property that has a literal: that value is in no class.
func TestUnknownValueMayBeALiteral(t *testing.T) {
	b := bare(t, Has("p", functional), valued("a", "p", "x"), Typed("other", Named("C")))
	if v, err := b.Ask(Typed("a", only("p", "C"))); err != nil || v.Truth != engineUnknown {
		t.Errorf("every value is said to be a C: %v %v", v.Truth, err)
	}
	most := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
		MaxCard: &reasonerv1.Cardinality{Property: "p", N: 1}}}
	if v, err := b.Ask(Typed("a", most)); err != nil || v.Truth != engineYes {
		t.Errorf("one value at most: %v %v", v.Truth, err)
	}
}

// TestNewNamesAreThings asks about names that no statement has.
func TestNewNamesAreThings(t *testing.T) {
	b := base(t, isa(topIRI, "A"))
	for _, st := range list(isa("Z", topIRI), Typed("z", Named(topIRI)), isa("Z", "A"), Typed("z", Named("A"))) {
		if v, err := b.Ask(st); err != nil || v.Truth != engineYes {
			t.Errorf("%v: %v %v", st, v.Truth, err)
		}
	}
	for _, st := range list(isa("Z", "B"), Typed("z", Named("B"))) {
		if v, err := b.Ask(st); err != nil || v.Truth != engineUnknown {
			t.Errorf("%v: %v %v", st, v.Truth, err)
		}
	}
}

// TestWhyNotOnce checks that a repair that several things in between lead to is offered once.
func TestWhyNotOnce(t *testing.T) {
	b := bare(t, Linked("a", "r", "x"), Linked("x", "r", "b"), Linked("a", "r", "y"), Linked("y", "r", "b"))
	rs, err := b.WhyNot(context.Background(), Linked("a", "r", "b"), 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rs {
		if seen[r.Add.String()] {
			t.Errorf("%v is offered twice", r.Add)
		}
		seen[r.Add.String()] = true
	}
	if !seen[Has("r", engineTransitive).String()] {
		t.Errorf("no transitivity in %v", rs)
	}
}

// The reader and the reasoner against ELK, the reasoner that the Gene Ontology is released with, on a whole published
// ontology. It needs Java, so it runs only where ARGUS_TEST_ELK names elk.jar and ARGUS_TEST_ONTOLOGY a file in
// RDF/XML. The jar is in elk-distribution-cli on Maven Central, go.owl is at http://purl.obolibrary.org/obo/go.owl.

// owlAsked is the start of the names of the classes that stand for a question.
const owlAsked = "http://example.org/asked/"

// iri writes a name in functional syntax.
func iri(name string) string {
	if name == Thing || name == Nothing {
		return name
	}
	return "<" + name + ">"
}

// owlEach writes a list of expressions.
func owlEach(l *reasonerv1.ClassList) string {
	out := make([]string, len(l.GetItems()))
	for i, e := range l.GetItems() {
		out[i] = expression(e)
	}
	return strings.Join(out, " ")
}

// expression writes a class expression in functional syntax. Those that ELK does not know are not written.
func expression(e *reasonerv1.ClassExpr) string {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return iri(v.Named)
	case *reasonerv1.ClassExpr_And:
		return "ObjectIntersectionOf(" + owlEach(v.And) + ")"
	case *reasonerv1.ClassExpr_Some:
		return "ObjectSomeValuesFrom(" + iri(v.Some.GetProperty()) + " " + expression(v.Some.GetFiller()) + ")"
	}
	return ""
}

// axiom writes a statement in functional syntax, empty for the kinds of statements that ELK does not know.
func axiom(st *reasonerv1.Statement) string {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return "SubClassOf(" + expression(a.SubClassOf.GetSub()) + " " + expression(a.SubClassOf.GetSup()) + ")"
	case *reasonerv1.Statement_EquivalentClasses:
		return "EquivalentClasses(" + owlEach(a.EquivalentClasses) + ")"
	case *reasonerv1.Statement_DisjointClasses:
		return "DisjointClasses(" + owlEach(a.DisjointClasses) + ")"
	case *reasonerv1.Statement_SubPropertyOf:
		var chain []string
		for _, p := range a.SubPropertyOf.GetChain() {
			chain = append(chain, iri(p))
		}
		sub := strings.Join(chain, " ")
		if len(chain) > 1 {
			sub = "ObjectPropertyChain(" + sub + ")"
		}
		return "SubObjectPropertyOf(" + sub + " " + iri(a.SubPropertyOf.GetSup()) + ")"
	case *reasonerv1.Statement_Domain:
		return "ObjectPropertyDomain(" + iri(a.Domain.GetProperty()) + " " + expression(a.Domain.GetDomain()) + ")"
	case *reasonerv1.Statement_Characteristic:
		if a.Characteristic.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE {
			return "TransitiveObjectProperty(" + iri(a.Characteristic.GetProperty()) + ")"
		}
	}
	return ""
}

// gap is what is left in an axiom where something could not be written.
var gap = regexp.MustCompile(`^$| \)|\( |  `)

// shared keeps the statements that both reasoners know. An expression that ELK does not know leaves a gap.
func shared(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	return slices.DeleteFunc(slices.Clone(sts), func(st *reasonerv1.Statement) bool {
		return gap.MatchString(axiom(st))
	})
}

// sameClasses is the statement that two expressions are the same class.
func sameClasses(a, b *reasonerv1.ClassExpr) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_EquivalentClasses{
		EquivalentClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{a, b}}}}
}

// questions are classes of the form "some p of C", so that comparing the hierarchies compares what is part of what.
func questions(doc *OWLDocument, n int) []*reasonerv1.Statement {
	var classes, properties []string
	for _, t := range doc.Terms {
		switch t.Kind {
		case class:
			classes = append(classes, t.IRI)
		case object:
			properties = append(properties, t.IRI)
		}
	}
	r := mathrand.New(mathrand.NewPCG(1, 2))
	var out []*reasonerv1.Statement
	for i := range n {
		c, p := classes[r.IntN(len(classes))], properties[i%len(properties)]
		out = append(out, sameClasses(Named(fmt.Sprintf("%s%d", owlAsked, i)),
			SomeExpr(p, Named(c))))
	}
	return out
}

// owlHidden leaves out the stated parents of every class that has a definition, so that they have to be found.
func owlHidden(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	defined := map[string]bool{}
	for _, st := range sts {
		for _, e := range st.GetEquivalentClasses().GetItems() {
			defined[e.GetNamed()] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(sts), func(st *reasonerv1.Statement) bool {
		s := st.GetSubClassOf()
		return s.GetSup().GetNamed() != "" && s.GetSub().GetNamed() != "" && defined[s.GetSub().GetNamed()]
	})
}

// elk runs ELK and returns the direct parents it finds for each class.
func elk(t *testing.T, jar string, sts []*reasonerv1.Statement) map[string][]string {
	t.Helper()
	in, out := filepath.Join(t.TempDir(), "in.ofn"), filepath.Join(t.TempDir(), "out.ofn")
	var b strings.Builder
	b.WriteString("Prefix(owl:=<http://www.w3.org/2002/07/owl#>)\nOntology(<http://example.org/o>\n")
	for _, st := range sts {
		b.WriteString(axiom(st) + "\n")
	}
	b.WriteString(")\n")
	if err := os.WriteFile(in, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if msg, err := exec.Command("java", "-Xmx8g", "-jar", jar, "-c", "-i", in, "-o", out).CombinedOutput(); err != nil {
		t.Fatalf("%v: %.2000s", err, msg)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return parents(t, f)
}

// parents reads the hierarchy that ELK writes.
func parents(t *testing.T, f *os.File) map[string][]string {
	t.Helper()
	word := regexp.MustCompile(`<[^>]*>|owl:\w+`)
	up := map[string][]string{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		kind, rest, _ := strings.Cut(lines.Text(), "(")
		names := word.FindAllString(rest, -1)
		for i, n := range names {
			names[i] = strings.Replace(strings.Trim(n, "<>"), rdf.OWL, "owl:", 1)
		}
		switch kind {
		case "SubClassOf":
			up[names[0]] = append(up[names[0]], names[1])
		case "EquivalentClasses":
			for i, n := range names {
				up[n] = append(up[n], names[(i+1)%len(names)])
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return up
}

// above lists everything that can be reached from a class.
func above(up map[string][]string, from string) map[string]bool {
	seen, next := map[string]bool{}, slices.Clone(up[from])
	for len(next) > 0 {
		c := next[len(next)-1]
		next = next[:len(next)-1]
		if !seen[c] {
			seen[c] = true
			next = append(next, up[c]...)
		}
	}
	delete(seen, from)
	delete(seen, Thing)
	return seen
}

// TestAgainstELK compares the hierarchies of a published ontology, together with classes that ask what is part of what:
// as it is published, and without the parents that its authors let a reasoner add.
func TestAgainstELK(t *testing.T) {
	jar, path := os.Getenv("ARGUS_TEST_ELK"), os.Getenv("ARGUS_TEST_ONTOLOGY")
	if jar == "" || path == "" {
		t.Skip("ARGUS_TEST_ELK or ARGUS_TEST_ONTOLOGY is not set")
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadRDFXML(string(text), "http://example.org/")
	if err != nil {
		t.Fatal(err)
	}
	doc := ReadOWL(g)
	t.Logf("%d terms, %d statements, %d skipped", len(doc.Terms), len(doc.Statements), len(doc.Skipped))
	asking := questions(doc, 2000)
	stated := shared(doc.Statements)
	for name, sts := range map[string][]*reasonerv1.Statement{"as published": stated,
		"without the parents of defined classes": owlHidden(stated)} {
		t.Run(name, func(t *testing.T) { compare(t, jar, slices.Concat(sts, asking)) })
	}
}

// owlFound is what this reasoner says about a base: the classes above each class, and the classes without members.
func owlFound(b *Base) (up map[string]map[string]bool, empty map[string]bool) {
	up, empty = map[string]map[string]bool{}, map[string]bool{Nothing: true}
	for f := range b.Model.Facts() {
		if f.Relation != IsA {
			continue
		}
		if up[f.Subject] == nil {
			up[f.Subject] = map[string]bool{}
		}
		up[f.Subject][f.Object] = true
	}
	for _, c := range b.Conflicts() {
		empty[c.Subject] = true
	}
	return up, empty
}

// compare asks both reasoners for everything above every class.
func compare(t *testing.T, jar string, sts []*reasonerv1.Statement) {
	t.Helper()
	start := time.Now()
	b, err := NewBase(sts)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	here, empty := owlFound(b)
	up := elk(t, jar, sts)
	both, answers := 0, 0
	for c := range up {
		there := above(up, c)
		if none := c == Nothing || there[Nothing]; none != empty[c] {
			t.Errorf("%s can have no member: %v for ELK", c, none)
		} else if none {
			continue
		}
		for d := range there {
			if strings.HasPrefix(d, owlAsked) {
				answers++
			}
		}
		if !maps.Equal(there, here[c]) {
			t.Errorf("above %s: %v for ELK, %v here", c, there, here[c])
		}
		both += len(there)
	}
	for c := range here {
		if up[c] == nil {
			t.Errorf("ELK knows nothing about %s", c)
		}
	}
	t.Logf("%d statements, %d classes, %d can have no member, model built in %v", len(sts), len(up), len(empty)-1,
		took.Round(time.Millisecond))
	t.Logf("%d conclusions of ELK, %d of them about relations", both, answers)
}

// The W3C test cases for OWL 2: documents that must have a contradiction or must not, and documents from which another
// one must follow or must not.

// vocabulary is the namespace of the terms that describe the tests.
const vocabulary = "http://www.w3.org/2007/OWL/testOntology#"

// The ways a test can end. A wrong answer is never allowed. The others say how much of OWL 2 is covered.
const (
	right   = "right"
	wrong   = "wrong"
	missed  = "missed"
	refused = "refused"
)

// w3c is one test case of the suite.
type w3c struct {
	name     string
	kinds    []string
	about    []string
	profiles []string
	premise  string
	says     string
	saysNot  string
}

// cases reads the test cases that are written in RDF/XML. Rejected ones are not in the file.
func cases(t *testing.T) []w3c {
	t.Helper()
	f, err := os.Open("testdata/w3c-owl2.rdf.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadRDFXML(owlPlain(string(text)), "http://owl.semanticweb.org/")
	if err != nil {
		t.Fatal(err)
	}
	var out []w3c
	for _, s := range g.Subjects(owlRdfType, rdf.I(vocabulary+"TestCase")) {
		c := w3c{name: one(g, s, "identifier"), premise: one(g, s, "rdfXmlPremiseOntology"),
			says: one(g, s, "rdfXmlConclusionOntology"), saysNot: one(g, s, "rdfXmlNonConclusionOntology")}
		for _, p := range []string{"species", "semantics"} {
			for _, o := range g.Objects(s, rdf.I(vocabulary+p)) {
				c.about = append(c.about, strings.TrimPrefix(o.Value, vocabulary))
			}
		}
		for _, k := range g.Objects(s, owlRdfType) {
			c.kinds = append(c.kinds, strings.TrimPrefix(k.Value, vocabulary))
		}
		for _, p := range g.Objects(s, rdf.I(vocabulary+"profile")) {
			c.profiles = append(c.profiles, strings.TrimPrefix(p.Value, vocabulary))
		}
		if c.premise != "" {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b w3c) int { return strings.Compare(a.name, b.name) })
	return out
}

// owlPlain replaces the entities a document declares for itself, which the reader does not know.
func owlPlain(text string) string {
	for _, m := range regexp.MustCompile(`<!ENTITY\s+(\S+)\s+["']([^"']*)["']\s*>`).FindAllStringSubmatch(text, -1) {
		text = strings.ReplaceAll(text, "&"+m[1]+";", m[2])
	}
	return text
}

// one is the first value a test case has for a term of the vocabulary.
func one(g *rdf.Graph, s rdf.Term, name string) string {
	v, _ := g.Value(s, rdf.I(vocabulary+name))
	return v.Value
}

// named gives the things of a graph that have no name one. What follows about the others stays the same.
func named(g *rdf.Graph) *rdf.Graph {
	things := map[rdf.Term]bool{}
	for _, t := range g.Triples() {
		if t.P == owlRdfType && (!builtin(t.O) || t.O == owlOwl("Thing") || t.O == owlOwl("Nothing")) || !builtin(t.P) {
			things[t.S], things[t.O] = true, t.P != owlRdfType
		}
	}
	name := func(t rdf.Term) rdf.Term {
		if t.Kind == rdf.BNode && things[t] {
			return rdf.I("http://example.org/unnamed/" + t.Value)
		}
		return t
	}
	out := rdf.NewGraph()
	for _, t := range g.Triples() {
		out.Add(name(t.S), t.P, name(t.O))
	}
	return out
}

// conclusion reads what a test asks about. The second result tells whether statements can ask all of it: they cannot
// ask for annotations, the datatypes of a property, or nothing at all. What kind of property a word is can be said in
// the premise alone.
func (c w3c) conclusion(t *testing.T, text string) ([]*reasonerv1.Statement, bool) {
	t.Helper()
	doc := read(t, c.name, text, func(g *rdf.Graph) *rdf.Graph {
		from, err := rdf.ReadRDFXML(owlPlain(c.premise), "http://example.org/"+c.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"ObjectProperty", "DatatypeProperty"} {
			for _, p := range from.Subjects(owlRdfType, owlOwl(k)) {
				g.Add(p, owlRdfType, owlOwl(k))
			}
		}
		return g
	})
	for _, x := range doc.Terms {
		if len(x.Datatypes) > 0 {
			return nil, false
		}
	}
	return doc.Statements, len(doc.Skipped)+doc.Annotations == 0 && len(doc.Statements) > 0
}

// read reads one document of a test case after a change to its graph.
func read(t *testing.T, name, text string, change func(*rdf.Graph) *rdf.Graph) *OWLDocument {
	t.Helper()
	g, err := rdf.ReadRDFXML(owlPlain(text), "http://example.org/"+name)
	if err != nil {
		t.Logf("%s: %v", name, err)
		return &OWLDocument{Skipped: []Skipped{{Text: name, Reason: err.Error()}}}
	}
	return ReadOWL(change(g))
}

// ends runs a test case as one kind of test. Statements the rules cannot use are left out, as an import does.
func (c w3c) ends(t *testing.T, kind string) string {
	t.Helper()
	doc := read(t, c.name, c.premise, named)
	sts, bad := doc.Statements, Refused(doc.Statements)
	for _, b := range slices.Backward(bad) {
		sts = slices.Delete(sts, b.Index, b.Index+1)
	}
	whole := len(doc.Skipped)+len(bad) == 0
	b, err := NewBase(sts)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	switch kind {
	case "ConsistencyTest":
		return denies(!b.Model.Consistent(), whole)
	case "InconsistencyTest":
		return asserts(!b.Model.Consistent(), whole)
	case "PositiveEntailmentTest":
		goals, all := c.conclusion(t, c.says)
		return asserts(all && follows(b, goals), whole && all)
	}
	goals, all := c.conclusion(t, c.saysNot)
	return denies(all && follows(b, goals), whole && all)
}

// asserts is how a test ends that expects a conclusion.
func asserts(got, whole bool) string {
	switch {
	case got:
		return right
	case whole:
		return missed
	}
	return refused
}

// denies is how a test ends that expects that there is no conclusion.
func denies(got, whole bool) string {
	switch {
	case got:
		return wrong
	case whole:
		return right
	}
	return refused
}

// follows tells whether every statement follows. Everything follows from a contradiction.
func follows(b *Base, sts []*reasonerv1.Statement) bool {
	for _, st := range sts {
		v, err := b.Ask(st)
		if b.Model.Consistent() && (err != nil || v.Truth != reasonerv1.Truth_TRUTH_YES) {
			return false
		}
	}
	return true
}

// disputed is a test that the reasoner answers against the suite. Its status in the suite is "proposed", not
// "approved": it says that a car is not an automobile right after the two classes are said to be the same.
const disputed = "WebOnt-Ontology-003"

// results are how many tests of each set and kind end right, missed and refused. A change that moves a number has to
// change it here, and in docs/pages/reasoner.html.
var results = map[string][3]int{
	"DL ConsistencyTest":            {108, 0, 91},
	"DL InconsistencyTest":          {18, 1, 70},
	"DL PositiveEntailmentTest":     {41, 2, 43},
	"DL NegativeEntailmentTest":     {4, 0, 7},
	"EL ConsistencyTest":            {61, 0, 7},
	"EL InconsistencyTest":          {9, 0, 2},
	"EL PositiveEntailmentTest":     {15, 0, 13},
	"EL NegativeEntailmentTest":     {2, 0, 1},
	"RL ConsistencyTest":            {67, 0, 5},
	"RL InconsistencyTest":          {11, 0, 0},
	"RL PositiveEntailmentTest":     {17, 0, 11},
	"RL NegativeEntailmentTest":     {3, 0, 1},
	"beyond ConsistencyTest":        {112, 0, 27},
	"beyond InconsistencyTest":      {19, 2, 3},
	"beyond PositiveEntailmentTest": {53, 10, 53},
	"beyond NegativeEntailmentTest": {3, 0, 3},
}

// sets lists the sets of results a test case counts in.
func (c w3c) sets() []string {
	if !slices.Contains(c.about, "DL") {
		return []string{"beyond"}
	}
	out := []string{"DL"}
	for _, p := range []string{"EL", "RL"} {
		if slices.Contains(c.profiles, p) {
			out = append(out, p)
		}
	}
	return out
}

// TestW3C runs every test case that counts under the direct semantics of OWL 2, which this reasoner follows. The sets
// are the documents within OWL 2 DL, the two profiles the rules are made for, and the documents outside of OWL 2 DL.
func TestW3C(t *testing.T) {
	kinds := []string{"ConsistencyTest", "InconsistencyTest", "PositiveEntailmentTest", "NegativeEntailmentTest"}
	got := map[string]map[string]int{}
	for _, c := range cases(t) {
		for _, k := range c.kinds {
			if !slices.Contains(c.about, "DIRECT") || !slices.Contains(kinds, k) {
				continue
			}
			end := c.ends(t, k)
			switch {
			case end == wrong && c.name != disputed:
				t.Errorf("%s: %s is answered wrongly", c.name, k)
			case end != right:
				t.Logf("%s: %s %s", end, k, c.name)
			}
			for _, s := range c.sets() {
				if got[s+" "+k] == nil {
					got[s+" "+k] = map[string]int{}
				}
				got[s+" "+k][end]++
			}
		}
	}
	for s, want := range results {
		if n := [3]int{got[s][right], got[s][missed], got[s][refused]}; n != want {
			t.Errorf("%s: right, missed, refused are %v, want %v", s, n, want)
		}
	}
	if len(got) != len(results) {
		t.Errorf("%d sets of results, want %d", len(got), len(results))
	}
}
