// Tests of the RPC wiring: a call over gRPC reaches the handler with the caller's scope, a bad tenant is refused
// and every call is counted.

package rpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"connectrpc.com/connect"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1/llmv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// fakeLLM answers Providers with the scope it was called in.
type fakeLLM struct {
	llmv1connect.UnimplementedLLMServiceHandler
}

// Providers names the caller's scope in a route.
func (fakeLLM) Providers(ctx context.Context, _ *connect.Request[llmv1.ProvidersRequest]) (
	*connect.Response[llmv1.ProvidersResponse], error) {
	s, _ := scope.From(ctx)
	return connect.NewResponse(&llmv1.ProvidersResponse{Routes: map[string]string{"scope": s.Key()}}), nil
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
		return llmv1connect.NewLLMServiceHandler(fakeLLM{}, opts...)
	})
	go func() { _ = srv.ServeListener(ctx, ln) }()
	client := llmv1connect.NewLLMServiceClient(HTTPClient(), "http://"+ln.Addr().String(), ClientOptions()...)
	callCtx := scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
	resp, err := client.Providers(callCtx, connect.NewRequest(&llmv1.ProvidersRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	want := scope.Scope{Tenant: "acme", Namespace: "kb1"}.Key()
	if got := resp.Msg.GetRoutes()["scope"]; got != want {
		t.Fatalf("handler saw scope %q, want %q", got, want)
	}
	_, err = client.Providers(scope.With(ctx, scope.Scope{Tenant: "other", Namespace: "kb1"}),
		connect.NewRequest(&llmv1.ProvidersRequest{}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("another tenant's call: %v", err)
	}
	_, err = client.Spend(callCtx, connect.NewRequest(&llmv1.SpendRequest{}))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnimplemented {
		t.Fatalf("unimplemented call: %v", err)
	}
	if n := mem.Total("argus.rpc.requests", map[string]string{"method": "Providers"}); n != 2 {
		t.Fatalf("counted %v Providers calls, want 2", n)
	}
}
