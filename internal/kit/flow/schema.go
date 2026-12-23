// The official JSON Schema of the specification. Every rule is checked against it, so that a rule kept here is a file
// other Open Workflow tools can read too. workflow.schema.json is the published schema of dsl 1.1.0. The three patterns
// that need a look ahead, which Go does not have, are simpler here: the reader checks durations and addresses itself.

package flow

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"
)

//go:embed workflow.schema.json
var schemaJSON []byte

// schema is the official schema, read once.
var schema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
})

// conforms checks a file against the official schema.
func conforms(n *yaml.Node) error {
	s, err := schema()
	if err != nil {
		return err
	}
	v, err := plain(n)
	if err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	return shorter(s.Validate(x))
}

// complaint is a mistake found by the schema, in short.
type complaint string

// Error is the mistake.
func (c complaint) Error() string {
	return string(c)
}

// shorter keeps the end of a long message of the schema, which is where the mistake is.
func shorter(err error) error {
	if err == nil {
		return nil
	}
	parts := strings.Split(err.Error(), ": ")
	return complaint(strings.Join(parts[max(0, len(parts)-3):], ": "))
}
