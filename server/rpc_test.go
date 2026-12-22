// Tests of the lab's rules for calls over the domains' contracts: the API token and the roles of the team.

package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/server"
)

// post sends JSON as somebody and returns the status and the body.
func post(t *testing.T, url, token, actor, body string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("x-argus-actor", actor)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// TestRPCRules checks that a call needs the token, and that a viewer reads and does not change the ontology.
func TestRPCRules(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "secret"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for _, m := range []string{`{"name": "Ada", "role": "admin"}`, `{"name": "Vic", "role": "viewer"}`} {
		if code, b := post(t, ts.URL+"/ui/team/members", "secret", "Ada", m); code >= 300 {
			t.Fatalf("%d %s", code, b)
		}
	}
	add := `{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}`
	ask := `{"part": "Piston", "whole": "Engine"}`
	for _, c := range []struct {
		method, token, actor, body string
		code                       int
		want                       string
	}{
		{"Assert", "", "Ada", add, http.StatusUnauthorized, "token"},
		{"IsPartOf", "wrong", "Ada", ask, http.StatusUnauthorized, "token"},
		{"Assert", "secret", "Vic", add, http.StatusForbidden, "steward"},
		{"Assert", "secret", "Ada", add, http.StatusOK, `"committed":true`},
		{"IsPartOf", "secret", "Vic", ask, http.StatusOK, "TRUTH_YES"},
	} {
		code, b := post(t, ts.URL+"/argus.reasoner.v1.ReasonerService/"+c.method, c.token, c.actor, c.body)
		if code != c.code || !strings.Contains(strings.ReplaceAll(b, " ", ""), strings.ReplaceAll(c.want, " ", "")) {
			t.Errorf("%s as %s: %d %s", c.method, c.actor, code, b)
		}
	}
}

// readers allows everything but suggesting facts.
type readers struct{}

// Check refuses facts.suggest.
func (readers) Check(_ context.Context, _ access.Principal, action string, r access.Resource) (bool, string, error) {
	return action != access.FactsSuggest, "you need " + action + " on " + r.Tenant + "/" + r.Namespace, nil
}

// TestSuggestingNeedsItsOwnRight checks that a caller who may only read runs the reading tools and not the others.
func TestSuggestingNeedsItsOwnRight(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Authorizer: readers{}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for tool, want := range map[string]int{"suggest_fact": 403, "report_wrong_answer": 403, "suggestion_status": 200} {
		code, b := post(t, ts.URL+"/argus.ask.v1.AskService/CallTool", "", "Ada",
			`{"name": "`+tool+`", "argumentsJson": "{}"}`)
		if code != want || want == 403 && !strings.Contains(b, "facts.suggest on default/default") {
			t.Errorf("%s: %d %s", tool, code, b)
		}
	}
}
