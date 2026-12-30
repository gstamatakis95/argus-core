// Guidance as people see and change it: each part of the work with its standard text, what every layer says and the
// steps that read it. What a namespace says is one more version of its settings.

package settings

import (
	"context"
	"slices"
	"strings"

	"connectrpc.com/connect"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// GetGuidance shows every part that people can guide in the scope.
func (s *Service) GetGuidance(ctx context.Context, req *connect.Request[settingsv1.GetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return s.guidance(scope.With(ctx, sc))
}

// guidance shows every part in the context's scope.
func (s *Service) guidance(ctx context.Context) (*connect.Response[settingsv1.GetGuidanceResponse], error) {
	layers, err := s.Resolver.Guidance(ctx)
	if err != nil {
		return nil, err
	}
	st, _, err := s.Resolver.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := &settingsv1.GetGuidanceResponse{}
	for _, p := range guidance.Parts() {
		all := p.Of(layers.All)
		out.Parts = append(out.Parts, &settingsv1.GuidancePart{Part: p.Name, Title: p.Title, Does: p.Does,
			Example: p.Example, Standard: p.Standard(), StandardUsed: !all.GetReplace(), Own: p.Of(layers.Own),
			Above: p.Of(layers.Above).GetText(), Text: all.GetText(), Steps: p.Steps,
			StepsOff: kset.StepsOff(ctx, st, p.Steps)})
	}
	return connect.NewResponse(out), nil
}

// partCalled finds a part by its name.
func partCalled(name string) (guidance.Part, error) {
	parts := guidance.Parts()
	names := make([]string, len(parts))
	for i, p := range parts {
		if p.Name == name {
			return p, nil
		}
		names[i] = p.Name
	}
	return guidance.Part{}, fault.Invalid("part must be one of %v", names)
}

// guideFor checks a guide for a part and returns it the way it is saved. One with no text that replaces nothing is
// none.
func guideFor(part guidance.Part, g *settingsv1.Guide) (*settingsv1.Guide, error) {
	text := strings.TrimSpace(g.GetText())
	if text == "" && !g.GetReplace() {
		return nil, nil
	}
	guide, said := &settingsv1.Guide{Text: &text, Replace: new(g.GetReplace())}, &settingsv1.Guidance{}
	part.Put(said, guide)
	if err := kset.Validate(&settingsv1.Settings{Guidance: said}); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	return guide, nil
}

// putting is the change to a namespace's settings that saves a guide for a part.
func putting(part guidance.Part, guide *settingsv1.Guide) func(*settingsv1.Settings) {
	return func(body *settingsv1.Settings) {
		if body.Guidance == nil {
			body.Guidance = &settingsv1.Guidance{}
		}
		part.Put(body.Guidance, guide)
	}
}

// SetGuidance saves what the namespace says about one part, and answers with all of them.
func (s *Service) SetGuidance(ctx context.Context, req *connect.Request[settingsv1.SetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(req.Msg.GetPart())
	if err != nil {
		return nil, err
	}
	guide, err := guideFor(part, req.Msg.GetGuide())
	if err != nil {
		return nil, err
	}
	if _, err := s.Store.Change(ctx, sc, rpc.By(ctx, req.Msg.GetAuthor()), putting(part, guide)); err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	return s.guidance(scope.With(ctx, sc))
}

// PreviewGuidance shows what a model is sent for the steps that read a part, with a guide that is not saved if the
// request holds one.
func (s *Service) PreviewGuidance(ctx context.Context, req *connect.Request[settingsv1.PreviewGuidanceRequest]) (
	*connect.Response[settingsv1.PreviewGuidanceResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	part, err := partCalled(req.Msg.GetPart())
	if err != nil {
		return nil, err
	}
	ctx = scope.With(ctx, sc)
	if req.Msg.GetGuide() != nil {
		guide, err := guideFor(part, req.Msg.GetGuide())
		if err != nil {
			return nil, err
		}
		ctx = kset.WithDraft(ctx, putting(part, guide))
	}
	st, _, err := s.Resolver.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	off, out := kset.StepsOff(ctx, st, part.Steps), &settingsv1.PreviewGuidanceResponse{}
	for _, step := range part.Steps {
		p, err := s.Prompt(ctx, step)
		if err != nil {
			return nil, err
		}
		out.Prompts = append(out.Prompts, &settingsv1.GuidedPrompt{Step: step, System: p.System, Message: p.Message,
			Said: guidance.Said(ctx, guidance.Reading(step)...), Off: slices.Contains(off, step)})
	}
	return connect.NewResponse(out), nil
}
