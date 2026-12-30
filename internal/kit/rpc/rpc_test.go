// Tests of the scope a request message names: another tenant's is refused, another namespace is asked about, empty
// parts are filled, streams are checked per message, and no request can hide a scope from the check.

package rpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/structpb"

	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// oneNamespace lets callers into the namespace kb1 only.
type oneNamespace struct{}

// Check refuses every namespace but kb1.
func (oneNamespace) Check(_ context.Context, _ access.Principal, _ string, r access.Resource) (bool, string, error) {
	return r.Namespace == "kb1", "not your namespace", nil
}

// echo answers with the scope the message and the context name.
type echo struct {
	knowledgev1connect.UnimplementedKnowledgeServiceHandler
	llmgatewayv1connect.UnimplementedLLMGatewayServiceHandler
}

// GetEntity names the scopes in the error it returns.
func (echo) GetEntity(ctx context.Context, r *connect.Request[knowledgev1.GetEntityRequest]) (
	*connect.Response[structpb.Struct], error) {
	s, _ := scope.From(ctx)
	m := r.Msg.GetScope()
	return nil, connect.NewError(connect.CodeAborted, errorText(s.Key()+"|"+m.GetTenant()+"/"+m.GetNamespace()))
}

// Watch ends at once.
func (echo) Watch(context.Context, *connect.Request[knowledgev1.WatchRequest],
	*connect.ServerStream[knowledgev1.FactEvent]) error {
	return nil
}

// Generate ends at once.
func (echo) Generate(context.Context, *connect.Request[gatewayv1.GenerateRequest]) (
	*connect.Response[gatewayv1.GenerateResponse], error) {
	return connect.NewResponse(&gatewayv1.GenerateResponse{}), nil
}

// errorText is an error of a fixed text.
type errorText string

// Error is the text.
func (e errorText) Error() string { return string(e) }

// serveEcho serves echo to callers of tenant acme, who may use kb1 only, and returns its address.
func serveEcho(ctx context.Context, t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(tenantBound{})
	srv.Authorize(oneNamespace{})
	srv.Mount(func(o ...connect.HandlerOption) (string, http.Handler) {
		return knowledgev1connect.NewKnowledgeServiceHandler(echo{}, o...)
	}, func(o ...connect.HandlerOption) (string, http.Handler) {
		return llmgatewayv1connect.NewLLMGatewayServiceHandler(echo{}, o...)
	})
	go func() { _ = srv.ServeListener(ctx, ln) }()
	return "http://" + ln.Addr().String()
}

// TestMessageScopeIsChecked calls with scopes in the message that differ from the headers'.
func TestMessageScopeIsChecked(t *testing.T) {
	ctx := t.Context()
	addr := serveEcho(ctx, t)
	kc := knowledgev1connect.NewKnowledgeServiceClient(HTTPClient(), addr, ClientOptions()...)
	lc := llmgatewayv1connect.NewLLMGatewayServiceClient(HTTPClient(), addr, ClientOptions()...)
	callCtx := scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
	for _, c := range []struct {
		name string
		sc   *commonv1.Scope
		want connect.Code
	}{
		{"none", nil, connect.CodeAborted},
		{"same", &commonv1.Scope{Tenant: "acme", Namespace: "kb1"}, connect.CodeAborted},
		{"tenant left out", &commonv1.Scope{Namespace: "kb1"}, connect.CodeAborted},
		{"another tenant", &commonv1.Scope{Tenant: "other", Namespace: "kb1"}, connect.CodePermissionDenied},
		{"another namespace", &commonv1.Scope{Tenant: "acme", Namespace: "kb2"}, connect.CodePermissionDenied},
		{"another namespace alone", &commonv1.Scope{Namespace: "kb2"}, connect.CodePermissionDenied},
		{"unusable", &commonv1.Scope{Namespace: "no/slash"}, connect.CodeInvalidArgument},
	} {
		_, err := kc.GetEntity(callCtx, connect.NewRequest(&knowledgev1.GetEntityRequest{Scope: c.sc}))
		if connect.CodeOf(err) != c.want {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.name == "tenant left out" && !strings.Contains(err.Error(), "|acme/kb1") {
			t.Errorf("the message was not filled: %v", err)
		}
	}
	other := &commonv1.Scope{Tenant: "other", Namespace: "kb1"}
	st, err := kc.Watch(callCtx, connect.NewRequest(&knowledgev1.WatchRequest{Scope: other}))
	if err == nil {
		for st.Receive() {
			t.Error("a stream of another tenant answered")
		}
		err = st.Err()
	}
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("stream of another tenant: %v", err)
	}
	_, err = lc.Generate(callCtx, connect.NewRequest(
		&gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Scope: other}}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("call context of another tenant: %v", err)
	}
}

// deepScopes lists the paths at which a message can carry a scope the check does not reach: too deep, or repeated.
func deepScopes(d protoreflect.MessageDescriptor, depth int, path string,
	seen map[protoreflect.FullName]bool) []string {
	name := (&commonv1.Scope{}).ProtoReflect().Descriptor().FullName()
	if seen[d.FullName()] {
		return nil
	}
	seen[d.FullName()] = true
	defer delete(seen, d.FullName())
	var out []string
	for i := range d.Fields().Len() {
		f := d.Fields().Get(i)
		if f.Message() == nil {
			continue
		}
		at := path + "." + string(f.Name())
		next := depth - 1
		if f.IsList() || f.IsMap() {
			next = 0
		}
		if f.Message().FullName() == name && (depth < 1 || f.IsList() || f.IsMap()) {
			out = append(out, at)
		}
		out = append(out, deepScopes(f.Message(), next, at, seen)...)
	}
	return out
}

// TestEveryRequestScopeIsReached walks the request of every procedure.
func TestEveryRequestScopeIsReached(t *testing.T) {
	n := 0
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			ms := f.Services().Get(i).Methods()
			for j := range ms.Len() {
				n++
				in := ms.Get(j).Input()
				for _, p := range deepScopes(in, scopeDepth, string(in.Name()), map[protoreflect.FullName]bool{}) {
					t.Errorf("%s: the scope at %s is not checked", ms.Get(j).FullName(), p)
				}
			}
		}
		return true
	})
	if n < 60 {
		t.Fatalf("only %d procedures were walked", n)
	}
}

// Tests of the RPC wiring: a call over gRPC reaches the handler with the caller's scope, a bad tenant is refused
// and every call is counted, settings overrides travel with the call and bad ones are refused.

// fakeLLM answers Providers with the scope it was called in.
type fakeLLM struct {
	llmgatewayv1connect.UnimplementedLLMGatewayServiceHandler
}

// Providers names the caller's scope and search recipe override in routes.
func (fakeLLM) Providers(ctx context.Context, _ *connect.Request[gatewayv1.ProvidersRequest]) (
	*connect.Response[gatewayv1.ProvidersResponse], error) {
	s, _ := scope.From(ctx)
	recipe := settings.OverridesOf(ctx).GetSearch().GetRecipe()
	return connect.NewResponse(&gatewayv1.ProvidersResponse{Routes: map[string]string{"scope": s.Key(),
		"recipe": recipe}}), nil
}

// tenantBound is an authenticator whose callers all belong to tenant "acme".
type tenantBound struct{}

// Authenticate returns a principal of tenant acme.
func (tenantBound) Authenticate(context.Context, http.Header) (Principal, error) {
	return Principal{Subject: "svc", Kind: "service", Tenant: "acme"}, nil
}

// TestScopeTravelsOverGRPC serves a domain and calls it the way another domain would.
func TestScopeTravelsOverGRPC(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	ctx := t.Context()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(tenantBound{})
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return llmgatewayv1connect.NewLLMGatewayServiceHandler(fakeLLM{}, opts...)
	})
	go func() { _ = srv.ServeListener(ctx, ln) }()
	client := llmgatewayv1connect.NewLLMGatewayServiceClient(HTTPClient(), "http://"+ln.Addr().String(),
		ClientOptions()...)
	callCtx := scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
	resp, err := client.Providers(callCtx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	want := scope.Scope{Tenant: "acme", Namespace: "kb1"}.Key()
	if got := resp.Msg.GetRoutes()["scope"]; got != want {
		t.Fatalf("handler saw scope %q, want %q", got, want)
	}
	_, err = client.Providers(scope.With(ctx, scope.Scope{Tenant: "other", Namespace: "kb1"}),
		connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("another tenant's call: %v", err)
	}
	_, err = client.Spend(callCtx, connect.NewRequest(&gatewayv1.SpendRequest{}))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnimplemented {
		t.Fatalf("unimplemented call: %v", err)
	}
	if n := mem.Total("argus.rpc.requests", map[string]string{"method": "Providers"}); n != 2 {
		t.Fatalf("counted %v Providers calls, want 2", n)
	}
	checkOverrides(callCtx, t, client)
}

// checkOverrides sends settings overrides with a call: good ones reach the handler, bad ones are refused.
func checkOverrides(ctx context.Context, t *testing.T, client llmgatewayv1connect.LLMGatewayServiceClient) {
	t.Helper()
	good := settings.WithOverrides(ctx, &settingsv1.Settings{Search: &settingsv1.Search{Recipe: new("bm25")}})
	resp, err := client.Providers(good, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Msg.GetRoutes()["recipe"]; got != "bm25" {
		t.Fatalf("handler saw recipe %q, want bm25", got)
	}
	bad := settings.WithOverrides(ctx, &settingsv1.Settings{Search: &settingsv1.Search{VectorWeight: proto.Float64(2)}})
	_, err = client.Providers(bad, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad overrides: %v", err)
	}
}

// denyWrites refuses every action named "llm.write" and records what it was asked.
type denyWrites struct{ seen []string }

// Check refuses llm.write.
func (d *denyWrites) Check(_ context.Context, _ access.Principal, action string, r access.Resource) (bool,
	string, error) {
	d.seen = append(d.seen, action+"@"+r.Tenant+"/"+r.Namespace)
	return action != "llm.write", "writes are not allowed", nil
}

// TestAuthorizerSeesActionAndResource checks the interceptor asks the authorizer with the registered action.
func TestAuthorizerSeesActionAndResource(t *testing.T) {
	ctx := t.Context()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	authz := &denyWrites{}
	srv := NewServer(tenantBound{})
	srv.Authorize(authz)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return llmgatewayv1connect.NewLLMGatewayServiceHandler(fakeLLM{}, opts...)
	})
	go func() { _ = srv.ServeListener(ctx, ln) }()
	access.Register(map[string]string{llmgatewayv1connect.LLMGatewayServiceSpendProcedure: "llm.write"})
	client := llmgatewayv1connect.NewLLMGatewayServiceClient(HTTPClient(), "http://"+ln.Addr().String(),
		ClientOptions()...)
	callCtx := scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
	if _, err := client.Providers(callCtx, connect.NewRequest(&gatewayv1.ProvidersRequest{})); err != nil {
		t.Fatal(err)
	}
	_, err = client.Spend(callCtx, connect.NewRequest(&gatewayv1.SpendRequest{}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("refused action: %v", err)
	}
	want := llmgatewayv1connect.LLMGatewayServiceProvidersProcedure + "@acme/kb1"
	if len(authz.seen) != 2 || authz.seen[0] != want {
		t.Fatalf("authorizer saw %v", authz.seen)
	}
}

// TestUnforeseenErrorsAreHidden checks what a caller reads of an error: a refusal as it is, a call that ended early by
// its code, and nothing of an error that nobody foresaw.
func TestUnforeseenErrorsAreHidden(t *testing.T) {
	for _, c := range []struct {
		err  error
		code connect.Code
		says string
	}{
		{errorText("failed to connect to user=argus"), connect.CodeInternal, errHidden.Error()},
		{fault.Invalid("no such day"), connect.CodeInvalidArgument, "no such day"},
		{fmt.Errorf("read rows: %w", context.Canceled), connect.CodeCanceled, context.Canceled.Error()},
	} {
		if got := new(connect.Error); !errors.As(told(t.Context(), "/a/B", c.err), &got) || got.Code() != c.code ||
			got.Message() != c.says {
			t.Errorf("%v is told as %v", c.err, got)
		}
	}
}

// TestMisspelledFieldsAreNamed sends JSON with fields that the message lacks, to a plain call and to one that streams,
// and expects a refusal that names the field and the right one.
func TestMisspelledFieldsAreNamed(t *testing.T) {
	url := serveEcho(t.Context(), t) + "/argus.knowledge.v1.KnowledgeService/"
	for _, c := range []struct{ method, kind, body, says string }{
		{"GetEntity", "application/json", `{"idd": "e"}`, `GetEntityRequest has no field "idd"`},
		{"GetEntity", "application/json;charset=UTF-8", `{"txAt": "x"}`, `It has scope, id`},
		{"GetEntity", "application/json", `{"scope": {"tennant": "acme"}}`,
			`a part of GetEntityRequest has no field "tennant"`},
		{"Watch", "application/connect+json", "\x00\x00\x00\x00\x0a" + `{"nope":1}`,
			`WatchRequest has no field "nope"`},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, url+c.method, strings.NewReader(c.body))
		req.Header.Set("content-type", c.kind)
		req.Header.Set(NamespaceHeader, "kb1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		said := strings.ReplaceAll(string(b), `\"`, `"`)
		if !strings.Contains(said, c.says) || !strings.Contains(said, "invalid_argument") {
			t.Errorf("%s with %s: %d %s", c.method, c.body, res.StatusCode, b)
		}
	}
}
