// Tests of showing people the prompts that their guidance goes into.

package rest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// preview asks for the prompts of a part as somebody of the team.
func (l client) preview(who, part, body string) []map[string]any {
	l.t.Helper()
	code, out := l.as(who, "POST", "/ui/guidance/"+part+"/preview", body)
	l.want(code == http.StatusOK, "%s previews %s: %d %v", who, part, code, out)
	var all []map[string]any
	for _, p := range out["prompts"].([]any) {
		all = append(all, p.(map[string]any))
	}
	return all
}

// TestPreviewGuidance shows the prompts of every step with a text that is not saved, to somebody who may only read.
func TestPreviewGuidance(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	for _, part := range guidance.Parts() {
		was := l.preview("Vera", part.Name, "")
		now := l.preview("Vera", part.Name, `{"text": "Mind the {zebra}."}`)
		l.want(len(now) == len(part.Steps), "%s shows %d prompts for %v", part.Name, len(now), part.Steps)
		for i, p := range now {
			system := fmt.Sprint(p["system"])
			l.want(p["step"] == part.Steps[i] && p["message"] != nil, "%s: %v", part.Name, p)
			l.want(strings.Count(system, "Mind the {zebra}.") == 1, "%s of %s lacks the text: %s", p["step"],
				part.Name, system)
			l.want(strings.HasPrefix(system, fmt.Sprint(was[i]["system"])), "%s changed more", p["step"])
			l.want(fmt.Sprint(p["said"]) == "[Mind the {zebra}.]", "%s marks %v", p["step"], p["said"])
			l.want(p["off"] == true, "a model does %s, and none is set up", p["step"])
		}
	}
	first, _, _ := strings.Cut(prompts.Text("guidance/answers"), "\n")
	shows := func(body string) bool {
		return strings.Contains(fmt.Sprint(l.preview("Vera", "answers", body)[0]["system"]), first)
	}
	l.want(shows("") && !shows(`{"replace": true}`), "replacing leaves the standard text")
}

// TestPreviewSaved shows what is saved, a text in its place, and saves nothing itself.
func TestPreviewSaved(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	code, out := l.as("Vera", "PUT", "/ui/guidance/facts", `{"text": "Note prices."}`)
	l.want(code == http.StatusForbidden, "a viewer saves guidance: %d %v", code, out)
	code, out = l.as("Stu", "PUT", "/ui/guidance/facts", `{"text": "Note prices."}`)
	l.want(code == http.StatusOK, "a steward saves guidance: %d %v", code, out)
	for body, want := range map[string]string{"": "[Note prices.]", `{"text": "Note deadlines."}`: "[Note deadlines.]",
		`{"text": ""}`: "<nil>"} {
		got := l.preview("Vera", "facts", body)[0]
		l.want(fmt.Sprint(got["said"]) == want, "%q shows %v, want %s", body, got["said"], want)
	}
	code, _ = l.as("Vera", "POST", "/ui/guidance/weather/preview", "")
	l.want(code == http.StatusBadRequest, "an unknown part: %d", code)
	saved := l.preview("Vera", "facts", "")
	l.want(slices.ContainsFunc(saved, func(p map[string]any) bool {
		return strings.Contains(fmt.Sprint(p["system"]), "Note prices.")
	}), "the preview changed what is saved")
}
