// The UI's API contract: every route of contracts/ui-api.openapi.json is served.

package rest

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
)

// TestTheContractNamesTheRefusals looks for the answers of requests that are too large, not allowed or make no sense.
func TestTheContractNamesTheRefusals(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Body      json.RawMessage            `json:"requestBody"`
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if (op.Body != nil || method == "post") && op.Responses["413"] == nil {
				t.Errorf("%s %s does not say 413", method, path)
			}
		}
	}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if hasAnyPrefix(path, ownPaths) && op.Responses["403"] == nil {
				t.Errorf("%s %s does not say 403", method, path)
			}
		}
	}
	for path, code := range map[string]string{"/ui/team/alerts/scan": "403", "/ui/facts": "400"} {
		if doc.Paths[path]["post"].Responses[code] == nil {
			t.Errorf("post %s does not say %s", path, code)
		}
	}
}

// TestEveryContractRouteIsServed looks each method and path of the contract up in the API's routes.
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
	g, n := New(&core.Domains{}, Options{}), 0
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
