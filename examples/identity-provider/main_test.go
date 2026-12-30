// Tests that the example passes the suite of ports/identity, and that people get in with it.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// from are the headers the proxy sends for somebody.
func from(user, groups string) http.Header {
	return http.Header{"X-Proxy-Secret": {"s3"}, "X-Forwarded-User": {user},
		"X-Forwarded-Email": {user + "@example.org"}, "X-Forwarded-Groups": {groups}}
}

// TestProxy runs the suite of the port against the example.
func TestProxy(t *testing.T) {
	porttest.Identity(t, porttest.IdentityCase{Provider: proxy{secret: "s3"}, Known: from("ann", "ops,support"),
		Want: identity.Login{Subject: "ann", Email: "ann@example.org", EmailVerified: true, Name: "ann",
			Groups: []string{"ops", "support"}},
		Wrong: map[string]http.Header{
			"somebody who went around the proxy": {"X-Forwarded-User": {"ann"}},
			"a wrong secret":                     {"X-Forwarded-User": {"ann"}, "X-Proxy-Secret": {"s4"}},
		}})
}

// TestPeopleGetIn runs Argus behind the proxy. The first owner invites somebody, whose group puts them in a team that
// may review one namespace.
func TestPeopleGetIn(t *testing.T) {
	s, err := server.Open(t.Context(), server.Options{DatabaseURL: "memory://",
		Providers: []identity.Provider{proxy{secret: "s3"}},
		Config:    server.Config{SignIn: server.SignIn{Owners: []string{"ann@example.org"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.Handler()
	call := func(who http.Header, method string, body map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, "/argus.access.v1.AccessService/"+method, bytes.NewReader(b))
		r.Header = who.Clone()
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		said, _ := io.ReadAll(w.Body)
		out := map[string]any{}
		if err := json.Unmarshal(said, &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, w.Code, said)
		}
		return out
	}
	ann, bob, ws := from("ann", ""), from("bob", "support"), "default"
	call(ann, "Me", map[string]any{})
	team := call(ann, "CreateTeam", map[string]any{"tenant": ws, "name": "Support", "group": "proxy:support"})
	call(ann, "Grant", map[string]any{"tenant": ws, "namespace": "default", "role": "reviewer",
		"subject": map[string]any{"kind": "team", "id": team["id"]}})
	call(ann, "CreateInvite", map[string]any{"tenant": ws, "email": "bob@example.org", "role": "member"})
	invites, _ := call(bob, "ListMyInvites", map[string]any{})["invites"].([]any)
	if len(invites) != 1 {
		t.Fatalf("Bob has %d invites", len(invites))
	}
	invite, _ := invites[0].(map[string]any)
	call(bob, "AcceptInvite", map[string]any{"tenant": ws, "id": invite["id"]})
	may := call(bob, "Check", map[string]any{"tenant": ws, "namespace": "default", "action": "review.decide"})
	if may["allowed"] != true {
		t.Errorf("Bob's group did not put him in the team: %v", may)
	}
	r := httptest.NewRequest(http.MethodPost, "/argus.registry.v1.OntologyService/GetGraph",
		strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != http.StatusUnauthorized {
		t.Errorf("somebody who does not come through the proxy gets %d", w.Code)
	}
}
