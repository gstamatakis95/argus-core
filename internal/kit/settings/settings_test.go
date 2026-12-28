// Tests of settings layering: fields merge by path, every layer overrides the one below, the sources name each
// field's layer, an LLM-free namespace turns every model step off and the guard refuses those calls.

package settings

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// fixed returns a source that always answers st.
func fixed(st *settingsv1.Settings) Source {
	return func(context.Context, scope.Scope) (*settingsv1.Settings, error) { return st, nil }
}

// TestMergeRecordsPaths merges nested fields, maps and lists and names each field's layer.
func TestMergeRecordsPaths(t *testing.T) {
	dst := &settingsv1.Settings{Llm: &settingsv1.LLM{DisabledSteps: []string{"extract"},
		Models: &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{"merge": {Model: "a"}}}}}
	src := &settingsv1.Settings{Llm: &settingsv1.LLM{DisabledSteps: []string{"verify"},
		Models: &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{"judge": {Model: "b"}}}},
		Search: &settingsv1.Search{Limit: proto.Int32(5)}}
	sources := map[string]string{}
	Merge(dst, src, LayerNamespace, sources)
	if got := dst.GetLlm().GetDisabledSteps(); len(got) != 1 || got[0] != "verify" {
		t.Fatalf("lists are replaced, got %v", got)
	}
	if len(dst.GetLlm().GetModels().GetSteps()) != 2 {
		t.Fatalf("maps merge by key, got %v", dst.GetLlm().GetModels().GetSteps())
	}
	if sources["search.limit"] != LayerNamespace || sources["llm.disabled_steps"] != LayerNamespace {
		t.Fatalf("sources %v", sources)
	}
}

// TestLayersOverrideInOrder checks default < deployment < tenant < namespace < request.
func TestLayersOverrideInOrder(t *testing.T) {
	r := &Resolver{
		Deployment: &settingsv1.Settings{Search: &settingsv1.Search{Recipe: proto.String("deploy")}},
		Tenant:     fixed(&settingsv1.Settings{Search: &settingsv1.Search{Limit: proto.Int32(7)}}),
		Namespace: fixed(&settingsv1.Settings{Search: &settingsv1.Search{Limit: proto.Int32(9),
			MaxHops: proto.Int32(1)}}),
	}
	over := &settingsv1.Settings{Search: &settingsv1.Search{MaxHops: proto.Int32(3)}}
	ctx := WithOverrides(context.Background(), over)
	st, src, err := r.Resolve(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := st.GetSearch()
	if s.GetRecipe() != "deploy" || s.GetLimit() != 9 || s.GetMaxHops() != 3 || s.GetFanOut() != 50 {
		t.Fatalf("effective search %v", s)
	}
	want := map[string]string{"search.recipe": LayerDeployment, "search.limit": LayerNamespace,
		"search.max_hops": LayerRequest, "search.fan_out": LayerDefault}
	for k, v := range want {
		if src[k] != v {
			t.Fatalf("source of %s = %q, want %q", k, src[k], v)
		}
	}
}

// TestResolverCachesUntilForget reads a scope's stored layers once until Forget.
func TestResolverCachesUntilForget(t *testing.T) {
	n := 0
	r := &Resolver{TTL: 1 << 40, Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
		n++
		return nil, nil
	}}
	ctx := context.Background()
	_, _, _ = r.Resolve(ctx, nil)
	_, _, _ = r.Resolve(ctx, nil)
	r.Forget(scope.Default)
	_, _, _ = r.Resolve(ctx, nil)
	if n != 2 {
		t.Fatalf("read the namespace layer %d times, want 2", n)
	}
}

// TestLLMFreeNamespace turns models off for a namespace, checks every step is off and the guard refuses a call.
// a request can turn one step back on only by turning models on.
func TestLLMFreeNamespace(t *testing.T) {
	prev := Current()
	defer Install(prev)
	Install(&Resolver{Namespace: fixed(&settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}})})
	ctx := context.Background()
	st := Effective(ctx)
	if off := StepsOff(ctx, st, Steps()); len(off) != len(Steps()) || len(off) == 0 {
		t.Fatalf("steps off %v of %v", off, Steps())
	}
	call := &llmgateway.Call{Context: &gatewayv1.CallContext{Step: "extract"}}
	if err := (Guard{}).BeforeRequest(ctx, call); !errors.Is(err, ErrLLMOff) {
		t.Fatalf("guard let a call through: %v", err)
	}
	on := WithOverrides(ctx, &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(false),
		DisabledSteps: []string{"*"}, EnabledSteps: []string{"answer"}}})
	if !LLMOn(on, "answer") || LLMOn(on, "extract") {
		t.Fatal("request override did not turn only answer on")
	}
}

// TestScopeModelsFeedLLM checks a namespace's model choice reaches ports/llm and a request still wins.
func TestScopeModelsFeedLLM(t *testing.T) {
	prev := Current()
	defer Install(prev)
	defer llmgateway.SetScopeModels(nil)
	Install(&Resolver{Namespace: fixed(&settingsv1.Settings{Llm: &settingsv1.LLM{Models: &commonv1.Models{
		All: &commonv1.ModelSpec{Effort: "low"}, Steps: map[string]*commonv1.ModelSpec{"curate": {Model: "m-ns"}}}}})})
	InstallLLM(nil)
	ctx := context.Background()
	got := llmgateway.Resolve(ctx, "curate", nil)
	if got.GetModel() != "m-ns" || got.GetEffort() != "low" {
		t.Fatalf("namespace models ignored: %v", got)
	}
	got = llmgateway.Resolve(ctx, "curate", &commonv1.Models{All: &commonv1.ModelSpec{Model: "m-req"}})
	if got.GetModel() != "m-req" {
		t.Fatalf("request model lost: %v", got)
	}
}

// TestValidate refuses unknown steps and values out of range.
func TestValidate(t *testing.T) {
	if err := Validate(Defaults()); err != nil {
		t.Fatalf("defaults are invalid: %v", err)
	}
	bad := &settingsv1.Settings{Llm: &settingsv1.LLM{DisabledSteps: []string{"nope"}},
		Search:  &settingsv1.Search{Reranker: new("x"), MaxHops: proto.Int32(99)},
		Review:  &settingsv1.Review{Mode: new("blocking")},
		Uploads: &settingsv1.Uploads{MaxMb: proto.Int32(0)}}
	err := Validate(bad)
	if err == nil {
		t.Fatal("bad settings passed")
	}
	if n := len(err.(interface{ Unwrap() []error }).Unwrap()); n != 5 {
		t.Fatalf("got %d problems, want 5: %v", n, err)
	}
}

// TestGuardGivesNamespaceBudget hands the namespace's budget to a call that has none of its own.
func TestGuardGivesNamespaceBudget(t *testing.T) {
	prev := Current()
	defer Install(prev)
	Install(&Resolver{Namespace: fixed(&settingsv1.Settings{Llm: &settingsv1.LLM{BudgetUsd: new(2.5)}})})
	call := &llmgateway.Call{}
	if err := (Guard{}).BeforeRequest(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	if call.Context.GetBudgetUsd() != 2.5 {
		t.Fatalf("budget %v, want 2.5", call.Context.GetBudgetUsd())
	}
	own := &llmgateway.Call{Context: &gatewayv1.CallContext{BudgetUsd: 1}}
	_ = (Guard{}).BeforeRequest(context.Background(), own)
	if own.Context.GetBudgetUsd() != 1 {
		t.Fatal("the call's own budget was replaced")
	}
}

// TestUnreadableSettingsTurnModelsOff checks that a namespace whose settings were never read gets no model call, that
// the last settings read stand in while the store fails, and that Forget ends that.
func TestUnreadableSettingsTurnModelsOff(t *testing.T) {
	prev := Current()
	defer Install(prev)
	down := errors.New("the database is away")
	fail := down
	off := &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}}
	stored := off
	r := &Resolver{Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) { return stored, fail }}
	Install(r)
	ctx := WithOverrides(context.Background(), &settingsv1.Settings{Llm: &settingsv1.LLM{
		EnabledSteps: []string{"extract"}}})
	call := func() error {
		return Guard{}.BeforeRequest(ctx, &llmgateway.Call{Context: &gatewayv1.CallContext{Step: "extract"}})
	}
	stored = nil
	if err := call(); !errors.Is(err, ErrLLMOff) || !errors.Is(err, down) || LLMOn(ctx, "extract") {
		t.Errorf("a call went through with unknown settings: %v", err)
	}
	if err := Known(ctx); !errors.Is(err, ErrUnreadable) || !errors.Is(err, down) {
		t.Errorf("unreadable settings look like settings: %v", err)
	}
	fail = nil
	if err := call(); err != nil || !LLMOn(ctx, "extract") {
		t.Errorf("a call was refused with models on: %v", err)
	}
	stored = off
	if err := call(); !errors.Is(err, ErrLLMOff) {
		t.Errorf("a call went through with models off: %v", err)
	}
	if err := Known(ctx); err != nil {
		t.Errorf("models that are off look unreadable: %v", err)
	}
	stored, fail = nil, down
	if _, _, err := r.Resolve(ctx, nil); err != nil || LLMOn(ctx, "extract") {
		t.Errorf("the last settings read do not stand in: %v", err)
	}
	r.Forget(scope.Default)
	if err := call(); !errors.Is(err, down) {
		t.Errorf("forgotten settings are still used: %v", err)
	}
}

// TestValidateRefusesNaN refuses numbers that are none.
func TestValidateRefusesNaN(t *testing.T) {
	nan := new(math.NaN())
	for name, st := range map[string]*settingsv1.Settings{
		"search.vector_weight":    {Search: &settingsv1.Search{VectorWeight: nan}},
		"review.commit_threshold": {Review: &settingsv1.Review{CommitThreshold: nan}},
		"llm.budget_usd":          {Llm: &settingsv1.LLM{BudgetUsd: nan}},
	} {
		if Validate(st) == nil {
			t.Errorf("%s may be NaN", name)
		}
	}
}

// TestForgetDuringARead does not keep layers that were being read when the scope's settings changed.
func TestForgetDuringARead(t *testing.T) {
	r, reads := &Resolver{TTL: time.Hour}, 0
	r.Namespace = func(_ context.Context, s scope.Scope) (*settingsv1.Settings, error) {
		reads++
		if reads == 1 {
			r.Forget(s)
		}
		return &settingsv1.Settings{Search: &settingsv1.Search{Limit: new(int32(reads))}}, nil
	}
	for want := int32(1); want <= 2; want++ {
		got, _, err := r.Resolve(context.Background(), nil)
		if err != nil || got.GetSearch().GetLimit() != want {
			t.Fatalf("read %d gave %v %v", want, got.GetSearch(), err)
		}
	}
}

// TestNoModelMeansOff checks that a step no model is set up for is off, whatever the settings say.
func TestNoModelMeansOff(t *testing.T) {
	defer llmgateway.SetScopeModels(nil)
	defer InstallLLM(nil)
	InstallLLM(func(_ context.Context, step string) bool { return step == "answer" })
	ctx := context.Background()
	if WhyOff(ctx, "answer") != "" || !strings.Contains(WhyOff(ctx, "extract"), "No model") {
		t.Errorf("why: %q %q", WhyOff(ctx, "answer"), WhyOff(ctx, "extract"))
	}
	off := WithOverrides(ctx, &settingsv1.Settings{Llm: &settingsv1.LLM{Off: proto.Bool(true)}})
	if !strings.Contains(WhyOff(off, "answer"), "turned off") {
		t.Errorf("turned off: %q", WhyOff(off, "answer"))
	}
	if !LLMOn(ctx, "answer") || LLMOn(ctx, "extract") {
		t.Fatal("only the step a model is set up for should be on")
	}
	if off := StepsOff(ctx, Effective(ctx), []string{"answer", "extract"}); len(off) != 1 || off[0] != "extract" {
		t.Fatalf("steps off: %v", off)
	}
}
