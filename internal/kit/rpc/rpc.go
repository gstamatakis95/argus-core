// Package rpc wires domains together over ConnectRPC. One handler serves gRPC, gRPC-Web and Connect JSON, so
// domains talk gRPC to each other and the browser can call the same services. Every call goes through one
// interceptor that authenticates the caller, binds the tenant and namespace to the context and records
// argus.rpc.* metrics. In one process a domain calls another through its handler directly: a generated Connect
// handler interface has the same methods as its client.
package rpc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// TenantHeader names the tenant a call works in.
	TenantHeader = "Argus-Tenant"
	// NamespaceHeader names the namespace a call works in.
	NamespaceHeader = "Argus-Namespace"
	// WebNamespaceHeader is another name of it, which the workbench and the plugin for agents send.
	WebNamespaceHeader = "X-Argus-Namespace"
	// SettingsHeader carries a call's settings overrides as protojson argus.settings.v1.Settings.
	SettingsHeader = "Argus-Settings"
)

// errTenant refuses a call into another tenant.
var errTenant = errors.New("tenant is not the caller's")

// Principal is who is calling (ports/access).
type Principal = access.Principal

// Authenticator turns a call's headers into a principal (ports/access).
type Authenticator = access.Authenticator

// local accepts every caller as the local user (ports/access).
type local = access.Local

// withPrincipal returns a context that carries the caller.
func withPrincipal(ctx context.Context, p Principal) context.Context {
	return access.WithPrincipal(ctx, p)
}

// PrincipalOf returns the caller bound to ctx.
func PrincipalOf(ctx context.Context) (Principal, bool) {
	return access.PrincipalOf(ctx)
}

// Interceptor authenticates, scopes, authorizes and measures every call.
type Interceptor struct {
	Auth  Authenticator
	Authz access.Authorizer
	// Entered, when set, is told of every message that is let into the context's scope, before its handler gets it. A
	// call with one message goes on with the context it returns.
	Entered func(ctx context.Context, procedure string) (context.Context, error)
	// Around, when set, goes around the handler of every call with one message, once the caller is let in.
	Around func(next connect.UnaryFunc) connect.UnaryFunc
}

// newInterceptor builds the interceptor. A nil authenticator means Local, and every call is allowed until Authz
// is set.
func newInterceptor(a Authenticator) *Interceptor {
	if a == nil {
		a = local{}
	}
	return &Interceptor{Auth: a, Authz: access.AllowAll{}}
}

// admit authenticates and authorizes a call and binds its principal, scope and settings overrides to the context.
func (i *Interceptor) admit(ctx context.Context, procedure string, h http.Header) (context.Context, error) {
	p, err := i.Auth.Authenticate(ctx, h)
	if err != nil {
		return ctx, coded(connect.CodeUnauthenticated, err)
	}
	s, err := scopeOf(h, p)
	if err != nil {
		return ctx, err
	}
	if err := i.authorize(ctx, p, procedure, s); err != nil {
		return ctx, err
	}
	ctx = scope.With(access.WithAuthorizer(withPrincipal(ctx, p), i.Authz), s)
	if ctx, err = WithOverrides(ctx, h.Get(SettingsHeader)); err != nil {
		return ctx, connect.NewError(overrideCode(err), err)
	}
	return ctx, nil
}

// coded gives an error a code, unless it has one.
func coded(code connect.Code, err error) error {
	if e := new(connect.Error); errors.As(err, &e) {
		return e
	}
	return connect.NewError(code, err)
}

// overrideCode is the code of a call whose overrides were refused.
func overrideCode(err error) connect.Code {
	if errors.Is(err, ErrOverride) {
		return connect.CodePermissionDenied
	}
	return connect.CodeInvalidArgument
}

// WithOverrides binds the settings overrides of a request, written as JSON, to its context after checking them. None
// when raw is empty. A request may lower the size of the largest file and never raise it, since that size protects the
// process from the request. ErrOverride says that the caller may not decide what the overrides decide.
func WithOverrides(ctx context.Context, raw string) (context.Context, error) {
	if raw == "" {
		return ctx, nil
	}
	o := &settingsv1.Settings{}
	if err := protojson.Unmarshal([]byte(raw), o); err != nil {
		return ctx, fmt.Errorf("settings: %w", err)
	}
	if err := settings.Validate(o); err != nil {
		return ctx, err
	}
	if err := mayOverride(ctx, o); err != nil {
		return ctx, err
	}
	if up := o.GetUploads(); up != nil && up.MaxMb != nil {
		up.MaxMb = new(min(up.GetMaxMb(), settings.Effective(ctx).GetUploads().GetMaxMb()))
	}
	return settings.WithOverrides(ctx, o), nil
}

// ErrOverride refuses overrides of what only somebody who manages the settings may decide.
var ErrOverride = errors.New("these settings can be changed for one request only with the right to manage settings")

// mayOverride asks whether the caller may override what o sets. How a search runs and how an answer reads is anybody's
// choice, and so is to do without models. Everything else decides what may leave the namespace, what it costs or what
// waits for a person.
func mayOverride(ctx context.Context, o *settingsv1.Settings) error {
	if o == nil || settings.Harmless(o) {
		return nil
	}
	s := scope.Of(ctx)
	ok, _, err := access.May(ctx, access.SettingsManage, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return err
	}
	if !ok {
		return ErrOverride
	}
	return nil
}

// authorize asks the Authorizer whether p may call procedure in scope s.
func (i *Interceptor) authorize(ctx context.Context, p Principal, procedure string, s scope.Scope) error {
	ok, reason, err := i.Authz.Check(ctx, p, access.ActionOf(procedure),
		access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return coded(connect.CodeUnavailable, err)
	}
	if !ok {
		return connect.NewError(connect.CodePermissionDenied, errors.New(reason))
	}
	return nil
}

// NamespaceOf is the namespace a request names in one of the two headers, or "".
func NamespaceOf(h http.Header) string {
	return cmp.Or(h.Get(WebNamespaceHeader), h.Get(NamespaceHeader))
}

// scopeOf reads the call's scope from its headers. A principal bound to a tenant may not name another.
func scopeOf(h http.Header, p Principal) (scope.Scope, error) {
	t, ns := h.Get(TenantHeader), NamespaceOf(h)
	if t == "" {
		t = p.Tenant
	}
	s, err := scope.New(t, ns)
	if err != nil {
		return s, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if p.Tenant != "" && s.Tenant != p.Tenant {
		return s, connect.NewError(connect.CodePermissionDenied, errTenant)
	}
	return s, nil
}

// WrapUnary admits and measures a unary call, outgoing calls get the context's scope as headers.
func (i *Interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	handler := next
	if i.Around != nil {
		handler = i.Around(next)
	}
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if req.Spec().IsClient {
			stamp(ctx, req.Header())
			return next(ctx, req)
		}
		start := time.Now()
		SetRoute(ctx, req.Spec().Procedure)
		ctx, err := i.admit(ctx, req.Spec().Procedure, req.Header())
		if err == nil {
			ctx, err = i.enter(ctx, req)
		}
		var resp connect.AnyResponse
		if err == nil {
			resp, err = handler(ctx, req)
		}
		measure(req.Spec().Procedure, start, err)
		return resp, err
	}
}

// enter settles the scope a unary request names and binds it to the context.
func (i *Interceptor) enter(ctx context.Context, req connect.AnyRequest) (context.Context, error) {
	return i.settle(ctx, req.Spec().Procedure, req.Any(), scope.Of(ctx))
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
		SetRoute(ctx, conn.Spec().Procedure)
		ctx, err := i.admit(ctx, conn.Spec().Procedure, conn.RequestHeader())
		if err == nil {
			err = next(ctx, checkedConn{conn, func(msg any) error {
				_, err := i.settle(ctx, conn.Spec().Procedure, msg, scope.Of(ctx))
				return err
			}})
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
	tags := map[string]string{"rpc_service": service, "method": method, "code": code}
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
