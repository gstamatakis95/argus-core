// Tests of the lab's rules for calls over the domains' contracts: the API token and the roles of the team.

package server_test

import (
	"context"
	"encoding/json"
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

// TestToolsNeedAMember checks that /mcp is for the members of the team when the workbench is.
func TestToolsNeedAMember(t *testing.T) {
	t.Setenv("ARGUS_ACCESS", "members")
	s := open(t, dbtest.Database(t), server.Options{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	code, b := post(t, ts.URL+"/ui/team/members", "", "Ada", `{"name": "Ada", "role": "viewer"}`)
	var made struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(b), &made); err != nil || code >= 300 || made.Token == "" {
		t.Fatalf("%d %s (%v)", code, b, err)
	}
	for token, want := range map[string]int{"": 401, "wrong": 401, made.Token: 200} {
		if code, b := tools(t, ts.URL, token); code != want {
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
	for _, m := range []string{`{"name": "Ada", "role": "admin"}`, `{"name": "Vic", "role": "viewer"}`} {
		if code, b := post(t, ts.URL+"/ui/team/members", "", "Ada", m); code >= 300 {
			t.Fatalf("%d %s", code, b)
		}
	}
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

// TestWhoseAlertsACallReaches calls the contract of alerts with a personal token, with the API token, and where nobody
// signs in. A name in the message counts only for the last two.
func TestWhoseAlertsACallReaches(t *testing.T) {
	const list = "/argus.alerts.v1.AlertsService/ListAlerts"
	t.Setenv("ARGUS_ACCESS", "members")
	s := open(t, dbtest.Database(t), server.Options{Token: "secret"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	tokens := map[string]string{}
	for _, name := range []string{"Ada", "Vic"} {
		code, b := post(t, ts.URL+"/ui/team/members", "secret", "", `{"name": "`+name+`", "role": "viewer"}`)
		var made struct{ Token string }
		if err := json.Unmarshal([]byte(b), &made); err != nil || code >= 300 {
			t.Fatalf("%d %s (%v)", code, b, err)
		}
		tokens[name] = made.Token
	}
	for _, c := range []struct {
		access, token, body string
		code                int
	}{
		{"members", tokens["Vic"], `{"memberId": "Ada"}`, 403},
		{"members", tokens["Ada"], `{"memberId": "Vic"}`, 403},
		{"members", tokens["Vic"], `{"memberId": "vic"}`, 200},
		{"members", tokens["Vic"], `{}`, 200},
		{"members", tokens["Vic"], `{"scope": {"tenant": "default", "namespace": "other"}}`, 403},
		{"members", "secret", `{"memberId": "Ada"}`, 200},
		{"members", "", `{"memberId": "Ada"}`, 401},
		{"open", "secret", `{"memberId": "Ada"}`, 200},
	} {
		t.Setenv("ARGUS_ACCESS", c.access)
		code, b := post(t, ts.URL+list, c.token, "", c.body)
		if code != c.code || code == 200 && !strings.Contains(b, `"member":true`) {
			t.Errorf("%s in mode %s: %d %s, want %d", c.body, c.access, code, b, c.code)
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

// crew puts Ada and Vic on the team of the default namespace, where people sign in and there is no API token, and
// returns the token of each.
func crew(t *testing.T, base string) map[string]string {
	t.Helper()
	tokens := map[string]string{}
	for _, name := range []string{"Ada", "Vic"} {
		code, b := post(t, base+"/ui/team/members", tokens["Ada"], "", `{"name": "`+name+`", "role": "curator"}`)
		var made struct{ Token string }
		if err := json.Unmarshal([]byte(b), &made); err != nil || code >= 300 {
			t.Fatalf("%d %s (%v)", code, b, err)
		}
		tokens[name] = made.Token
	}
	return tokens
}

// TestACallStaysWhereItsCallerWasChecked goes around the team of the default namespace by way of a namespace without
// one, which lets everybody in, over the contracts of three domains.
func TestACallStaysWhereItsCallerWasChecked(t *testing.T) {
	t.Setenv("ARGUS_ACCESS", "members")
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{}).Handler())
	defer ts.Close()
	tokens := crew(t, ts.URL)
	const prefs, sets = "/argus.alerts.v1.AlertsService/PutPrefs", "/argus.registry.v1.RegistryService/ListChangeSets"
	const run = "/argus.answertests.v1.AnswerTestsService/StartRun"
	ada, here := `"memberId": "Ada", "soonDays": 30`, `"scope": {"tenant": "default", "namespace": "default"}`
	vic, empty := "Bearer "+tokens["Vic"], map[string]string{"Argus-Namespace": "empty"}
	for _, c := range []struct {
		what, path, body string
		headers          map[string]string
		code             int
	}{
		{"?ns=", prefs + "?ns=empty", `{` + ada + `}`, nil, 401},
		{"?ns=", sets + "?ns=empty", `{}`, nil, 401},
		{"the cookie", prefs, `{` + ada + `}`, map[string]string{"Cookie": "argus_ns=empty"}, 401},
		{"the cookie", sets, `{}`, map[string]string{"Cookie": "argus_ns=empty"}, 401},
		{"the browser's header", sets, `{}`, map[string]string{"x-argus-namespace": "empty"}, 401},
		{"an empty namespace", prefs, `{` + ada + `, ` + here + `}`, empty, 403},
		{"an empty namespace", sets, `{` + here + `}`, empty, 403},
		{"an empty namespace alone", sets, `{"scope": {"namespace": "default"}}`, empty, 403},
		{"another tenant", prefs, `{` + ada + `, ` + here + `}`, map[string]string{"Argus-Tenant": "other"}, 403},
		{"another tenant", sets, `{` + here + `}`, map[string]string{"Argus-Tenant": "other"}, 403},
		{"a run elsewhere", run, `{"namespace": "default", "datasetId": "x"}`, empty, 403},
		{"Vic elsewhere", prefs, `{` + ada + `, ` + here + `}`,
			map[string]string{"Argus-Namespace": "empty", "Authorization": vic}, 403},
		{"Vic as Ada", prefs + "?ns=empty", `{` + ada + `}`, map[string]string{"Authorization": vic}, 403},
		{"Vic names another", sets, `{"scope": {"namespace": "empty"}}`, map[string]string{"Authorization": vic}, 403},
		{"Vic", prefs, `{"soonDays": 5, ` + here + `}`, map[string]string{"Authorization": vic}, 200},
		{"Vic", sets, `{` + here + `}`, map[string]string{"Authorization": vic}, 200},
		{"Ada clones", "/argus.namespaces.v1.NamespacesService/Clone", `{"targets": [{"name": "copy"}], ` + here + `}`,
			map[string]string{"Authorization": "Bearer " + tokens["Ada"]}, 200},
		{"the empty namespace itself", sets, `{}`, empty, 200},
	} {
		if code, b := send(t, ts.URL+c.path, c.body, c.headers); code != c.code {
			t.Errorf("%s, %s %s: %d %s, want %d", c.what, c.path, c.body, code, b, c.code)
		}
	}
	_, b := send(t, ts.URL+"/argus.alerts.v1.AlertsService/GetPrefs", `{}`,
		map[string]string{"Authorization": "Bearer " + tokens["Ada"]})
	if strings.Contains(b, `"soonDays":30`) {
		t.Errorf("Ada's preferences were changed: %s", b)
	}
}

// TestWhoNamesANamespaceInAMessage calls as those who may: a program with the API token, and everybody where nobody
// signs in.
func TestWhoNamesANamespaceInAMessage(t *testing.T) {
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Token: "secret"}).Handler())
	defer ts.Close()
	for _, access := range []string{"members", "open"} {
		t.Setenv("ARGUS_ACCESS", access)
		for path, body := range map[string]string{
			"/argus.registry.v1.RegistryService/ListChangeSets": `{"scope": {"namespace": "other"}}`,
			"/argus.namespaces.v1.NamespacesService/Clone": `{"scope": {"namespace": "other"},
				"targets": [{"name": "copy-` + access + `"}]}`,
		} {
			code, b := post(t, ts.URL+path, "secret", "", body)
			if code != 200 && !strings.Contains(b, "other has nothing in it to clone") {
				t.Errorf("%s in mode %s: %d %s", path, access, code, b)
			}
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
