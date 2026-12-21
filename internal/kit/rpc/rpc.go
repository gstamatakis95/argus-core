// Package rpc wires domains together over ConnectRPC. One handler serves gRPC, gRPC-Web and Connect JSON, so
// domains talk gRPC to each other and the browser can call the same services. Every call goes through one
// interceptor that authenticates the caller, binds the tenant and namespace to the context and records
// argus.rpc.* metrics. In one process a domain calls another through its handler directly: a generated Connect
// handler interface has the same methods as its client.
package rpc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

const (
	// TenantHeader names the tenant a call works in.
	TenantHeader = "Argus-Tenant"
	// NamespaceHeader names the namespace a call works in.
	NamespaceHeader = "Argus-Namespace"
	// SettingsHeader carries a call's settings overrides as protojson argus.settings.v1.Settings.
	SettingsHeader = "Argus-Settings"
)

// Principal is who is calling.
type Principal struct {
	Subject string
	Kind    string
	Roles   []string
	Tenant  string
}

// Authenticator turns a call's headers into a principal. The platform plugs in a token check; core's default,
// Local, trusts the machine it runs on.
type Authenticator interface {
	Authenticate(ctx context.Context, h http.Header) (Principal, error)
}

// Local accepts every caller as the local user, the default of a single-user run.
type Local struct{}

// Authenticate returns the local user.
func (Local) Authenticate(context.Context, http.Header) (Principal, error) {
	return Principal{Subject: "local", Kind: "human", Roles: []string{"admin"}}, nil
}

// principalKey is the context key of the caller.
type principalKey struct{}

// WithPrincipal returns a context that carries the caller.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf returns the caller a context carries.
func PrincipalOf(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Interceptor authenticates, scopes and measures every call.
type Interceptor struct {
	Auth Authenticator
}

// NewInterceptor builds the interceptor; a nil authenticator means Local.
func NewInterceptor(a Authenticator) *Interceptor {
	if a == nil {
		a = Local{}
	}
	return &Interceptor{Auth: a}
}

// admit authenticates a call and binds its principal and scope to the context.
func (i *Interceptor) admit(ctx context.Context, h http.Header) (context.Context, error) {
	p, err := i.Auth.Authenticate(ctx, h)
	if err != nil {
		return ctx, connect.NewError(connect.CodeUnauthenticated, err)
	}
	s, err := scopeOf(h, p)
	if err != nil {
		return ctx, err
	}
	ctx = scope.With(WithPrincipal(ctx, p), s)
	return overrides(ctx, h.Get(SettingsHeader))
}

// overrides binds the settings overrides of a call's header to the context after checking them.
func overrides(ctx context.Context, raw string) (context.Context, error) {
	if raw == "" {
		return ctx, nil
	}
	o := &settingsv1.Settings{}
	if err := protojson.Unmarshal([]byte(raw), o); err != nil {
		return ctx, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err := settings.Validate(o); err != nil {
		return ctx, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return settings.WithOverrides(ctx, o), nil
}

// scopeOf reads the call's scope from its headers; a principal bound to a tenant may not name another.
func scopeOf(h http.Header, p Principal) (scope.Scope, error) {
	t, ns := h.Get(TenantHeader), h.Get(NamespaceHeader)
	if t == "" {
		t = p.Tenant
	}
	s, err := scope.New(t, ns)
	if err != nil {
		return s, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if p.Tenant != "" && s.Tenant != p.Tenant {
		return s, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
	}
	return s, nil
}

// WrapUnary admits and measures a unary call; outgoing calls get the context's scope as headers.
func (i *Interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if req.Spec().IsClient {
			stamp(ctx, req.Header())
			return next(ctx, req)
		}
		start := time.Now()
		ctx, err := i.admit(ctx, req.Header())
		var resp connect.AnyResponse
		if err == nil {
			resp, err = next(ctx, req)
		}
		measure(req.Spec().Procedure, start, err)
		return resp, err
	}
}

// WrapStreamingClient stamps the scope on outgoing streams.
func (i *Interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		stamp(ctx, conn.RequestHeader())
		return conn
	}
}

// WrapStreamingHandler admits and measures a streaming call.
func (i *Interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		start := time.Now()
		ctx, err := i.admit(ctx, conn.RequestHeader())
		if err == nil {
			err = next(ctx, conn)
		}
		measure(conn.Spec().Procedure, start, err)
		return err
	}
}

// stamp copies the context's scope and settings overrides onto an outgoing call.
func stamp(ctx context.Context, h http.Header) {
	if s, ok := scope.From(ctx); ok {
		h.Set(TenantHeader, s.Tenant)
		h.Set(NamespaceHeader, s.Namespace)
	}
	if o := settings.OverridesOf(ctx); o != nil {
		if b, err := protojson.Marshal(o); err == nil {
			h.Set(SettingsHeader, string(b))
		}
	}
}

// measure records one call's count and latency.
func measure(procedure string, start time.Time, err error) {
	service, method := split(procedure)
	code := "ok"
	if err != nil {
		code = connect.CodeOf(err).String()
	}
	tags := map[string]string{"service": service, "method": method, "code": code}
	telemetry.Count("argus.rpc.requests", 1, tags)
	telemetry.Histogram("argus.rpc.latency", time.Since(start).Seconds(), tags)
}

// split turns "/argus.registry.v1.RegistryService/Get" into service and method.
func split(procedure string) (string, string) {
	parts := strings.Split(strings.Trim(procedure, "/"), "/")
	if len(parts) != 2 {
		return procedure, ""
	}
	return parts[0], parts[1]
}
