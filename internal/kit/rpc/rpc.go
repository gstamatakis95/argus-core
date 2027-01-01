// Package rpc wires domains together over ConnectRPC. One handler serves gRPC, gRPC-Web and Connect JSON, so
// domains talk gRPC to each other and the browser can call the same services. Every call goes through one
// interceptor that authenticates the caller, binds the tenant and namespace to the context and records
// argus.rpc.* metrics. In one process a domain calls another through its handler directly: a generated Connect
// handler interface has the same methods as its client.
package rpc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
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
	ctx = scope.With(access.WithAuthorizer(access.WithPrincipal(ctx, p), i.Authz), s)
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
	if errors.Is(err, ErrOverride) || errors.Is(err, ErrModel) {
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
	if o == nil || settings.Harmless(ctx, o) {
		return nil
	}
	return mayManage(ctx, ErrOverride)
}

// ErrModel refuses a model that is not on offer to somebody who does not manage the settings.
var ErrModel = errors.New("this model is not one of those to choose from here, naming another one takes the right to " +
	"manage settings")

// mayName asks whether the caller may name the models that a message carries.
func mayName(ctx context.Context, m protoreflect.Message) error {
	for _, models := range partsIn[*commonv1.Models](m, scopeDepth) {
		if !settings.OnOffer(ctx, models) {
			return mayManage(ctx, ErrModel)
		}
	}
	return nil
}

// mayManage returns no when the caller has no right to manage the settings of the context's scope.
func mayManage(ctx context.Context, no error) error {
	s := scope.Of(ctx)
	ok, _, err := access.May(ctx, access.SettingsManage, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return err
	}
	if !ok {
		return no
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
			ctx, models := llmgateway.Noting(ctx)
			if resp, err = handler(ctx, req); err == nil {
				tellModels(resp.Header(), models())
			}
		}
		err = told(ctx, req.Spec().Procedure, err)
		measure(ctx, req.Spec().Procedure, start, err)
		return resp, err
	}
}

// ModelsHeader names the models that took part in an answer, each as step=model, with commas between them.
const ModelsHeader = "x-argus-models"

// tellModels says on an answer which model took each step.
func tellModels(h http.Header, models map[string]string) {
	var out []string
	for _, step := range slices.Sorted(maps.Keys(models)) {
		out = append(out, url.QueryEscape(step)+"="+url.QueryEscape(models[step]))
	}
	if len(out) > 0 {
		h.Set(ModelsHeader, strings.Join(out, ","))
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
		err = told(ctx, conn.Spec().Procedure, err)
		measure(ctx, conn.Spec().Procedure, start, err)
		return err
	}
}

// stamp copies the context's scope, settings overrides and trace onto an outgoing call.
func stamp(ctx context.Context, h http.Header) {
	telemetry.Inject(ctx, h)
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
func measure(ctx context.Context, procedure string, start time.Time, err error) {
	service, method := split(procedure)
	code := "ok"
	if err != nil {
		code = connect.CodeOf(err).String()
	}
	tags := map[string]string{"rpc_service": service, "method": method, "code": code}
	telemetry.Count("argus.rpc.requests", 1, tags)
	telemetry.Histogram(ctx, "argus.rpc.latency", time.Since(start).Seconds(), tags)
}

// split turns "/argus.registry.v1.RegistryService/Get" into service and method.
func split(procedure string) (string, string) {
	parts := strings.Split(strings.Trim(procedure, "/"), "/")
	if len(parts) != 2 {
		return procedure, ""
	}
	return parts[0], parts[1]
}

// What the handlers of the domains share: the scope and the author a message names, the answer of a call, and the code
// of a refusal.

// ScopeOf is the scope a message names, and the context's for the parts it leaves out. The interceptor has checked
// both for a call from outside. A call in the process may not leave the caller's tenant either.
func ScopeOf(ctx context.Context, m *commonv1.Scope) (scope.Scope, error) {
	cur := scope.Of(ctx)
	sc, err := scope.New(cmp.Or(m.GetTenant(), cur.Tenant), cmp.Or(m.GetNamespace(), cur.Namespace))
	if err != nil {
		return sc, fault.As(fault.ErrInvalid, err)
	}
	if p, ok := PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != sc.Tenant {
		return sc, fault.As(fault.ErrForbidden, errTenant)
	}
	return sc, nil
}

// By is who a message names, else the caller.
func By(ctx context.Context, a *commonv1.Author) *commonv1.Author {
	if a.GetId() != "" {
		return a
	}
	p, _ := PrincipalOf(ctx)
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if access.ByAgent(ctx) {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: p.Subject}
}

// codes are the codes of the kinds of refusals.
var codes = map[error]connect.Code{fault.ErrNotFound: connect.CodeNotFound,
	fault.ErrInvalid: connect.CodeInvalidArgument, fault.ErrForbidden: connect.CodePermissionDenied,
	fault.ErrConflict: connect.CodeFailedPrecondition, fault.ErrTooLarge: connect.CodeResourceExhausted,
	fault.ErrUnavailable: connect.CodeUnavailable, fault.ErrTimeout: connect.CodeDeadlineExceeded}

// errHidden is all that a caller reads of an error nobody foresaw. The log has the error.
var errHidden = errors.New("something went wrong on the server")

// told is the error that a caller reads: a refusal with its code, and nothing of an error that nobody foresaw, which
// may quote the database.
func told(ctx context.Context, procedure string, err error) error {
	if errors.Is(err, fault.ErrUnavailable) || errors.Is(err, fault.ErrTimeout) {
		slog.WarnContext(ctx, "a call got no answer", "call", procedure, "err", err)
	}
	err = Coded(err)
	if _, ok := errors.AsType[*connect.Error](err); ok || err == nil {
		return err
	}
	for cause, code := range map[error]connect.Code{context.Canceled: connect.CodeCanceled,
		context.DeadlineExceeded: connect.CodeDeadlineExceeded} {
		if errors.Is(err, cause) {
			return connect.NewError(code, cause)
		}
	}
	slog.ErrorContext(ctx, "a call failed", "call", procedure, "err", err)
	return connect.NewError(connect.CodeInternal, errHidden)
}

// Coded gives a refusal the code of its kind. The interceptor does it for every call, so that no handler has to.
func Coded(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*connect.Error](err); ok {
		return err
	}
	if code, ok := codes[fault.KindOf(err)]; ok {
		if says := fault.Says(err); says != err.Error() {
			err = errors.New(says)
		}
		return connect.NewError(code, err)
	}
	return err
}

// CodeOf is the code that an error of a handler gets.
func CodeOf(err error) connect.Code { return connect.CodeOf(Coded(err)) }

// The author a request message names. Whoever proved who they are writes under their own name: a message that says
// somebody else, or nobody, gets the caller's. An agent with an account of its own is an agent, whatever it says.

// The fields of a request that say who acts.
const (
	authorField   = "author"
	reviewerField = "reviewer"
	memberField   = "member"
)

// signed writes the name of a caller who proved who they are over every author a message names.
func signed(p Principal, msg any) {
	m, ok := msg.(proto.Message)
	if !ok || !p.IsPerson() || p.Subject == "" {
		return
	}
	r := m.ProtoReflect()
	fields := r.Descriptor().Fields()
	if f := fields.ByName(authorField); f != nil && authorOf(f) && !r.Has(f) {
		r.Set(f, protoreflect.ValueOfMessage((&commonv1.Author{Kind: kindOf(p)}).ProtoReflect()))
	}
	ActFor(m, p.Subject, true)
	rename(r, p)
}

// ActFor writes a name into the reviewer of a message, when it has one. One that names somebody already keeps them,
// unless the name is sure.
func ActFor(m proto.Message, name string, sure bool) {
	fill(m, reviewerField, name, sure)
}

// Authored writes the caller, by the name they go by, into the author of a message that has none.
func Authored(ctx context.Context, m proto.Message, name string) {
	r := m.ProtoReflect()
	if f := r.Descriptor().Fields().ByName(authorField); f != nil && authorOf(f) && !r.Has(f) {
		by := By(ctx, nil)
		by.Id = name
		r.Set(f, protoreflect.ValueOfMessage(by.ProtoReflect()))
	}
}

// ActAs writes a name into the member of a message, which is whose things a call is about, unless it names somebody.
// Whether the caller may act for them is for the handler to say.
func ActAs(m proto.Message, name string) {
	fill(m, memberField, name, false)
}

// fill writes a text into a field of a message that has one. What it holds already stays, unless the text is sure.
func fill(m proto.Message, field protoreflect.Name, text string, sure bool) {
	r := m.ProtoReflect()
	f := r.Descriptor().Fields().ByName(field)
	if f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() && (sure || !r.Has(f)) {
		r.Set(f, protoreflect.ValueOfString(text))
	}
}

// nameKey is where the name of the caller is kept in a context.
type nameKey struct{}

// Named keeps the name that the caller of a change goes by, for what has no author in its message.
func Named(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, nameKey{}, name)
}

// NameOf is the name that the caller of a change goes by, empty outside of one.
func NameOf(ctx context.Context) string {
	name, _ := ctx.Value(nameKey{}).(string)
	return name
}

// kindOf is the kind of author that a caller is.
func kindOf(p Principal) commonv1.AuthorKind {
	if p.Kind == access.Agent {
		return commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return commonv1.AuthorKind_AUTHOR_KIND_HUMAN
}

// authorOf tells whether a field is one author.
func authorOf(f protoreflect.FieldDescriptor) bool {
	return f.Message() != nil && !f.IsList() && !f.IsMap() &&
		f.Message().FullName() == (&commonv1.Author{}).ProtoReflect().Descriptor().FullName()
}

// rename puts the caller in the place of every author in a message, however deep they are. A person may say that an
// agent of theirs did it, an agent never that a person did.
func rename(m protoreflect.Message, p Principal) {
	if a, ok := m.Interface().(*commonv1.Author); ok {
		a.Id = p.Subject
		if p.Kind == access.Agent {
			a.Kind = kindOf(p)
		}
		return
	}
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case f.Message() == nil:
		case f.IsList():
			for i := range v.List().Len() {
				rename(v.List().Get(i).Message(), p)
			}
		case f.IsMap():
			if f.MapValue().Message() == nil {
				return true
			}
			v.Map().Range(func(_ protoreflect.MapKey, x protoreflect.Value) bool {
				rename(x.Message(), p)
				return true
			})
		default:
			rename(v.Message(), p)
		}
		return true
	})
}

// The JSON that calls speak. A field has the name it has in proto/, and one with the value zero is written too, so a
// reader need not know which are left out. Both names of a field are read. Also how a domain's own values become
// messages.

// writing is how a message is written.
var writing = protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}

// codec is the JSON of the handlers, under one of the names that a content type gives it.
type codec string

// speaksJSON makes a handler speak the JSON of this file.
func speaksJSON() connect.HandlerOption {
	return connect.WithHandlerOptions(connect.WithCodec(codec("json")), connect.WithCodec(codec("json; charset=utf-8")))
}

// Name is the name in the content type.
func (c codec) Name() string { return string(c) }

// Marshal writes a message.
func (codec) Marshal(v any) ([]byte, error) {
	m, ok := v.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("%T is no message", v)
	}
	return writing.Marshal(m)
}

// Unmarshal reads a message. One with a field that the contract lacks is refused, so a name spelled wrong is not lost.
func (codec) Unmarshal(b []byte, v any) error {
	m, ok := v.(proto.Message)
	if !ok {
		return fmt.Errorf("%T is no message", v)
	}
	return Read(b, m)
}

// Read reads a message from JSON, and refuses a field that the contract lacks.
func Read(b []byte, m proto.Message) error {
	return misspelled(m, b, protojson.Unmarshal(b, m))
}

// noField finds the name in the error about a field that a message lacks.
var noField = regexp.MustCompile(`\((line [0-9:]+)\): unknown field "([^"]+)"`)

// misspelled names a field that a message lacks, and says which one may be meant or which there are. Other errors stay.
func misspelled(m proto.Message, raw []byte, err error) error {
	if err == nil {
		return nil
	}
	found := noField.FindStringSubmatch(err.Error())
	if found == nil {
		return err
	}
	of, own := m.ProtoReflect().Descriptor(), map[string]json.RawMessage{}
	if _ = json.Unmarshal(raw, &own); own[found[2]] == nil {
		return fmt.Errorf("a part of %s has no field %q (%s)", of.Name(), found[2], found[1])
	}
	names := []string{}
	for i := range of.Fields().Len() {
		names = append(names, string(of.Fields().Get(i).Name()))
	}
	return fmt.Errorf("%s has no field %q. %s", of.Name(), found[2], cmp.Or(
		textutil.Meant(found[2], textutil.Names(names)), "It has "+strings.Join(names, ", ")+"."))
}

// As is the answer of a call: a value of the domain as a message. An error goes through as it is.
func As[M any, P interface {
	*M
	proto.Message
}](v any, err error) (*M, error) {
	if err != nil {
		return nil, err
	}
	return Message[M, P](v)
}

// Message is a value of the domain in the fields of a message, which have the names of its JSON. A value with a field
// that the message lacks is a mistake in the contract.
func Message[M any, P interface {
	*M
	proto.Message
}](v any) (*M, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := new(M)
	if err := protojson.Unmarshal(b, P(out)); err != nil {
		return nil, fmt.Errorf("the answer does not fit %T: %w", out, err)
	}
	return out, nil
}

// The scope a request message names. A message may carry its own scope beside the headers' (a caller that works in
// many namespaces sets it per call), so it is checked like the headers': it must be of the caller's tenant, and the
// authorizer is asked about it. The checked scope is written back, so that a handler reading the message and one
// reading the context see the same.

// scopeDepth is how deep a request may carry a scope: in itself, or in its call context. A test walks every request.
const scopeDepth = 2

// partsIn finds the messages of one kind that a message carries in its singular fields.
func partsIn[M proto.Message](m protoreflect.Message, depth int) []M {
	var out []M
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Message() == nil || f.IsList() || f.IsMap() {
			return true
		}
		if s, ok := v.Message().Interface().(M); ok {
			out = append(out, s)
		} else if depth > 1 {
			out = append(out, partsIn[M](v.Message(), depth-1)...)
		}
		return true
	})
	return out
}

// settle checks every scope a message names, puts the caller's name on what they write, and binds the one the call
// works in to the context: the message's, else cur. Parts the message leaves empty are cur's.
func (i *Interceptor) settle(ctx context.Context, procedure string, msg any, cur scope.Scope) (context.Context,
	error) {
	m, ok := msg.(proto.Message)
	if !ok {
		return scope.With(ctx, cur), nil
	}
	p, _ := PrincipalOf(ctx)
	signed(p, msg)
	out := cur
	for _, s := range partsIn[*commonv1.Scope](m.ProtoReflect(), scopeDepth) {
		if s.GetTenant() == "" {
			s.Tenant = cur.Tenant
		}
		if s.GetNamespace() == "" {
			s.Namespace = cur.Namespace
		}
		want, err := scope.New(s.GetTenant(), s.GetNamespace())
		if err != nil {
			return ctx, connect.NewError(connect.CodeInvalidArgument, err)
		}
		if p.Tenant != "" && want.Tenant != p.Tenant {
			return ctx, connect.NewError(connect.CodePermissionDenied, errTenant)
		}
		if want != cur {
			if err := i.authorize(ctx, p, procedure, want); err != nil {
				return ctx, err
			}
			if err := mayOverride(scope.With(ctx, want), settings.OverridesOf(ctx)); err != nil {
				return ctx, connect.NewError(overrideCode(err), err)
			}
		}
		out = want
	}
	ctx = scope.With(ctx, out)
	if err := mayName(ctx, m.ProtoReflect()); err != nil {
		return ctx, connect.NewError(overrideCode(err), err)
	}
	if i.Entered == nil {
		return ctx, nil
	}
	return i.Entered(ctx, procedure)
}

// checkedConn checks the scope of every message a streaming handler receives.
type checkedConn struct {
	connect.StreamingHandlerConn
	check func(msg any) error
}

// Receive reads a message and checks its scope.
func (c checkedConn) Receive(msg any) error {
	if err := c.StreamingHandlerConn.Receive(msg); err != nil {
		return err
	}
	return c.check(msg)
}

// The route of a request, told by the inner mux that matched it to the outer middleware that measures and logs it.

// routeKey is the context key of the route slot.
type routeKey struct{}

// WithRoute returns a context with a slot for the matched route, and the slot. A context that has one keeps it.
func WithRoute(ctx context.Context) (context.Context, *string) {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		return ctx, slot
	}
	slot := new(string)
	return context.WithValue(ctx, routeKey{}, slot), slot
}

// SetRoute fills the context's slot, when it has one.
func SetRoute(ctx context.Context, route string) {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		*slot = route
	}
}

// RouteOf reads the context's slot. It is empty until a route matched.
func RouteOf(ctx context.Context) string {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		return *slot
	}
	return ""
}

// The process side: one HTTP server, speaking HTTP/1.1 and cleartext HTTP/2, that mounts every domain's handler,
// a health check and anything else (files, the static UI) on one mux.

// Mount serves one path with the options that every call shares.
type Mount func(opts ...connect.HandlerOption) (string, http.Handler)

// The table of calls. A domain lists what it serves, one line for each procedure: the right that it takes and the
// function that answers. In, Signed and On fit a function of the domain to a call.

// Call serves a procedure that takes one message and gives one.
func Call[Q, A any](procedure, right string, do func(context.Context, *Q) (*A, error)) Mount {
	return serve(procedure, right, func(opts ...connect.HandlerOption) http.Handler {
		return connect.NewUnaryHandler(procedure, func(ctx context.Context, r *connect.Request[Q]) (
			*connect.Response[A], error) {
			out, err := do(ctx, r.Msg)
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}, opts...)
	})
}

// Stream serves a procedure that takes one message and sends many.
func Stream[Q, A any](procedure, right string,
	do func(context.Context, *Q, *connect.ServerStream[A]) error) Mount {
	return serve(procedure, right, func(opts ...connect.HandlerOption) http.Handler {
		return connect.NewServerStreamHandler(procedure, func(ctx context.Context, r *connect.Request[Q],
			st *connect.ServerStream[A]) error {
			return do(ctx, r.Msg, st)
		}, opts...)
	})
}

// Upload serves a procedure that receives many messages and gives one.
func Upload[Q, A any](procedure, right string,
	do func(context.Context, *connect.ClientStream[Q]) (*A, error)) Mount {
	return serve(procedure, right, func(opts ...connect.HandlerOption) http.Handler {
		return connect.NewClientStreamHandler(procedure, func(ctx context.Context, st *connect.ClientStream[Q]) (
			*connect.Response[A], error) {
			out, err := do(ctx, st)
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}, opts...)
	})
}

// serve registers the right that a procedure takes and mounts its handler.
func serve(procedure, right string, handler func(...connect.HandlerOption) http.Handler) Mount {
	access.Register(map[string]string{procedure: right})
	return func(opts ...connect.HandlerOption) (string, http.Handler) { return procedure, handler(opts...) }
}

// Scoped is a message that names the scope it is for.
type Scoped interface {
	GetScope() *commonv1.Scope
}

// In calls a function of a domain in the scope that the message names.
func In[M Scoped, A any](do func(context.Context, scope.Scope, M) (A, error)) func(context.Context, M) (A, error) {
	return func(ctx context.Context, m M) (out A, err error) {
		sc, err := ScopeOf(ctx, m.GetScope())
		if err != nil {
			return out, err
		}
		return do(scope.With(ctx, sc), sc, m)
	}
}

// Signed is In for a function that also asks who does it.
func Signed[M interface {
	Scoped
	GetAuthor() *commonv1.Author
}, A any](do func(context.Context, scope.Scope, M, *commonv1.Author) (A, error)) func(context.Context, M) (A, error) {
	return In(func(ctx context.Context, sc scope.Scope, m M) (A, error) {
		return do(ctx, sc, m, By(ctx, m.GetAuthor()))
	})
}

// Open opens a domain in the scope that a message names.
func Open[T any](ctx context.Context, m Scoped, open func(context.Context, scope.Scope) (T, error)) (out T, err error) {
	sc, err := ScopeOf(ctx, m.GetScope())
	if err != nil {
		return out, err
	}
	return open(ctx, sc)
}

// On opens a domain in the scope that the message names and calls a function of it.
func On[T any, M Scoped, A any](open func(context.Context, scope.Scope) (T, error),
	do func(T, context.Context, M) (A, error)) func(context.Context, M) (A, error) {
	return In(func(ctx context.Context, sc scope.Scope, m M) (out A, err error) {
		on, err := open(ctx, sc)
		if err != nil {
			return out, err
		}
		return do(on, ctx, m)
	})
}

// Into carries a value of the domain over into the message that answers a call, by the names of its JSON.
func Into[A, M any, P interface {
	*A
	proto.Message
}](do func(context.Context, M) (any, error)) func(context.Context, M) (*A, error) {
	return func(ctx context.Context, m M) (*A, error) { return As[A, P](do(ctx, m)) }
}

// With gives calls one more option, after those that all calls share.
func With(o connect.HandlerOption, calls ...Mount) []Mount {
	out := make([]Mount, len(calls))
	for i, m := range calls {
		out[i] = func(opts ...connect.HandlerOption) (string, http.Handler) { return m(append(opts, o)...) }
	}
	return out
}

// Server serves every mounted domain on one address.
type Server struct {
	Mux         *http.ServeMux
	Interceptor *Interceptor
}

// NewServer builds a server whose calls are checked by auth (Local when nil).
func NewServer(auth Authenticator) *Server {
	s := &Server{Mux: http.NewServeMux(), Interceptor: newInterceptor(auth)}
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	return s
}

// Authorize makes every call ask a before its handler runs (core allows all calls until this is set).
func (s *Server) Authorize(a access.Authorizer) {
	s.Interceptor.Authz = a
}

// MaxMessage is the largest message a call may send, 32 MB. A handler that takes whole files sets its own limit over
// it, with connect.WithReadMaxBytes after the options it is given.
const MaxMessage = 32 << 20

// Mount adds domain handlers to the mux.
func (s *Server) Mount(mounts ...Mount) {
	for _, m := range mounts {
		path, h := m(connect.WithInterceptors(s.Interceptor), connect.WithReadMaxBytes(MaxMessage),
			connect.WithRecover(broken), speaksJSON())
		s.Mux.Handle(path, h)
	}
}

// broken answers a call whose handler panicked. What went wrong is in the log, not in the answer.
func broken(ctx context.Context, spec connect.Spec, _ http.Header, what any) error {
	slog.ErrorContext(ctx, "a call panicked", "call", spec.Procedure, "panic", what, "stack", string(debug.Stack()))
	return connect.NewError(connect.CodeInternal, errors.New("something went wrong here, see the log of the server"))
}

// Drain is how long open requests may take to end once a server stops.
const Drain = 8 * time.Second

// Serve listens on addr until ctx ends, then waits up to Drain for open requests.
func (s *Server) Serve(ctx context.Context, addr string) error {
	return ListenAndServe(ctx, addr, s.Mux)
}

// ServeListener serves on an open listener until ctx ends.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	return serveOn(ctx, ln, s.Mux)
}

// ListenAndServe serves any handler on addr, over HTTP/1.1 and cleartext HTTP/2, until ctx ends.
func ListenAndServe(ctx context.Context, addr string, h http.Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serveOn(ctx, ln, h)
}

// serveOn serves h on ln until ctx ends, then waits up to Drain for open requests.
func serveOn(ctx context.Context, ln net.Listener, h http.Handler) error {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{Handler: h, Protocols: p, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), Drain)
	defer cancel()
	err := srv.Shutdown(shut)
	if e := <-done; !errors.Is(e, http.ErrServerClosed) && err == nil {
		err = e
	}
	return err
}

// HTTPClient returns a client that speaks cleartext HTTP/2 to other argus processes, as gRPC needs. It follows no
// redirect, so that what is asked goes to the address that was given and to no other.
func HTTPClient() *http.Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return telemetry.Client("argus", &http.Client{Transport: &http.Transport{Protocols: p},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

// ClientOptions are the options every domain client is built with: the scope travels as headers and gRPC is used
// on the wire.
func ClientOptions() []connect.ClientOption {
	return []connect.ClientOption{connect.WithGRPC(), connect.WithInterceptors(newInterceptor(nil))}
}
