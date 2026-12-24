// Tests of who may make calls over the domains' contracts, and what they reach.

package server_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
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

// newcomer is somebody to add to a workspace: their name, their role in it, and their role on its default namespace.
type newcomer struct{ name, role, here string }

// crew adds people who sign in with tokens to a workspace, as somebody who may, and returns the token of each.
func crew(t *testing.T, base, token, tenant string, who ...newcomer) map[string]string {
	t.Helper()
	tokens := map[string]string{}
	for _, n := range who {
		body := map[string]any{"tenant": tenant, "name": n.name, "role": n.role}
		if n.here != "" {
			body["grants"] = []any{map[string]any{"namespace": "default", "role": n.here}}
		}
		b, _ := json.Marshal(body)
		code, says := post(t, base+"/argus.access.v1.AccessService/AddMember", token, "", string(b))
		var made struct{ Token string }
		if err := json.Unmarshal([]byte(says), &made); err != nil || code != http.StatusOK || made.Token == "" {
			t.Fatalf("adding %s: %d %s (%v)", n.name, code, says, err)
		}
		tokens[n.name] = made.Token
	}
	return tokens
}

// TestRPCRules checks that a call needs a token, and that a viewer reads and does not change the ontology, both with a
// token of their own and when whoever runs the program acts for them.
func TestRPCRules(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "admin", ""}, newcomer{"Vic", "viewer", ""})
	add := `{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}`
	ask := `{"part": "Piston", "whole": "Engine"}`
	for _, c := range []struct {
		method, token, actor, body string
		code                       int
		want                       string
	}{
		{"Assert", "", "Ada", add, http.StatusUnauthorized, "sign in"},
		{"IsPartOf", "wrong", "Ada", ask, http.StatusUnauthorized, "sign in"},
		{"Assert", "secret", "Vic", add, http.StatusForbidden, "Edit the ontology"},
		{"Assert", tokens["Vic"], "Ada", add, http.StatusForbidden, "Edit the ontology"},
		{"Assert", tokens["Ada"], "Vic", add, http.StatusOK, `"committed":true`},
		{"IsPartOf", "secret", "Vic", ask, http.StatusOK, "TRUTH_YES"},
		{"IsPartOf", tokens["Vic"], "", ask, http.StatusOK, "TRUTH_YES"},
	} {
		code, b := post(t, ts.URL+"/argus.reasoner.v1.ReasonerService/"+c.method, c.token, c.actor, c.body)
		if code != c.code || !strings.Contains(strings.ReplaceAll(b, " ", ""), strings.ReplaceAll(c.want, " ", "")) {
			t.Errorf("%s as %s: %d %s", c.method, c.actor, code, b)
		}
	}
}

// TestSuggestingNeedsItsOwnRight checks that a caller who may only read runs the reading tools and not the others.
func TestSuggestingNeedsItsOwnRight(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{}).Handler())
	defer ts.Close()
	vic := crew(t, ts.URL, "", "default", newcomer{"Vic", "viewer", ""})["Vic"]
	for tool, want := range map[string]int{"suggest_fact": 403, "report_wrong_answer": 403, "suggestion_status": 200} {
		code, b := post(t, ts.URL+"/argus.ask.v1.AskService/CallTool", vic, "",
			`{"name": "`+tool+`", "argumentsJson": "{}"}`)
		if code != want || want == 403 && !strings.Contains(b, "Suggest facts") {
			t.Errorf("%s: %d %s", tool, code, b)
		}
	}
}

// TestToolsNeedTheToken checks that the agent tools at /mcp ask for the token that the calls over contracts ask for.
func TestToolsNeedTheToken(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "secret"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for token, want := range map[string]int{"": 401, "wrong": 401, "secret": 200} {
		code, b := tools(t, ts.URL, token)
		if code != want || (want == 200) != strings.Contains(b, "ask_graph") {
			t.Errorf("token %q: %d %.200s", token, code, b)
		}
	}
}

// TestToolsNeedAMember checks that /mcp is for members when the workbench is.
func TestToolsNeedAMember(t *testing.T) {
	url := dbtest.Database(t)
	ts := httptest.NewServer(open(t, url, server.Options{}).Handler())
	defer ts.Close()
	ada := crew(t, ts.URL, "", "default", newcomer{"Ada", "member", ""})["Ada"]
	t.Setenv("ARGUS_ACCESS", "members")
	shut := httptest.NewServer(open(t, url, server.Options{}).Handler())
	defer shut.Close()
	for token, want := range map[string]int{"": 401, "wrong": 401, ada: 200} {
		if code, b := tools(t, shut.URL, token); code != want {
			t.Errorf("token %q: %d %.200s", token, code, b)
		}
	}
}

// tools asks /mcp for the list of the tools.
func tools(t *testing.T, base, token string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, base+"/mcp",
		strings.NewReader(`{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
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

// TestWhoMayMoveTheClock checks that a viewer scans for alerts and does not do so as of another day, over the contract
// and over REST.
func TestWhoMayMoveTheClock(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	crew(t, ts.URL, "", "default", newcomer{"Ada", "admin", ""}, newcomer{"Vic", "viewer", ""})
	for _, c := range []struct {
		path, actor, body string
		code              int
	}{
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{}`, 200},
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{"today": "2099-01-01"}`, 403},
		{"/argus.alerts.v1.AlertsService/Scan", "Vic", `{"since": "2000-01-01"}`, 403},
		{"/argus.alerts.v1.AlertsService/Scan", "Ada", `{"today": "2099-01-01"}`, 200},
		{"/ui/team/alerts/scan", "Vic", `{}`, 200},
		{"/ui/team/alerts/scan?today=2099-01-01", "Vic", `{}`, 403},
		{"/ui/team/alerts/scan?today=2099-01-01", "Ada", `{}`, 200},
	} {
		if code, b := post(t, ts.URL+c.path, "", c.actor, c.body); code != c.code {
			t.Errorf("%s %s as %s: %d %s", c.path, c.body, c.actor, code, b)
		}
	}
}

// TestWhoseAlertsACallReaches calls the contract of alerts with tokens of members and with that of whoever runs the
// program. A name in the message counts only for the last.
func TestWhoseAlertsACallReaches(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "viewer", ""}, newcomer{"Vic", "viewer", ""})
	for _, c := range []struct {
		token, body string
		code        int
	}{
		{tokens["Vic"], `{"memberId": "Ada"}`, 403},
		{tokens["Ada"], `{"memberId": "Vic"}`, 403},
		{tokens["Vic"], `{"memberId": "vic"}`, 200},
		{tokens["Vic"], `{}`, 200},
		{"secret", `{"memberId": "Ada"}`, 200},
		{"", `{"memberId": "Ada"}`, 401},
	} {
		code, b := post(t, ts.URL+"/argus.alerts.v1.AlertsService/ListAlerts", c.token, "", c.body)
		if code != c.code || code == 200 && !strings.Contains(b, `"member":true`) {
			t.Errorf("%s: %d %s, want %d", c.body, code, b, c.code)
		}
	}
}

// send posts JSON with headers and returns the status and the body.
func send(t *testing.T, url, body string, headers map[string]string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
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

// TestACallStaysWhereItsCallerWasChecked calls with a role on one namespace, and names another namespace in every place
// that a request has for it.
func TestACallStaysWhereItsCallerWasChecked(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL, "secret", "default", newcomer{"Ada", "member", "admin"},
		newcomer{"Vic", "member", "editor"})
	const prefs, sets = "/argus.alerts.v1.AlertsService/PutPrefs", "/argus.registry.v1.RegistryService/ListChangeSets"
	const run = "/argus.answertests.v1.AnswerTestsService/StartRun"
	ada, here := `"memberId": "Ada", "soonDays": 30`, `"scope": {"tenant": "default", "namespace": "default"}`
	for _, c := range []struct {
		what, path, body string
		headers          map[string]string
		code             int
	}{
		{"an empty namespace", prefs, `{` + here + `}`, map[string]string{"Argus-Namespace": "empty"}, 403},
		{"an empty namespace", sets, `{` + here + `}`, map[string]string{"Argus-Namespace": "empty"}, 403},
		{"an empty namespace alone", sets, `{"scope": {"namespace": "default"}}`,
			map[string]string{"Argus-Namespace": "empty"}, 403},
		{"another workspace", sets, `{` + here + `}`, map[string]string{"Argus-Tenant": "other"}, 403},
		{"a run elsewhere", run, `{"namespace": "empty", "datasetId": "x"}`, nil, 403},
		{"as Ada", prefs + "?ns=empty", `{` + ada + `}`, nil, 403},
		{"another in the message", sets, `{"scope": {"namespace": "empty"}}`, nil, 403},
		{"over REST", "/ontology/ops", `{}`, map[string]string{"x-argus-namespace": "empty"}, 403},
		{"over REST with a cookie", "/ontology/ops", `{}`, map[string]string{"Cookie": "argus_ns=empty"}, 403},
		{"over REST in the address", "/ontology/ops?ns=empty", `{}`, nil, 403},
		{"where they may", prefs, `{"soonDays": 5, ` + here + `}`, nil, 200},
		{"where they may", sets, `{` + here + `}`, nil, 200},
	} {
		head := map[string]string{"Authorization": "Bearer " + tokens["Vic"]}
		maps.Copy(head, c.headers)
		if code, b := send(t, ts.URL+c.path, c.body, head); code != c.code {
			t.Errorf("%s, %s %s: %d %s, want %d", c.what, c.path, c.body, code, b, c.code)
		}
	}
	_, b := post(t, ts.URL+"/argus.alerts.v1.AlertsService/GetPrefs", tokens["Ada"], "", `{}`)
	if strings.Contains(b, `"soonDays":30`) {
		t.Errorf("Ada's preferences were changed: %s", b)
	}
	for path, body := range map[string]string{sets: `{"scope": {"namespace": "other"}}`,
		"/argus.namespaces.v1.NamespacesService/Clone": `{"scope": {"namespace": "other"},
			"targets": [{"name": "copy"}]}`,
	} {
		code, b := post(t, ts.URL+path, "secret", "", body)
		if code != 200 && !strings.Contains(b, "other has nothing in it to clone") {
			t.Errorf("whoever runs the program calls %s: %d %s", path, code, b)
		}
	}
}

// TestCallsAreBounded sends more than a call, a call with a file and a call of the agent tools may.
func TestCallsAreBounded(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{})
	h := s.Handler()
	long := strings.Repeat("a", 33<<20)
	for _, c := range []struct {
		path, body string
		code       int
		want       string
	}{
		{"/argus.reasoner.v1.ReasonerService/IsPartOf", `{"part": "` + long + `"}`, 429, "resource_exhausted"},
		{"/argus.ingest.v1.IngestService/Parse", `{"filename": "a.xyz", "data": "` + long + `"}`, 400, "xyz"},
		{"/argus.ingest.v1.IngestService/Parse", `{"filename": "` + long + long + long + long + `"}`, 429,
			"resource_exhausted"},
		{"/mcp", `{"jsonrpc": "` + long[:5<<20] + `"}`, 413, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s with %d bytes: %d %.200s", c.path, len(c.body), w.Code, w.Body)
		}
	}
}

// TestPeopleOverTheAPI: whoever runs the program manages people with a call, and an agent it made does what its role
// allows with the same calls. A set API token is asked for, and in members mode nobody else is let in.
func TestPeopleOverTheAPI(t *testing.T) {
	for _, c := range []struct {
		name, mode, token string
		nobody            int
	}{{"open", "open", "", http.StatusOK}, {"token", "open", "tok", http.StatusUnauthorized},
		{"members", "members", "", http.StatusUnauthorized}} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("ARGUS_ACCESS", c.mode)
			ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: c.token}).Handler())
			defer ts.Close()
			ask := func(method, token, body string) (int, map[string]any) {
				req, err := http.NewRequest(http.MethodPost, ts.URL+"/argus.access.v1.AccessService/"+method,
					strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				out := map[string]any{}
				_ = json.NewDecoder(res.Body).Decode(&out)
				return res.StatusCode, out
			}
			if code, out := ask("Me", "", "{}"); code != c.nobody {
				t.Fatalf("a call without a token gets %d %v", code, out)
			}
			if c.mode == "members" {
				return
			}
			code, out := ask("AddMember", c.token,
				`{"tenant":"default","name":"Reader","kind":"agent","role":"viewer"}`)
			agent, _ := out["token"].(string)
			if code != http.StatusOK || agent == "" {
				t.Fatalf("adding an agent gets %d %v", code, out)
			}
			if code, out = ask("ListMembers", agent, `{"tenant":"default"}`); code != http.StatusOK {
				t.Errorf("the agent reads people: %d %v", code, out)
			}
			if code, out = ask("CreateTeam", agent,
				`{"tenant":"default","name":"Mine"}`); code != http.StatusForbidden {
				t.Errorf("a reading agent makes a team: %d %v", code, out)
			}
		})
	}
}
