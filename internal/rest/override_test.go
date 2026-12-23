// Tests of who may change settings for one request, and of a host's people on whom the team's roles have no hold.

package rest

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// manages is a host's rule: only the person named Olga manages settings, and everything else is allowed.
type manages struct{}

// Check asks for the name when the action is to manage settings.
func (manages) Check(_ context.Context, p access.Principal, action string, _ access.Resource) (bool, string, error) {
	return action != access.SettingsManage || p.Subject == "Olga", "no", nil
}

// override asks for the effective settings with some of its own, in the header.
func (l client) override(token, settings string) int {
	l.t.Helper()
	req, err := http.NewRequest("GET", l.srv.URL+"/ui/settings/effective", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(rpc.SettingsHeader, settings)
	code, _ := l.answer(req)
	return code
}

// overrides are settings for one request, and whether they need the right to manage settings.
var overrides = map[string]bool{
	`{"search":{"limit":5}}`:                             false,
	`{"ask":{"recipe":"ask"}}`:                           false,
	`{"llm":{"off":true}}`:                               false,
	`{"uploads":{"max_mb":1}}`:                           false,
	`{"llm":{"off":false}}`:                              true,
	`{"llm":{"budget_usd":100000}}`:                      true,
	`{"llm":{"off":true,"budget_usd":100000}}`:           true,
	`{"review":{"mode":"incremental"}}`:                  true,
	`{"ask":{"writer":"model"}}`:                         true,
	`{"search":{"limit":5},"extraction":{"readings":3}}`: true,
}

// TestWhoMayOverrideSettings asks as people of a host, and as members of the team who sign in.
func TestWhoMayOverrideSettings(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	g := New(d, Options{})
	g.Auth, g.Authz = host{}, manages{}
	srv.Config.Handler = g
	for settings, needs := range overrides {
		want := http.StatusOK
		if needs {
			want = http.StatusForbidden
		}
		l.want(l.override("Vic", settings) == want, "a viewer of the host sends %s, want %d", settings, want)
		l.want(l.override("Olga", settings) == http.StatusOK, "the owner sends %s", settings)
	}
	tokens, _, _ := loaded(t).crewOf(&l)
	t.Setenv("ARGUS_ACCESS", "members")
	l.srv.Config.Handler = New(l.d, Options{})
	loose := `{"llm":{"off":false}}`
	l.want(l.override(tokens["Vera"], loose) == http.StatusForbidden, "a viewer of the team")
	l.want(l.override(tokens["Ada"], loose) == http.StatusOK, "an admin of the team")
}

// crewOf makes the crew and points another client at it.
func (l client) crewOf(at *client) (map[string]string, string, string) {
	*at = l
	return l.crew()
}

// TestARoleOfTheTeamDoesNotBindAHostsPerson lets an owner whom somebody made a viewer of the team go on writing.
func TestARoleOfTheTeamDoesNotBindAHostsPerson(t *testing.T) {
	l := loaded(t)
	l.crew()
	g := New(l.d, Options{})
	g.Auth = host{}
	l.srv.Config.Handler = g
	req, err := http.NewRequest("POST", l.srv.URL+"/ui/team/members",
		strings.NewReader(`{"name":"Eve","role":"viewer"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer Vera")
	req.Header.Set("x-argus-actor", "Vera")
	code, out := l.answer(req)
	l.want(code == http.StatusCreated, "%d %v", code, out)
}

// TestARoleOfTheTeamBindsWhomAMachineNames refuses a viewer whose name a machine or a visitor only declares.
func TestARoleOfTheTeamBindsWhomAMachineNames(t *testing.T) {
	l := loaded(t)
	l.crew()
	g := New(l.d, Options{})
	g.Auth, g.Authz = host{}, manages{}
	l.srv.Config.Handler = g
	for actor, want := range map[string]int{"Vera": http.StatusForbidden, "Ada": http.StatusCreated} {
		for _, who := range []string{"machine", "visitor"} {
			req, err := http.NewRequest("POST", l.srv.URL+"/ui/team/members",
				strings.NewReader(`{"name":"`+who+` of `+actor+`","role":"viewer"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+who)
			req.Header.Set("x-argus-actor", actor)
			code, out := l.answer(req)
			l.want(code == want, "%s as %s: %d %v", who, actor, code, out)
		}
	}
}
