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

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// plugIn is the name of the contracts that plug-ins serve, and core only calls.
const plugIn = "ProviderService"

// calls are the procedures of every contract that core serves, and whether one side streams.
func calls() map[string]bool {
	out := map[string]bool{}
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			if s.Name() == plugIn {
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
	refused := func(method, path, body string, head map[string]string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", token)
		for k, v := range head {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		ts.Config.Handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s %s with %v: %d %.200s", method, path, body, head, w.Code, w.Body)
		}
	}
	over := map[string]string{"Argus-Tenant": "umbrella"}
	for _, r := range contract(t) {
		if r[1] == "/health" || r[1] == "/" {
			continue
		}
		refused(r[0], r[1], "{}", over)
		refused(r[0], r[1], "{}", map[string]string{"X-Argus-Tenant": "umbrella"})
	}
	for at, streams := range calls() {
		if streams || strings.HasPrefix(at, "/argus.access.v1.") {
			continue
		}
		refused("POST", at, "{}", over)
		if scoped(at) {
			refused("POST", at, `{"scope": {"tenant": "umbrella"}}`, nil)
		}
	}
	refused("POST", "/mcp", `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`, over)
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

// asking are the calls of a service that change nothing.
func asking(service string) []string {
	var out []string
	for at := range calls() {
		name := at[strings.LastIndex(at, "/")+1:]
		changes := slices.ContainsFunc([]string{"Set", "Pin", "Unpin", "Change", "Start", "Delete", "Create", "Update",
			"Place", "Decide", "Undo", "AskFor", "ReadPattern"},
			func(verb string) bool { return strings.HasPrefix(name, verb) })
		if strings.HasPrefix(at, "/argus."+service+".") && !changes {
			out = append(out, at)
		}
	}
	return out
}

// TestWhatIsMadeOfDocumentsIsReadLikeThem asks for clusters, records and taxonomies as a member who may only open the
// workspace, and as the owner of a workspace that is paused. Both are refused, as they are for the documents.
func TestWhatIsMadeOfDocumentsIsReadLikeThem(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "", `{"name": "Acme"}`)
	who := crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""}, newcomer{"Mia", "member", ""})
	in := func(name string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + who[name], "Argus-Tenant": "acme"}
	}
	all := []string{"/argus.ingest.v1.IngestService/ListDocuments"}
	for _, service := range []string{"clusters", "records", "taxonomies"} {
		some := asking(service)
		if len(some) < 4 {
			t.Fatalf("%s has only the reads %v", service, some)
		}
		all = append(all, some...)
	}
	for _, at := range all {
		if code, b := send(t, ts.URL+at, `{}`, in("Mia")); code != http.StatusForbidden {
			t.Errorf("a member who may not read the graph asks %s: %d %.200s", at, code, b)
		}
	}
	if code, b := send(t, ts.URL+"/argus.clusters.v1.ClustersService/GetClusters", `{}`, in("Ada")); code !=
		http.StatusOK {
		t.Fatalf("the owner: %d %s", code, b)
	}
	if code, b := send(t, ts.URL+"/argus.access.v1.AccessService/PauseWorkspace", `{"tenant": "acme"}`,
		in("Ada")); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	for _, at := range all {
		if code, b := send(t, ts.URL+at, `{}`, in("Ada")); code != http.StatusForbidden {
			t.Errorf("%s in a paused workspace: %d %.200s", at, code, b)
		}
	}
}
