// Tests of guidance: what people say reaches the prompts of its steps only, adds to the standard text or takes its
// place, and leaves a prompt as it was when nobody says anything.

package guidance

import (
	"context"
	"strings"
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// told returns a context whose request carries guidance.
func told(g *settingsv1.Guidance) context.Context {
	return kset.WithOverrides(context.Background(), &settingsv1.Settings{Guidance: g})
}

// says is a guide.
func says(text string, replace bool) *settingsv1.Guide {
	return &settingsv1.Guide{Text: &text, Replace: &replace}
}

// TestAdd puts the namespace's words first, then those of the part, and none of another part.
func TestAdd(t *testing.T) {
	if got := Add(context.Background(), "Do it.", Facts); got != "Do it." {
		t.Errorf("without guidance the prompt became %q", got)
	}
	ctx := told(&settingsv1.Guidance{About: says("We sell boats.", false), Facts: says("Note {prices}.", false),
		Answers: says("Be brief.", false)})
	got := Add(ctx, "Do it.", Facts)
	if !strings.HasPrefix(got, "Do it.\n\n") || !strings.Contains(got, "We sell boats.\n\nNote {prices}.") ||
		strings.Contains(got, "Be brief.") {
		t.Errorf("the prompt is %q", got)
	}
}

// TestStandard keeps the standard text until somebody replaces it.
func TestStandard(t *testing.T) {
	was := Standard(context.Background(), Facts)
	if was == "" || Standard(told(&settingsv1.Guidance{Facts: says("More.", false)}), Facts) != was {
		t.Error("the standard text is gone")
	}
	if got := Standard(told(&settingsv1.Guidance{Facts: says("", true)}), Facts); got != "" {
		t.Errorf("a replaced text is still %q", got)
	}
	if About.Standard() != "" || strings.Contains((*Facts).Standard(), "\n  ") {
		t.Error("the text for people has the line breaks of the prompt")
	}
}

// TestForAnswer adds the guide of one question to what the request carries already.
func TestForAnswer(t *testing.T) {
	ctx := ForAnswer(told(&settingsv1.Guidance{Answers: says("Be brief.", false)}), says("Answer in Greek.", false))
	if got := Add(ctx, "", Answers); !strings.Contains(got, "Be brief.\n\nAnswer in Greek.") {
		t.Errorf("the prompt is %q", got)
	}
	if ForAnswer(ctx, nil) != ctx {
		t.Error("a question without a guide changed the context")
	}
}
