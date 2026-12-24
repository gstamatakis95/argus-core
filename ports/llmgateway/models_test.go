// Tests of model choice: defaults per step, then the deployment, the tenant and the request, field by field.

package llmgateway

import (
	"context"
	"testing"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// TestResolveLayers checks every layer and that an unset field keeps the value below it.
func TestResolveLayers(t *testing.T) {
	if m := Resolve(context.Background(), "judge", nil); m.GetModel() != judge || m.GetEffort() != "high" {
		t.Fatalf("judge default %v", m)
	}
	if m := Resolve(context.Background(), "unknown_step", nil); m.GetModel() != fast || m.GetMaxTokens() != 4000 {
		t.Fatalf("fallback default %v", m)
	}
	t.Setenv("ARGUS_EFFORT_EXTRACT", "high")
	SetScopeModels(func(_ context.Context, s scope.Scope, step string) *commonv1.ModelSpec {
		if s.Tenant == "acme" && step == "extract" {
			return &commonv1.ModelSpec{Model: strong}
		}
		return nil
	})
	defer SetScopeModels(nil)
	ctx := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "default"})
	m := Resolve(ctx, "extract", nil)
	if m.GetModel() != strong || m.GetEffort() != "high" || m.GetMaxTokens() != 16000 {
		t.Fatalf("env + tenant %v", m)
	}
	req := &commonv1.Models{All: &commonv1.ModelSpec{Effort: "low"},
		Steps: map[string]*commonv1.ModelSpec{"extract": {Model: "my-model", Options: map[string]string{"k": "v"}}}}
	m = Resolve(ctx, "extract", req)
	if m.GetModel() != "my-model" || m.GetEffort() != "low" || m.GetOptions()["k"] != "v" {
		t.Fatalf("request overrides %v", m)
	}
	if Defaults["extract"].GetModel() != fast {
		t.Fatal("resolving changed the defaults")
	}
}

// TestLongestAnswerFromEnvironment lets one step write more than its default.
func TestLongestAnswerFromEnvironment(t *testing.T) {
	t.Setenv("ARGUS_MAX_TOKENS_EXTRACT", "64000")
	if m := Resolve(context.Background(), "extract", nil); m.GetMaxTokens() != 64000 || m.GetModel() != fast {
		t.Fatalf("longest answer from the environment %v", m)
	}
}

// TestSpecPicksProviderAndModel checks that a request's spec routes to its provider and reaches it resolved.
func TestSpecPicksProviderAndModel(t *testing.T) {
	a, b := &fake{name: "a"}, &fake{name: "b"}
	s := New(ParseRoutes("generate=a,b"))
	s.Register(a)
	s.Register(b)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer"},
		Model: &commonv1.ModelSpec{Provider: "b", Effort: "high"}}
	got, err := s.Generate(context.Background(), req)
	if err != nil || got.GetProvider() != "b" || a.calls != 0 {
		t.Fatalf("spec did not pick provider b: %v %v", got, err)
	}
	if req.GetModel().GetModel() != fast || req.GetModel().GetEffort() != "high" || req.GetMaxTokens() != 4000 {
		t.Fatalf("resolved spec %v, max tokens %d", req.GetModel(), req.GetMaxTokens())
	}
}
