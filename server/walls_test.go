// Tests of the walls: every call, route and agent tool says which right it needs, and a token of one workspace gets
// nowhere in another, whichever of them it tries.

package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/server"
)

// plugIn is the contract that a provider of models serves, and core only calls.
const plugIn = "argus.llmgateway.v1.ProviderService"

// calls are the procedures of every contract that core serves, and whether one side streams.
func calls() map[string]bool {
	out := map[string]bool{}
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			if s.FullName() == plugIn {
				continue
			}
			for j := range s.Methods().Len() {
				if m := s.Methods().Get(j); strings.HasPrefix(string(s.FullName()), "argus.") {
					out["/"+string(s.FullName())+"/"+string(m.Name())] = m.IsStreamingClient() || m.IsStreamingServer()
				}
			}
		}
		return true
	})
	return out
}

// TestEveryCallNeedsARight fails when a call is added and nobody says which right it needs.
func TestEveryCallNeedsARight(t *testing.T) {
	n := 0
	for at := range calls() {
		n++
		need := access.ActionOf(at)
		if _, ok := access.ActionByID(need); !ok && need != access.Anyone {
			t.Errorf("%s needs %q, which is no right: register one", at, need)
		}
		if need == access.Anyone && !strings.HasPrefix(at, "/argus.access.v1.AccessService/") {
			t.Errorf("anybody may call %s", at)
		}
	}
	if n < 150 {
		t.Errorf("only %d calls were looked at", n)
	}
}

// contract are the routes of the workbench's API, as methods and paths.
func contract(t *testing.T) [][2]string {
	t.Helper()
	raw, err := os.ReadFile("../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for path, methods := range doc.Paths {
		for m := range methods {
			at := strings.NewReplacer("{action}", "apply", "{", "", "}", "").Replace(path)
			out = append(out, [2]string{strings.ToUpper(m), at})
		}
	}
	return out
}

// TestNobodyLeavesTheirWorkspace takes the token of an owner of one workspace to another one, with every route, every
// call and every agent tool. Each is refused, whether a header names the other workspace or the message does.
func TestNobodyLeavesTheirWorkspace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"Acme", "Umbrella"} {
		if code, b := post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
			`{"name": "`+name+`"}`); code != http.StatusOK {
			t.Fatalf("%d %s", code, b)
		}
	}
	token := "Bearer " + crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	try := func(method, path, body string, head map[string]string) (int, string) {
		r, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", token)
		for k, v := range head {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		ts.Config.Handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	over := map[string]string{"Argus-Tenant": "umbrella"}
	for _, r := range contract(t) {
		if r[1] == "/health" || r[1] == "/" {
			continue
		}
		for _, head := range []map[string]string{over, {"X-Argus-Tenant": "umbrella"}} {
			if code, b := try(r[0], r[1], "{}", head); code != http.StatusForbidden {
				t.Errorf("%s %s: %d %.200s", r[0], r[1], code, b)
			}
		}
	}
	for at, streams := range calls() {
		if streams || strings.HasPrefix(at, "/argus.access.v1.") {
			continue
		}
		if code, b := try("POST", at, "{}", over); code != http.StatusForbidden {
			t.Errorf("%s with a header: %d %.200s", at, code, b)
		}
		if !scoped(at) {
			continue
		}
		if code, b := try("POST", at, `{"scope": {"tenant": "umbrella"}}`, nil); code != http.StatusForbidden {
			t.Errorf("%s with a message: %d %.200s", at, code, b)
		}
	}
	if code, b := try("POST", "/mcp", `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`, over); code !=
		http.StatusForbidden {
		t.Errorf("the agent tools: %d %.200s", code, b)
	}
}

// scoped tells whether the message of a call names a scope of its own.
func scoped(at string) bool {
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(
		strings.ReplaceAll(strings.Trim(at, "/"), "/", ".")))
	if err != nil {
		return false
	}
	f := d.(protoreflect.MethodDescriptor).Input().Fields().ByName("scope")
	return f != nil && f.Message() != nil && f.Message().FullName() == "argus.common.v1.Scope"
}

// open to anybody who is signed in: about oneself, or how to become a member.
var ownCalls = []string{"Me", "UpdateMe", "ListWorkspaces", "CreateWorkspace", "ListMyInvites", "AcceptInvite",
	"DeclineInvite", "ListProviders", "GetCatalogue", "GetCatalog", "LinkLogin", "CreateToken", "ListTokens"}

// TestTheAccessCallsKeepToOneWorkspace asks AccessService about another workspace, in the message as its calls do.
func TestTheAccessCallsKeepToOneWorkspace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"Acme", "Umbrella"} {
		post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "", `{"name": "`+name+`"}`)
	}
	token := crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	n := 0
	for at := range calls() {
		name, ours := strings.CutPrefix(at, "/argus.access.v1.AccessService/")
		if !ours || slices.Contains(ownCalls, name) {
			continue
		}
		n++
		if code, b := post(t, ts.URL+at, token, "", `{"tenant": "umbrella"}`); code < 400 || code >= 500 {
			t.Errorf("%s: %d %.200s", name, code, b)
		}
	}
	if n < 20 {
		t.Errorf("only %d calls were looked at", n)
	}
}
