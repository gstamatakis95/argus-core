// Tests of which namespaces a database knows of: the ones somebody wrote into and not the ones somebody only named, all
// of them gone with their workspace, and none taken over by a clone.

package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// look answers a GET of somebody in a namespace.
func look(t *testing.T, url, token, namespace string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("x-argus-namespace", namespace)
	w := httptest.NewRecorder()
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if err := res.Write(w); err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, w.Body.String()
}

// soon waits until something is so.
func soon(t *testing.T, what string, is func() bool) {
	t.Helper()
	for range 200 {
		if is() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("it never came to this: " + what)
}

// TestADeletedWorkspaceLeavesNothing writes into namespaces that nobody made, over a route and over a call. The next
// workspace of the same key finds nothing of it.
func TestADeletedWorkspaceLeavesNothing(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Config: config.Config{NoSample: true}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	go func() { _ = s.Work(t.Context()) }()
	owner := func() string {
		soon(t, "the key is free", func() bool {
			code, _ := post(t, ts.URL+accessCalls+"CreateWorkspace", "root", "", `{"name": "Acme"}`)
			return code == http.StatusOK
		})
		return crew(t, ts.URL, "root", "acme", newcomer{"Ada", "owner", ""})["Ada"]
	}
	const route, call = "/ontology", "/argus.reasoner.v1.ReasonerService/ListStatements"
	asked := func(token string) string {
		_, found := look(t, ts.URL+route, token, "hidden")
		_, more := send(t, ts.URL+call, `{}`, map[string]string{"Authorization": "Bearer " + token,
			"Argus-Namespace": "called"})
		return found + more
	}
	ada := owner()
	if code, b := send(t, ts.URL+"/ontology/ops", `{"ops": [{"op": "add_class", "name": "TopSecret",
		"label": "TopSecret", "definition": "Something only Acme knows."}]}`, map[string]string{
		"Authorization": "Bearer " + ada, "x-argus-namespace": "hidden"}); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if code, b := send(t, ts.URL+"/argus.reasoner.v1.ReasonerService/Assert",
		`{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}`, map[string]string{
			"Authorization": "Bearer " + ada, "Argus-Namespace": "called"}); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if found := asked(ada); !strings.Contains(found, "TopSecret") || !strings.Contains(found, "Piston") {
		t.Fatalf("it was not written: %s", found)
	}
	if code, b := post(t, ts.URL+accessCalls+"DeleteWorkspace", "root", "",
		`{"tenant": "acme", "confirm": "acme"}`); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if found := asked(owner()); strings.Contains(found, "TopSecret") || strings.Contains(found, "Piston") {
		t.Errorf("the next owner of the key reads what the last one wrote: %s", found)
	}
}

// TestReadersLeaveNoScopes reads in namespaces that nobody made.
func TestReadersLeaveNoScopes(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	vic := crew(t, ts.URL, "root", "default", newcomer{"Vic", "viewer", ""})["Vic"]
	before, err := s.Scopes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if code, b := look(t, ts.URL+"/ui/team/me", vic, fmt.Sprint("junk", i)); code != http.StatusOK {
			t.Fatal(code, b)
		}
		if code, b := send(t, ts.URL+"/argus.search.v1.SearchService/Search", `{"query": "x"}`, map[string]string{
			"Authorization": "Bearer " + vic, "Argus-Namespace": fmt.Sprint("trash", i)}); code != http.StatusOK {
			t.Fatal(code, b)
		}
	}
	after, err := s.Scopes(t.Context())
	if err != nil || len(after) > len(before)+1 {
		t.Errorf("a viewer left %d scopes, before there were %d (%v)", len(after), len(before), err)
	}
}

// TestAViewerMakesNoNamespace says which screen is open, comments and watches in a namespace that nobody made. An
// editor makes it by writing there, and then the viewer may comment in it.
func TestAViewerMakesNoNamespace(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	who := crew(t, ts.URL, "root", "default", newcomer{"Vic", "viewer", ""}, newcomer{"Eve", "editor", ""})
	in := func(name string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + who[name], "x-argus-namespace": "junk"}
	}
	const comment = `{"target_kind": "class", "target_id": "cls_thing", "body": "What is it?"}`
	want := func(name, path, body string, code int) {
		t.Helper()
		if got, b := send(t, ts.URL+path, body, in(name)); got != code {
			t.Fatalf("%s at %s: %d %s", name, path, got, b)
		}
	}
	made := func() bool {
		all, err := s.Scopes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(all, func(sc scope.Scope) bool { return sc.Namespace == "junk" })
	}
	want("Vic", "/ui/team/pulse", `{"route": "#/overview"}`, http.StatusOK)
	want("Eve", "/ui/team/pulse", `{"route": "#/overview"}`, http.StatusOK)
	want("Vic", "/ui/team/comments", comment, http.StatusNotFound)
	want("Vic", "/ui/team/alerts/watches", `{}`, http.StatusNotFound)
	if made() {
		t.Error("a viewer made a namespace")
	}
	want("Eve", "/ontology/ops", `{"ops": [{"op": "add_class", "id": "cls_thing", "label": "Thing"}]}`, http.StatusOK)
	want("Vic", "/ui/team/comments", comment, http.StatusCreated)
	if !made() {
		t.Error("the namespace of an editor is not known")
	}
}

// TestReadingLeavesNoRows looks at the alerts and searches in a namespace that nobody made, and then finds nothing of
// it in the tables that keep how far a read came.
func TestReadingLeavesNoRows(t *testing.T) {
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{Token: "root"}).Handler())
	defer ts.Close()
	eve := crew(t, ts.URL, "root", "default", newcomer{"Eve", "editor", ""})["Eve"]
	for _, path := range []string{"/ui/team/alerts", "/ui/team/alerts/count", "/search?q=Acme"} {
		if code, b := look(t, ts.URL+path, eve, "hidden"); code != http.StatusOK {
			t.Fatal(path, code, b)
		}
	}
	for _, call := range []string{"argus.search.v1.SearchService/Search", "argus.alerts.v1.AlertsService/ListAlerts"} {
		if code, b := send(t, ts.URL+"/"+call, `{"query": "Acme"}`, map[string]string{
			"Authorization": "Bearer " + eve, "Argus-Namespace": "hidden"}); code != http.StatusOK {
			t.Fatal(call, code, b)
		}
	}
	hidden := scope.Scope{Tenant: "default", Namespace: "hidden"}
	for schema, tables := range map[string][]string{"alerts": {"kv", "versions"}, "search": {"kv"}} {
		d, err := db.Open(t.Context(), url, schema)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		for _, name := range tables {
			err := d.InTx(t.Context(), hidden, func(ctx context.Context, tx db.Tx) error {
				rows, err := tx.Select(ctx, &db.Table{Name: name}, db.Query{Cols: []string{"namespace"}})
				if len(rows) > 0 {
					t.Errorf("%d rows in %s of %s", len(rows), name, schema)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestACloneTakesNoNamespace clones into an empty namespace of somebody else.
func TestACloneTakesNoNamespace(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	for _, name := range []string{"calls", "board"} {
		if code, b := post(t, ts.URL+"/ui/namespaces", "root", "", `{"name": "`+name+`"}`); code != http.StatusOK {
			t.Fatal(code, b)
		}
	}
	_, says := post(t, ts.URL+accessCalls+"AddMember", "root", "", `{"tenant": "default", "name": "Eve",
		"role": "member", "grants": [{"namespace": "calls", "role": "editor"}]}`)
	_, eve, _ := strings.Cut(says, `"token":"`)
	eve, _, _ = strings.Cut(eve, `"`)
	in := map[string]string{"Authorization": "Bearer " + eve, "x-argus-namespace": "calls"}
	if code, b := send(t, ts.URL+"/ontology/ops", `{"ops": [{"op": "add_class", "name": "Thing"}]}`,
		in); code != http.StatusOK {
		t.Fatal(code, b)
	}
	if code, b := send(t, ts.URL+"/ui/namespaces/clone", `{"targets": [{"name": "board"}]}`,
		in); code != http.StatusConflict {
		t.Errorf("a clone into the namespace of somebody else gave %d %s", code, b)
	}
	if code, b := send(t, ts.URL+"/ui/namespaces/clone", `{"targets": [{"name": "copy"}]}`,
		in); code != http.StatusAccepted {
		t.Errorf("a clone under a new name gave %d %s", code, b)
	}
}

// TestAProgramWelcomesWhoeverComesFirst loads the sample beside a new default namespace, once.
func TestAProgramWelcomesWhoeverComesFirst(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for range 2 {
		if err := s.Welcome(t.Context(), "Ada"); err != nil {
			t.Fatal(err)
		}
	}
	if _, found := look(t, ts.URL+"/ui/namespaces", "root", ""); strings.Count(found, `"name":"artemis-`) != 1 {
		t.Errorf("the namespaces are %s", found)
	}
}
