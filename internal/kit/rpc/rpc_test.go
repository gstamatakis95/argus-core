// Tests of the RPC wiring: a call over gRPC reaches the handler with the caller's scope, a bad tenant is refused
// and every call is counted, settings overrides travel with the call and bad ones are refused.

package rpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	good := settings.WithOverrides(ctx, &settingsv1.Settings{Search: &settingsv1.Search{Recipe: proto.String("bm25")}})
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
