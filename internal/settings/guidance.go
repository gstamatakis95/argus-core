// Guidance as people see and change it: each part of the work with its standard text, what every layer says and the
// steps that read it. What a namespace says is one more version of its settings.

package settings

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/guidance"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// GetGuidance shows every part that people can guide in the scope.
func (s *Service) GetGuidance(ctx context.Context, req *connect.Request[settingsv1.GetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := scopeFor(ctx, req.Msg.GetScope())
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

// SetGuidance saves what the namespace says about one part, and answers with all of them. A guide with no text that
// replaces nothing is none.
func (s *Service) SetGuidance(ctx context.Context, req *connect.Request[settingsv1.SetGuidanceRequest]) (
	*connect.Response[settingsv1.GetGuidanceResponse], error) {
	sc, err := scopeFor(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	parts := guidance.Parts()
	i := slices.IndexFunc(parts, func(p guidance.Part) bool { return p.Name == req.Msg.GetPart() })
	if i < 0 {
		names := make([]string, len(parts))
		for j, p := range parts {
			names[j] = p.Name
		}
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("part must be one of %v", names))
	}
	var guide *settingsv1.Guide
	if text := strings.TrimSpace(req.Msg.GetGuide().GetText()); text != "" || req.Msg.GetGuide().GetReplace() {
		guide = &settingsv1.Guide{Text: &text, Replace: new(req.Msg.GetGuide().GetReplace())}
	}
	said := &settingsv1.Guidance{}
	parts[i].Put(said, guide)
	if err := kset.Validate(&settingsv1.Settings{Guidance: said}); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	_, err = s.Store.Change(ctx, sc, authorOf(ctx, req.Msg.GetAuthor()), func(body *settingsv1.Settings) {
		if body.Guidance == nil {
			body.Guidance = &settingsv1.Guidance{}
		}
		parts[i].Put(body.Guidance, guide)
	})
	if err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	return s.guidance(scope.With(ctx, sc))
}
