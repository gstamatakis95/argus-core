// Tests of the routes of what belongs to one person: a member who signed in, with a token or with the host, reaches
// their own alerts, watches, preferences and bell, and no tool for agents reaches anybody's.

package rest

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ownRoutes are the routes of one person's alerts and bell, with a body each takes. {W} stands for the id of a
// watch, {A} for the id of an alert and {E} for the id of an entity.
var ownRoutes = [][3]string{
	{"GET", "/ui/team/alerts", ""},
	{"GET", "/ui/team/alerts/count", ""},
	{"GET", "/ui/team/alerts/watching?kind=entity&id={E}", ""},
	{"GET", "/ui/team/alerts/watches", ""},
	{"GET", "/ui/team/alerts/prefs", ""},
	{"PUT", "/ui/team/alerts/prefs", `{"soon_days": 9}`},
	{"POST", "/ui/team/alerts/read", `{}`},
	{"POST", "/ui/team/alerts/done", `{}`},
	{"POST", "/ui/team/alerts/scan", ``},
	{"POST", "/ui/team/alerts/watches", `{"kind": "entity", "id": "{E}"}`},
	{"PATCH", "/ui/team/alerts/watches/{W}", `{"kinds": ["expiry"]}`},
	{"POST", "/ui/team/alerts/{A}/state", `{"state": "done"}`},
	{"POST", "/ui/team/alerts/{A}/snooze", `{"days": 2}`},
	{"POST", "/ui/team/alerts/{A}/extend", `{}`},
	{"DELETE", "/ui/team/alerts/watches/{W}", ""},
	{"GET", "/ui/team/inbox", ""},
	{"POST", "/ui/team/notifications/read", `{}`},
	{"POST", "/ui/team/pulse", `{"route": "#/alerts"}`},
}

// signed sends a request with a token, in a name when there is one.
func (l client) signed(token, name, method, path, body string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(method, l.srv.URL+path, strings.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if name != "" {
		req.Header.Set(actorHeader, url.PathEscape(name))
	}
	return l.answer(req)
}

// refusesOthers asks every route of ownRoutes in the name of Vera, with the token of somebody else, and checks that
// what she has stays as it is.
func (l client) refusesOthers(token, entity, watch string) {
	l.t.Helper()
	fill := strings.NewReplacer("{E}", entity, "{W}", watch, "{A}", "alr_0000000000000000")
	for _, name := range []string{"Vera", " vera ", "Nobody"} {
		for _, r := range ownRoutes {
			code, out := l.signed(token, name, r[0], fill.Replace(r[1]), fill.Replace(r[2]))
			l.want(code == http.StatusForbidden, "%s %s as %q: %d %v", r[0], r[1], name, code, out)
		}
	}
	a := l.d.Alerts
	ws, err := a.MyWatches(context.Background(), "Vera")
	l.want(err == nil && len(ws) == 1 && len(store.Strings(ws[0], "kinds")) == 0, "Vera's watches: %v %v", ws, err)
	p, err := a.GetPrefs(context.Background(), "Vera")
	l.want(err == nil && p.SoonDays != 9, "Vera's preferences: %v %v", p, err)
}

// reachesOwn watches, lists, reads and changes as Ann, however the request writes her name.
func (l client) reachesOwn(token, entity string) {
	l.t.Helper()
	for _, name := range []string{"", "Ann", " ann "} {
		code, w := l.signed(token, name, "POST", "/ui/team/alerts/watches", `{"kind": "entity", "id": "`+entity+`"}`)
		l.want(code == http.StatusCreated && w["member"] == "Ann", "watch as %q: %d %v", name, code, w)
		for _, r := range ownRoutes {
			if strings.Contains(r[1], "{A}") {
				continue
			}
			fill := strings.NewReplacer("{E}", entity, "{W}", loose.String(w["id"]))
			code, out := l.signed(token, name, r[0], fill.Replace(r[1]), fill.Replace(r[2]))
			l.want(code/100 == 2, "%s %s as %q: %d %v", r[0], r[1], name, code, out)
		}
	}
}

// crew is a graph and a team where Vera watches an entity: the token of each member, the entity and her watch.
func (l client) crew() (map[string]string, string, string) {
	l.t.Helper()
	l.team()
	tokens := map[string]string{}
	for _, m := range staff {
		tokens[m.Name] = l.token(m.Name)
	}
	items := l.obj("GET", "/ui/entities", nil, nil)["items"].([]any)
	entity := loose.String(items[0].(map[string]any)["id"])
	w, err := l.d.Alerts.Watch(l.t.Context(), "Vera", alerts.WatchIn{Kind: "entity", ID: entity})
	if err != nil {
		l.t.Fatal(err)
	}
	return tokens, entity, store.Str(w, "id")
}

// TestAMemberReachesTheirOwnAlerts signs in with access tokens, and as whoever runs the program, who names whom they
// act for.
func TestAMemberReachesTheirOwnAlerts(t *testing.T) {
	l := loaded(t)
	tokens, entity, watch := l.crew()
	l.refusesOthers(tokens["Ann"], entity, watch)
	l.refusesOthers(tokens["Ada"], entity, watch)
	l.reachesOwn(tokens["Ann"], entity)
	_, out := l.signed(secret, "Vera", "GET", "/ui/team/alerts", "")
	l.want(out["watches"] == 1.0, "the API token reads for Vera: %v", out)
}

// TestNobodyGetsInWithoutAToken asks where whoever runs the program has a token, too.
func TestNobodyGetsInWithoutAToken(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	d.Access.Operator = func(h http.Header) bool { return h.Get("Authorization") == "Bearer "+secret }
	for pattern, need := range New(d, Options{}).served {
		method, path, _ := strings.Cut(pattern, " ")
		at := strings.NewReplacer("{", "", "}", "", "...", "", "$", "").Replace(path)
		code, out := l.as("Ada", method, at, "")
		l.want((code == http.StatusUnauthorized) == (need != access.Anyone), "%s: %d %v", pattern, code, out)
		if need != access.Anyone {
			code, _ = l.signed("argus_0000_wrong", "", method, at, "")
			l.want(code == http.StatusUnauthorized, "%s with a wrong token: %d", pattern, code)
		}
	}
	code, _ := l.as("", "GET", "/", "")
	l.want(code != http.StatusUnauthorized, "the page itself: %d", code)
}

// TestAPersonOfAnotherWorkspace asks for the alerts of a member who has the same name, with a token of this workspace.
func TestAPersonOfAnotherWorkspace(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	req, err := http.NewRequest("GET", srv.URL+"/ui/team/alerts", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+l.token("Vera"))
	req.Header.Set(service.WebTenantHeader, "other")
	code, out := l.answer(req)
	l.want(code == http.StatusForbidden, "%d %v", code, out)
}

// TestNamesThatDifferByADot signs in two people whose names are one in lower case, and adds a third who would be found
// under the name of the first.
func TestNamesThatDifferByADot(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team(service.Invented{Name: "Ilker", Role: "curator"}, service.Invented{Name: "\u0130lker", Role: "curator"},
		service.Invented{Name: " ILKER ", Role: "admin"})
	tokens := map[string]string{"Ilker": l.token("Ilker"), "\u0130lker": l.token("\u0130lker")}
	days := map[string]float64{"Ilker": 11, "\u0130lker": 12}
	for name, n := range days {
		code, out := l.signed(tokens[name], name, "PUT", "/ui/team/alerts/prefs", fmt.Sprintf(`{"soon_days": %v}`, n))
		l.want(code == http.StatusOK, "%s: %d %v", name, code, out)
	}
	for name, n := range days {
		_, out := l.signed(tokens[name], "", "GET", "/ui/team/alerts/prefs", "")
		l.want(out["soon_days"] == n, "%s has the preferences %v", name, out)
		_, me := l.signed(tokens[name], "", "GET", "/ui/team/me", "")
		l.want(me["name"] == name, "%s is taken for %v", name, me["name"])
	}
}

// TestNobodySignsInOnOneMachine reads and changes as whoever the request names, as people choose who they are.
func TestNobodySignsInOnOneMachine(t *testing.T) {
	l := loaded(t)
	_, entity, watch := l.crew()
	code, out := l.as("vera", "GET", "/ui/team/alerts", "")
	l.want(code == http.StatusOK && out["watches"] == 1.0, "Vera: %d %v", code, out)
	code, out = l.as("Vera", "DELETE", "/ui/team/alerts/watches/"+watch, "")
	l.want(code == http.StatusOK, "Vera stops watching: %d %v", code, out)
	code, out = l.as("Ann", "POST", "/ui/team/alerts/watches", `{"kind": "entity", "id": "`+entity+`"}`)
	l.want(code == http.StatusCreated && out["member"] == "Ann", "Ann watches: %d %v", code, out)
}

// TestNoToolReachesAlerts looks for a tool for agents about alerts or for one that takes the name of a member, since a
// tool has no rule for whose alerts it reaches.
func TestNoToolReachesAlerts(t *testing.T) {
	d, _ := serve(t)
	tools := d.Tools()
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, x := range tools {
		text := strings.ToLower(fmt.Sprintf("%s %s", x.Name, x.InputSchema))
		for _, word := range []string{"alert", "watch", "member", "notification", "inbox"} {
			if strings.Contains(text, word) {
				t.Errorf("the tool %s says %s: it must keep to the alerts of who calls", x.Name, word)
			}
		}
	}
}

// TestOnlyAScreenIsAPlaceToBe refuses a pulse from anywhere but a screen of the workbench: the others see it as a link.
func TestOnlyAScreenIsAPlaceToBe(t *testing.T) {
	l, _ := seats(t)
	l.team()
	for route, want := range map[string]int{"#/facts": 200, "": 200, "javascript:alert(1)": 422,
		" javascript:alert(1)//#/facts": 422, "https://example.org/#/facts": 422, "//example.org": 422} {
		code, out := l.as("Vera", "POST", "/ui/team/pulse", fmt.Sprintf(`{"route": %q}`, route))
		l.want(code == want, "a pulse from %q: %d %v", route, code, out)
	}
	_, out := l.as("Ann", "POST", "/ui/team/pulse", `{"route": "#/facts"}`)
	for _, p := range out["here"].([]any) {
		route := loose.String(p.(map[string]any)["route"])
		l.want(route == "" || strings.HasPrefix(route, "#/"), "Vera is shown at %q", route)
	}
}
