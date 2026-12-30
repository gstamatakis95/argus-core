// Operations says what an agent can do in argus besides the tools made for agents. An operation is a REST route
// or a call over a contract, with a name, a sentence on what it does and the JSON schema of its arguments. A catalogue
// is a JSON file that names the operations by area. It holds no schemas: those come from the OpenAPI document and the
// protobuf contracts, so they cannot differ from what is served.
//
// Core's catalogue is in internal/operations. A host adds its own with server.Options.Operations.

package operations_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/operations"
)

// Tests of a catalogue on its own: what is refused when it is read, and how arguments become a request.

// contract is an OpenAPI document with one route that takes an argument in each place.
const contract = `{"paths":{"/things/{id}/parts":{"post":{
	"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}},
		{"name":"limit","in":"query","schema":{"type":"integer"}}],
	"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Part"}}}}}}},
	"components":{"schemas":{"Part":{"type":"object","required":["name"],
		"properties":{"name":{"type":"string"},"reviewer":{"type":"string"}}}}}}`

// one is a catalogue of one operation.
func one(name, at, does string) []byte {
	return []byte(`{"areas":[{"name":"things","about":"Things.","operations":[{"name":"` + name + `","at":"` + at +
		`","does":"` + does + `"}]}]}`)
}

// TestCatalogueIsChecked refuses an operation without a proper name or description and one that nothing serves.
func TestCatalogueIsChecked(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{`),
		one("Add Part", "POST /things/{id}/parts", "Add a part."),
		one("add_part", "POST /things/{id}/parts", ""),
		one("add_part", "POST /nothing", "Add a part."),
		one("add_part", "argus.nothing.v1.NothingService/Add", "Add a part."),
	} {
		if _, err := operations.Load(raw, []byte(contract)); err == nil {
			t.Errorf("%s was read", raw)
		}
	}
}

// TestArgumentsBecomeARequest puts each argument in its place, fills the author in, and takes nothing else.
func TestArgumentsBecomeARequest(t *testing.T) {
	o := operations.MustLoad(one("add_part", "POST /things/{id}/parts", "Add a part."), []byte(contract)).
		Areas[0].Operations[0]
	r, err := o.Request(t.Context(), []byte(`{"id":"a/../b","limit":3,"name":"bolt"}`), "Hermes")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	if r.URL.EscapedPath() != "/things/a%2F..%2Fb/parts" || r.URL.Query().Get("limit") != "3" ||
		!strings.Contains(string(body), `"name":"bolt"`) || !strings.Contains(string(body), `"reviewer":"Hermes"`) {
		t.Errorf("%s %s with %s", r.Method, r.URL, body)
	}
	for _, args := range []string{`{"name":"bolt"}`, `{"id":"a"}`, `{"id":"..","name":"bolt"}`, `[]`,
		`{"id":"a","name":"bolt","reviewer":"Ada"}`, `{"id":"a","name":"bolt","colour":"red"}`} {
		if _, err := o.Request(t.Context(), []byte(args), "Hermes"); !errors.Is(err, operations.ErrArguments) {
			t.Errorf("%s gave %v", args, err)
		}
	}
}
