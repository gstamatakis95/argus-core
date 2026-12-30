// The SettingsService handler: read and save a namespace's settings, show the effective settings with the layer
// each field came from, and list earlier versions.

package settings

import (
	"context"
	"net/http"
	"time"

	"connectrpc.com/connect"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1/settingsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// Service implements SettingsService over a Store and the resolver it feeds.
type Service struct {
	Store    *Store
	Resolver *kset.Resolver
	// Prompt is the prompt of a model step as the domain that does it sends it.
	Prompt func(ctx context.Context, step string) (guidance.Prompt, error)
	// Saved is told of a scope whose settings changed, nil for nobody.
	Saved func(ctx context.Context, sc scope.Scope)
}

var _ settingsv1connect.SettingsServiceHandler = (*Service)(nil)

// NewService makes the handler and a resolver whose namespace layer is the store, cached for ttl, over
// the operator's settings.
func NewService(st *Store, deployment *settingsv1.Settings, ttl time.Duration) *Service {
	return &Service{Store: st, Resolver: &kset.Resolver{Deployment: deployment, Namespace: st.Source(), TTL: ttl}}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return settingsv1connect.NewSettingsServiceHandler(s, opts...)
	}
}

// response turns a version into a GetResponse. A namespace that was never saved answers empty settings.
func response(v *Version) *settingsv1.GetResponse {
	if v == nil {
		return &settingsv1.GetResponse{Settings: &settingsv1.Settings{}}
	}
	return &settingsv1.GetResponse{Settings: v.Settings, UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedBy: v.By}
}

// Get returns the namespace's stored settings (only the fields it sets).
func (s *Service) Get(ctx context.Context, req *connect.Request[settingsv1.GetRequest]) (
	*connect.Response[settingsv1.GetResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := s.Store.Latest(ctx, sc)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(response(v)), nil
}

// Put validates and saves the namespace's settings, then drops the resolver's cached copy.
func (s *Service) Put(ctx context.Context, req *connect.Request[settingsv1.PutRequest]) (
	*connect.Response[settingsv1.GetResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(req.Msg.GetSettings()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	v, err := s.Store.Save(ctx, sc, req.Msg.GetSettings(), req.Msg.GetMerge(), rpc.By(ctx, req.Msg.GetAuthor()))
	if err != nil {
		return nil, err
	}
	s.Resolver.Forget(sc)
	if s.Saved != nil {
		s.Saved(ctx, sc)
	}
	return connect.NewResponse(response(v)), nil
}

// Effective layers every source for the scope plus the request's overrides and reports each field's layer.
func (s *Service) Effective(ctx context.Context, req *connect.Request[settingsv1.EffectiveRequest]) (
	*connect.Response[settingsv1.EffectiveResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(req.Msg.GetOverrides()); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	st, sources, err := s.Resolver.Resolve(scope.With(ctx, sc), req.Msg.GetOverrides())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&settingsv1.EffectiveResponse{Settings: st, Sources: sources,
		LlmStepsOff: kset.StepsOff(ctx, st, kset.Steps())}), nil
}

// History lists earlier versions of the namespace's settings, newest first.
func (s *Service) History(ctx context.Context, req *connect.Request[settingsv1.HistoryRequest]) (
	*connect.Response[settingsv1.HistoryResponse], error) {
	sc, err := rpc.ScopeOf(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	vs, err := s.Store.History(ctx, sc, int(req.Msg.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &settingsv1.HistoryResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, response(v))
	}
	return connect.NewResponse(out), nil
}
