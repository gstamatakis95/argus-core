// Package operations says what an agent can do in argus besides the tools made for agents. An operation is a REST route
// or a call over a contract, with a name, a sentence on what it does and the JSON schema of its arguments. A catalogue
// is a JSON file that names the operations by area. It holds no schemas: those come from the OpenAPI document and the
// protobuf contracts, so they cannot differ from what is served.
//
// Core's catalogue is in internal/operations. A host adds its own with server.Options.Operations.
package operations

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Catalogue is some operations by area, and what is served without being one.
type Catalogue struct {
	Areas []*Area `json:"areas"`
	// Same names, for a route or call that is no operation, the operation or agent tool that does the same.
	Same map[string]string `json:"same"`
	// LeftOut says for the others why agents have no use for them.
	LeftOut map[string]string `json:"left_out"`
}

// Area is the operations on one subject.
type Area struct {
	Name       string       `json:"name"`
	About      string       `json:"about"`
	Past       bool         `json:"past"` // its GET routes answer for any point in time
	Operations []*Operation `json:"operations"`
}

// Operation is one thing to do.
type Operation struct {
	Name string `json:"name"`
	// At is "METHOD /path" of a route or "package.Service/Method" of a call.
	At   string `json:"at"`
	Does string `json:"does"`
	// Reads marks a POST route or a call that changes nothing. A GET route never does.
	Reads bool `json:"reads"`
	// File marks a route whose body is a file.
	File bool `json:"file"`
	// Tries marks an operation that changes nothing but versioned rows of core's own domains. It can be tried first and
	// taken back, and undone later. A host's operation is one only when a route of core does all of its work.
	Tries bool `json:"tries"`
	// Undo says how to undo an operation that Tries does not mark, or that nothing can.
	Undo string `json:"undo"`
	// Input is the schema of the arguments. A catalogue gives it where the contract does not say what the body holds.
	Input map[string]any `json:"input"`
	// Handler answers the operation. Without one the server that offers it does.
	Handler http.Handler `json:"-"`

	method, path string
	places       map[string]place
}

// place is the part of a request an argument goes in.
type place int

// The places. An author is who acts, which the server fills in, and is no argument.
const (
	inBody place = iota
	inPath
	inQuery
	authorBody
	authorQuery
	authorMessage
)

// nameRe is what an operation may be called.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{2,60}$`)

// Load reads a catalogue. The routes are looked up in an OpenAPI document (none when nil) and the calls among the
// contracts linked into the program.
func Load(raw, openAPI []byte) (*Catalogue, error) {
	c, doc := &Catalogue{}, &document{}
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("the catalogue: %w", err)
	}
	if openAPI != nil {
		if err := json.Unmarshal(openAPI, doc); err != nil {
			return nil, fmt.Errorf("the contract: %w", err)
		}
	}
	seen := map[string]bool{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			if !nameRe.MatchString(o.Name) || seen[o.Name] || o.Does == "" {
				return nil, fmt.Errorf("operation %q needs a name of its own and a description", o.Name)
			}
			seen[o.Name] = true
			if err := o.resolve(doc, a.Past); err != nil {
				return nil, fmt.Errorf("operation %s: %w", o.Name, err)
			}
		}
	}
	return c, nil
}

// MustLoad is Load for a catalogue that is part of the program.
func MustLoad(raw, openAPI []byte) *Catalogue {
	c, err := Load(raw, openAPI)
	if err != nil {
		panic(err)
	}
	return c
}

// HandledBy makes h answer every operation, and returns the catalogue.
func (c *Catalogue) HandledBy(h http.Handler) *Catalogue {
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			o.Handler = h
		}
	}
	return c
}

// resolve finds out how the operation is called and what it takes.
func (o *Operation) resolve(doc *document, past bool) error {
	o.places = map[string]place{}
	o.method, o.path = Route(o.At)
	if !strings.Contains(o.At, " ") {
		return o.fromContract()
	}
	o.Reads = o.Reads || o.method == http.MethodGet
	return o.fromRoute(doc, past && o.method == http.MethodGet)
}
