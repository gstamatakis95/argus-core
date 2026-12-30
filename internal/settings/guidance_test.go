// Tests of the guidance of a namespace: saved, shown with its standard text, and taken back.

package settings

import (
	"context"
	"slices"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
)

// guide saves what a namespace says about a part and returns the part as it is then.
func guide(t *testing.T, s *Service, sc *commonv1.Scope, part string, g *settingsv1.Guide) *settingsv1.GuidancePart {
	t.Helper()
	r, err := s.SetGuidance(context.Background(), connect.NewRequest(&settingsv1.SetGuidanceRequest{Scope: sc,
		Part: part, Guide: g}))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Msg.GetParts(), func(p *settingsv1.GuidancePart) bool { return p.GetPart() == part })
	if i < 0 {
		t.Fatalf("no part %s", part)
	}
	return r.Msg.GetParts()[i]
}

// TestGuidance saves what a namespace says about facts beside its other settings, and takes it back.
func TestGuidance(t *testing.T) {
	s, ctx := newService(t), context.Background()
	sc := &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}
	put(t, s, "kb1", &settingsv1.Settings{Search: &settingsv1.Search{Recipe: new("bm25")}}, false)
	set := func(part string, g *settingsv1.Guide) *settingsv1.GuidancePart { return guide(t, s, sc, part, g) }
	for range 2 {
		p := set("facts", &settingsv1.Guide{Text: new(" Note prices. ")})
		if p.GetOwn().GetText() != "Note prices." || p.GetText() != "Note prices." || !p.GetStandardUsed() ||
			p.GetStandard() == "" || len(p.GetSteps()) == 0 {
			t.Fatalf("saved %v", p)
		}
	}
	if p := set("facts", &settingsv1.Guide{Replace: new(true)}); p.GetStandardUsed() || p.GetText() != "" {
		t.Fatalf("replaced by nothing %v", p)
	}
	if p := set("facts", nil); p.GetOwn() != nil || !p.GetStandardUsed() {
		t.Fatalf("taken back %v", p)
	}
	st, err := s.Get(ctx, connect.NewRequest(&settingsv1.GetRequest{Scope: sc}))
	if err != nil || st.Msg.GetSettings().GetSearch().GetRecipe() != "bm25" {
		t.Fatalf("the other settings: %v %v", st, err)
	}
	_, err = s.SetGuidance(ctx, connect.NewRequest(&settingsv1.SetGuidanceRequest{Scope: sc, Part: "weather"}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("an unknown part: %v", err)
	}
}
