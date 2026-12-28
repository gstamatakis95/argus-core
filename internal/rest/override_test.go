// Tests of who may change settings for one request.

package rest

import (
	"net/http"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
)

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
	`{"guidance":{"answers":{"text":"Be brief."}}}`:      false,
	`{"guidance":{"about":{"text":"We sell boats."}}}`:   true,
	`{"review":{"mode":"incremental"}}`:                  true,
	`{"ask":{"writer":"model"}}`:                         true,
	`{"search":{"limit":5},"extraction":{"readings":3}}`: true,
}

// TestWhoMayOverrideSettings asks as somebody who manages the settings and as somebody who does not.
func TestWhoMayOverrideSettings(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	reader, manager := l.token("Vera"), l.token("Stu")
	for settings, needs := range overrides {
		want := http.StatusOK
		if needs {
			want = http.StatusForbidden
		}
		l.want(l.override(reader, settings) == want, "a viewer sends %s, want %d", settings, want)
		l.want(l.override(manager, settings) == http.StatusOK, "a steward sends %s", settings)
	}
}
