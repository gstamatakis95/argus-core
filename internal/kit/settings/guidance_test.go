// Tests of how the layers of guidance combine, and of what a request may say without the right to manage settings.

package settings

import (
	"context"
	"strings"
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
)

// facts is a layer that says something about facts.
func facts(text string, replace bool) *settingsv1.Settings {
	return &settingsv1.Settings{Guidance: &settingsv1.Guidance{Facts: &settingsv1.Guide{Text: &text,
		Replace: &replace}}}
}

// TestGuidanceLayers adds the words of each layer in order, once, and starts afresh with a layer that replaces.
func TestGuidanceLayers(t *testing.T) {
	r := &Resolver{Deployment: facts("one", false), Tenant: fixed(facts("two", false)),
		Namespace: fixed(facts("three", false))}
	ctx := context.Background()
	for _, c := range []struct {
		request *settingsv1.Settings
		text    string
		replace bool
	}{{nil, "one\n\ntwo\n\nthree", false}, {facts("three", false), "one\n\ntwo\n\nthree", false},
		{facts("four", false), "one\n\ntwo\n\nthree\n\nfour", false}, {facts("four", true), "four", true},
		{facts("", true), "", true}} {
		st, src, err := r.Resolve(ctx, c.request)
		got := st.GetGuidance().GetFacts()
		if err != nil || got.GetText() != c.text || got.GetReplace() != c.replace || src["guidance.facts.text"] == "" {
			t.Errorf("%v: %q %v from %v, %v", c.request, got.GetText(), got.GetReplace(), src, err)
		}
	}
	l, err := r.Guidance(ctx)
	if err != nil || l.Above.GetFacts().GetText() != "one\n\ntwo" || l.Own.GetFacts().GetText() != "three" {
		t.Errorf("apart: %v %v", l, err)
	}
	if got := facts("one", false); r.Deployment.String() != got.String() {
		t.Errorf("resolving changed the deployment's layer to %v", r.Deployment)
	}
}

// TestGuidanceLimits refuses a text that is too long, and lets everybody say how an answer reads and nothing else.
func TestGuidanceLimits(t *testing.T) {
	if Validate(facts(strings.Repeat("ä", LongestGuide), false)) != nil {
		t.Error("the longest text was refused")
	}
	if Validate(facts(strings.Repeat("a", LongestGuide+1), false)) == nil {
		t.Error("a text that is too long was accepted")
	}
	answer := &settingsv1.Settings{Guidance: &settingsv1.Guidance{Answers: &settingsv1.Guide{Text: new("Short.")}}}
	if !Harmless(answer) || Harmless(facts("x", false)) {
		t.Error("the wrong guidance needs a right")
	}
}
