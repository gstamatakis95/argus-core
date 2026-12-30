// Operations says what an agent can do in argus besides the tools made for agents. An operation is a route
// or a call over a contract, with a name, a sentence on what it does and the JSON schema of its arguments. A catalogue
// is a JSON file that names the operations by area. The schema of a call comes from its protobuf contract.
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

// takes is what the route of these tests takes.
const takes = `{"required":["id","name"],"properties":{"id":{"type":"string"},"name":{"type":"string"},
	"reviewer":{"type":"string"}}}`

// one is a catalogue of one operation.
func one(name, at, does, input string) []byte {
	return []byte(`{"areas":[{"name":"things","about":"Things.","operations":[{"name":"` + name + `","at":"` + at +
		`","does":"` + does + `","input":` + input + `}]}]}`)
}

// TestCatalogueIsChecked refuses an operation without a proper name or description and one that nothing serves.
func TestCatalogueIsChecked(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{`),
		one("Add Part", "POST /things/{id}/parts", "Add a part.", takes),
		one("add_part", "POST /things/{id}/parts", "", takes),
		one("add_part", "POST /nothing", "Add a part.", "null"),
		one("add_part", "argus.nothing.v1.NothingService/Add", "Add a part.", takes),
	} {
		if _, err := operations.Load(raw); err == nil {
			t.Errorf("%s was read", raw)
		}
	}
}

// TestArgumentsBecomeARequest puts each argument in its place, fills the author in, and takes nothing else.
func TestArgumentsBecomeARequest(t *testing.T) {
	o := operations.MustLoad(one("add_part", "POST /things/{id}/parts", "Add a part.", takes)).
		Areas[0].Operations[0]
	r, err := o.Request(t.Context(), []byte(`{"id":"a/../b","name":"bolt"}`), "Hermes")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	if r.URL.EscapedPath() != "/things/a%2F..%2Fb/parts" ||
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
