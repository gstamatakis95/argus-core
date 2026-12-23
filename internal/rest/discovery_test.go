// Tests of picking how the ontology is found: the choice is saved for the namespace, the next run uses it, and the run
// and its change set say which one it was.

package rest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// discoveryOf is the discovery part of the overview.
func (l client) discoveryOf() map[string]any {
	l.t.Helper()
	return l.obj("GET", "/ui/summary", nil, nil)["discovery"].(map[string]any)
}

// picked is the body that picks a discovery method.
func picked(name string) map[string]any {
	return map[string]any{"merge": true, "settings": map[string]any{"algorithms": map[string]any{
		"discovery": map[string]any{"name": name}}}}
}

// TestPickingADiscoveryMethod picks Profile, runs it, and goes back.
func TestPickingADiscoveryMethod(t *testing.T) {
	l := loaded(t)
	was := l.discoveryOf()
	ways := was["methods"].([]any)
	first, second := ways[0].(map[string]any), ways[1].(map[string]any)
	l.want(was["chosen"] == "evidence" && first["title"] == "Standard" && first["experimental"] == false,
		"at the start: %v", was)
	l.want(second["name"] == "profile" && second["title"] == "Profile" && second["experimental"] == true,
		"the second method: %v", second)
	l.want(was["last"].(map[string]any)["method"] == "Standard", "the last run: %v", was["last"])

	l.do(http.StatusOK, "PUT", "/ui/settings", nil, picked("profile"))
	l.want(l.discoveryOf()["chosen"] == "profile", "the choice was not kept: %v", l.discoveryOf())
	l.want(l.discoveryOf()["last"].(map[string]any)["method"] == "Standard", "a choice changed an old run")
	var run map[string]any
	body := l.do(http.StatusAccepted, "POST", "/runs/discovery", nil, map[string]any{"wait": true})
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatal(err)
	}
	l.want(run["status"] == "done" && run["stats"].(map[string]any)["algorithm"] == "profile", "the run: %v", run)
	l.want(l.discoveryOf()["last"].(map[string]any)["method"] == "Profile", "the last run: %v", l.discoveryOf())

	for _, v := range l.list("/ui/versions", nil) {
		l.want(v["kind"] != "discovery" || v["method"] != nil, "a version does not say its method: %v", v)
	}
	for _, cs := range l.list("/ui/changesets", nil) {
		one := l.obj("GET", "/ui/changesets/"+cs["id"].(string), nil, nil)
		l.want(cs["method"] == one["method"], "a change set has two methods: %v and %v", cs, one["method"])
	}
	l.do(http.StatusBadRequest, "PUT", "/ui/settings", nil, picked("guess"))
	l.do(http.StatusOK, "PUT", "/ui/settings", nil, picked("evidence"))
	l.want(l.discoveryOf()["chosen"] == "evidence", "going back: %v", l.discoveryOf())
}

// TestWhoMayPickADiscoveryMethod asks a steward and a curator of the team.
func TestWhoMayPickADiscoveryMethod(t *testing.T) {
	l := loaded(t)
	l.team()
	const body = `{"merge":true,"settings":{"algorithms":{"discovery":{"name":"profile"}}}}`
	code, out := l.as("Ann", "PUT", "/ui/settings", body)
	l.want(code == http.StatusForbidden, "a curator: %d %v", code, out)
	code, out = l.as("Stu", "PUT", "/ui/settings", body)
	l.want(code == http.StatusOK, "a steward: %d %v", code, out)
}
