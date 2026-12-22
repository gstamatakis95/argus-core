// Tests of the scope a request message names: another tenant's is refused, another namespace is asked about, empty
// parts are filled, streams are checked per message, and no request can hide a scope from the check.

package rpc

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/align/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/extraction/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/ingest/v1"
	knowledgev1 "github.com/gstamatakis95/argus-core/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/knowledge/v1/knowledgev1connect"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/registry/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/review/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/search/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	_ "github.com/gstamatakis95/argus-core/gen/go/argus/workbench/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/access"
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
	*connect.Response[knowledgev1.EntityView], error) {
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
