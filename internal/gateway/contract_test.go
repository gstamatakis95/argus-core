// The UI's API contract: every route of contracts/ui-api.openapi.json is served.

package gateway

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestEveryContractRouteIsServed looks each method and path of the contract up in the gateway's routes.
func TestEveryContractRouteIsServed(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	g, n := New(&Domains{}, nil), 0
	for path, methods := range doc.Paths {
		for method := range methods {
			n++
			target := strings.NewReplacer("{", "", "}", "").Replace(path)
			req, err := http.NewRequest(strings.ToUpper(method), target, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, pattern := g.mux.Handler(req); pattern == "" {
				t.Errorf("%s %s is not served", strings.ToUpper(method), path)
			}
		}
	}
	if n < 160 {
		t.Errorf("the contract lists %d routes", n)
	}
}
