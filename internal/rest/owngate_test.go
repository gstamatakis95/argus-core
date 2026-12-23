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

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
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
	ctx := context.Background()
	rv, err := l.d.ReviewIn(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	tokens := map[string]string{}
	for _, m := range [][2]string{{"Ada", "admin"}, {"Ann", "curator"}, {"Vera", "viewer"}} {
		row, err := rv.AddMember(ctx, m[0], m[1], "", "")
		if err != nil {
			l.t.Fatal(err)
		}
		tokens[m[0]] = store.Str(row, "token")
	}
	items := l.obj("GET", "/ui/entities", nil, nil)["items"].([]any)
	entity := loose.String(items[0].(map[string]any)["id"])
	w, err := l.d.Alerts.Watch(ctx, "Vera", alerts.WatchIn{Kind: "entity", ID: entity})
	if err != nil {
		l.t.Fatal(err)
	}
	return tokens, entity, store.Str(w, "id")
}

// TestAMemberReachesTheirOwnAlerts signs in with personal tokens, and with the API token, which names whom it acts for.
func TestAMemberReachesTheirOwnAlerts(t *testing.T) {
	for _, service := range []string{"", "secret"} {
		l := loaded(t)
		tokens, entity, watch := l.crew()
		t.Setenv("ARGUS_ACCESS", "members")
		g := New(l.d, Options{})
		g.Token = service
		l.srv.Config.Handler = g
		l.refusesOthers(tokens["Ann"], entity, watch)
		l.refusesOthers(tokens["Ada"], entity, watch)
		l.reachesOwn(tokens["Ann"], entity)
		if service != "" {
			_, out := l.signed(service, "Vera", "GET", "/ui/team/alerts", "")
			l.want(out["watches"] == 1.0, "the API token reads for Vera: %v", out)
		}
		t.Setenv("ARGUS_ACCESS", "open")
	}
}

// host names the caller a token stands for, as a host with its own sign-in does.
type host struct{}

// Authenticate takes the token for the name of a person, and machine for a service.
func (host) Authenticate(_ context.Context, h http.Header) (access.Principal, error) {
	who, _ := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	switch who {
	case "":
		return access.Principal{}, errNoPerson
	case "machine":
		return access.Principal{Subject: who, Kind: access.Service}, nil
	case "visitor":
		return access.Principal{Kind: who}, nil
	}
	return access.Principal{Subject: who, Kind: "user"}, nil
}

// TestAHostNamesThePerson asks a workbench whose host signs people in.
func TestAHostNamesThePerson(t *testing.T) {
	l := loaded(t)
	_, entity, watch := l.crew()
	g := New(l.d, Options{})
	g.Auth = host{}
	l.srv.Config.Handler = g
	l.refusesOthers("Ann", entity, watch)
	l.reachesOwn("ann", entity)
	_, out := l.signed("machine", "Vera", "GET", "/ui/team/alerts", "")
	l.want(out["watches"] == 1.0, "a machine reads for Vera: %v", out)
	code, out := l.as("Vera", "GET", "/ui/team/alerts", "")
	l.want(code == http.StatusUnauthorized, "nobody signed in: %d %v", code, out)
}

// elsewhere is a host whose callers are of another tenant.
type elsewhere struct{}

// Authenticate names a person of the tenant other.
func (elsewhere) Authenticate(context.Context, http.Header) (access.Principal, error) {
	return access.Principal{Subject: "Vera", Kind: "user", Tenant: "other"}, nil
}

// TestAPersonOfAnotherTenant asks for the alerts of a member who has the same name.
func TestAPersonOfAnotherTenant(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	g := New(d, Options{})
	g.Auth = elsewhere{}
	srv.Config.Handler = g
	code, out := l.as("Vera", "GET", "/ui/team/alerts", "")
	l.want(code == http.StatusForbidden, "%d %v", code, out)
}

// TestNamesThatDifferByADot signs in two people whose names are one in lower case, and adds a third who would be found
// under the name of the first.
func TestNamesThatDifferByADot(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	rv, err := d.ReviewIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for _, name := range []string{"Ilker", "\u0130lker"} {
		row, err := rv.AddMember(context.Background(), name, "curator", "", "")
		if err != nil {
			t.Fatal(err)
		}
		tokens[name] = store.Str(row, "token")
	}
	if _, err := rv.AddMember(context.Background(), " ILKER ", "admin", "", ""); err == nil {
		t.Error("one name was given twice")
	}
	t.Setenv("ARGUS_ACCESS", "members")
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
