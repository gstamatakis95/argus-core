// Tests of the agent tools: what an agent reads for each question, and what it reads when the question is wrong.

package reasoner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
)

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
