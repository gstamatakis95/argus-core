// Tests of validation: shapes over what is stated and over what follows from it.

package reasoner

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-core/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-core/internal/reasoner/engine"
)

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
	assert(t, s, engine.Typed("Ann", engine.Named("Person")))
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
	assert(t, s, engine.KindOf("component of", "part of"))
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
	} {
		_, err := s.Validate(context.Background(), connect.NewRequest(&reasonerv1.ValidateRequest{Scope: acme,
			Shapes: shapes}))
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", shapes, err)
		}
	}
}
