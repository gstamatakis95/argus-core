// Tests of rules over the whole service: a rule from its text
// through a person's correction to the run.

package rest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
)

// plan is a rule on another plan of an account.
const plan = `document: { dsl: '1.1.0', namespace: demo, name: plan-changed, version: '1.0.0' }
schedule: { on: { one: { with: { type: argus.fact.corrected, property: PROPERTY } } } }
input: { from: '${ .[0] }' }
do:
  - note:
      call: log:1.0.0@default
      with: { text: '${ "\(.subject.name): \(.before.value.name) to \(.after.value.name)" }' }
`

// TestAutomationRoutes writes a rule, tries it, publishes it, corrects a fact and reads the run.
func TestAutomationRoutes(t *testing.T) {
	l := loaded(t)
	const at = "/ui/automations"
	catalog := l.obj("GET", at+"/catalog", nil, nil)
	property := ""
	for _, p := range catalog["properties"].([]any) {
		if m := p.(map[string]any); strings.HasPrefix(m["id"].(string), "subscribes") {
			property = m["id"].(string)
		}
	}
	l.want(property != "" && len(catalog["actions"].([]any)) == 7, "catalog %v", catalog)
	src := strings.Replace(plan, "PROPERTY", property, 1)
	bad := l.obj("POST", at+"/check", nil, map[string]any{"source": plan})
	l.want(len(bad["problems"].([]any)) == 1, "check %v", bad)
	l.do(400, "POST", at+"/rules", nil, map[string]any{"source": "x"})
	l.do(201, "POST", at+"/rules", nil, map[string]any{"source": plan})
	l.do(409, "POST", at+"/rules", nil, map[string]any{"source": plan})
	l.do(400, "POST", at+"/rules/plan-changed/publish", nil, nil)
	saved := l.obj("PUT", at+"/rules/plan-changed", nil, map[string]any{"source": src})
	l.want(saved["state"] == "draft" && len(saved["problems"].([]any)) == 0, "saved %v", saved)
	live := l.obj("POST", at+"/rules/plan-changed/publish", nil, nil)["rule"].(map[string]any)
	l.want(live["state"] == "live" && live["version"] == 1.0, "live %v", live)

	about := l.correctPlan()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{rules.JobKind}, Handler: l.d.Run}
	var runs []any
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		runs = l.obj("GET", at+"/runs", map[string]string{"rule": "plan-changed"}, nil)["items"].([]any)
		if len(runs) == 1 && runs[0].(map[string]any)["state"] != "waiting" {
			break
		}
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	l.want(len(runs) == 1, "runs %v", runs)
	run := runs[0].(map[string]any)
	l.want(run["state"] == "finished" && run["about"] == about, "run %v", run)
	steps := l.obj("GET", at+"/runs/"+run["id"].(string), nil, nil)["steps"].([]any)
	l.want(len(steps) == 1, "steps %v", steps)
	l.do(409, "POST", at+"/runs/"+run["id"].(string)+"/answer", nil, map[string]any{"answer": "again"})
	tried := l.obj("POST", at+"/try", nil, map[string]any{"source": src})
	l.want(tried["started"] == 1.0, "tried %v", tried)

	paused := l.obj("POST", at+"/rules/plan-changed/pause", nil, map[string]any{"why": "test"})
	l.want(paused["state"] == "paused", "paused %v", paused)
	hist := l.obj("GET", at+"/rules/plan-changed/history", nil, nil)
	l.want(len(hist["versions"].([]any)) == 1 && len(hist["entries"].([]any)) == 4, "history %v", hist)
	l.do(200, "DELETE", at+"/rules/plan-changed", nil, nil)
	l.do(404, "GET", at+"/rules/plan-changed", nil, nil)
	l.do(400, "PUT", at+"/connections/pager", nil, map[string]any{"kind": "webhook", "url": "http://10.0.0.1"})
}

// correctPlan changes the plan of an account by hand and returns the name of the account.
func (l client) correctPlan() string {
	l.t.Helper()
	page := l.obj("GET", "/ui/facts", map[string]string{"limit": "100"}, nil)
	var fact map[string]any
	other := ""
	for _, f := range page["items"].([]any) {
		m := f.(map[string]any)
		if m["property"].(map[string]any)["label"] != "subscribes to" {
			continue
		}
		if fact == nil {
			fact = m
		} else if id := idOf(m["object"]); id != idOf(fact["object"]) {
			other = id
		}
	}
	l.want(fact != nil && other != "", "two plans in %v", page["items"])
	l.do(200, "POST", "/ui/facts/"+fact["id"].(string)+"/edit", nil,
		map[string]any{"edit": map[string]any{"object_id": other}})
	return fact["subject"].(map[string]any)["name"].(string)
}

// idOf is the id of a thing.
func idOf(v any) string {
	m, _ := v.(map[string]any)
	id, _ := m["id"].(string)
	return id
}
