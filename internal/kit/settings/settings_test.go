// Tests of the algorithm settings: parameters merge by name across the layers, a layer that names an algorithm
// starts afresh, wrong choices are refused, and a context carries choices to the work.

package settings

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// knobs are the parameters of the test algorithms.
type knobs struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

var testStage = algo.NewStage[string, string]("test_stage", "one")

var testReader = algo.NewStage[string, string]("test_reader", "plain")

var testReranker = algo.NewStage[string, string]("reranker", "words")

// init registers two algorithms with the same parameters and one with none, and a stage whose standard
// algorithm has none. The reranker is a stage that search.reranker names, so the settings look for it.
func init() {
	build := func(_ string, _ knobs) (string, error) { return "", nil }
	algo.Register(testStage, "one", "The first.", knobs{}, build)
	algo.Register(testStage, "two", "The second.", knobs{}, build)
	algo.Register(testReranker, "words", "The standard one.", knobs{}, build)
	algo.Register(testReader, "plain", "No parameters.", struct{}{},
		func(string, struct{}) (string, error) { return "", nil })
	algo.Register(testReader, "deep", "Has a depth.", struct {
		Depth int `json:"depth"`
	}{}, func(string, struct {
		Depth int `json:"depth"`
	}) (string, error) {
		return "", nil
	})
	algo.Register(testStage, "bare", "No parameters.", struct{}{},
		func(string, struct{}) (string, error) { return "", nil })
}

// choose is a settings layer that chooses for the test stage.
func choose(t *testing.T, name string, params map[string]any) *settingsv1.Settings {
	t.Helper()
	a := &settingsv1.Algorithm{}
	if name != "" {
		a.Name = new(name)
	}
	if params != nil {
		p, err := structpb.NewStruct(params)
		if err != nil {
			t.Fatal(err)
		}
		a.Params = p
	}
	return &settingsv1.Settings{Algorithms: map[string]*settingsv1.Algorithm{"test_stage": a}}
}

// TestAlgorithmsRefused checks that a typo is refused in stored settings and in the deployment's file.
func TestAlgorithmsRefused(t *testing.T) {
	for _, st := range []*settingsv1.Settings{choose(t, "three", nil), choose(t, "bare", map[string]any{"a": 1}),
		choose(t, "", map[string]any{"c": 1}), {Algorithms: map[string]*settingsv1.Algorithm{"nope": {}}}} {
		if Validate(st) == nil {
			t.Errorf("accepted %v", st)
		}
	}
	if err := Validate(choose(t, "", map[string]any{"a": 1})); err != nil {
		t.Error(err)
	}
	if err := CheckDeployment(nil); err != nil {
		t.Error(err)
	}
	if CheckDeployment(choose(t, "three", nil)) == nil {
		t.Error("the deployment's typo was accepted")
	}
	depth, err := structpb.NewStruct(map[string]any{"depth": 2})
	if err != nil {
		t.Fatal(err)
	}
	if CheckDeployment(&settingsv1.Settings{Algorithms: map[string]*settingsv1.Algorithm{
		"test_reader": {Params: depth}}}) == nil {
		t.Error("parameters that the standard algorithm does not have were accepted")
	}
}

// Tests of how the layers of guidance combine, and of what a request may say without the right to manage settings.

// facts is a layer that says something about facts.
func facts(text string, replace bool) *settingsv1.Settings {
	return &settingsv1.Settings{Guidance: &settingsv1.Guidance{Facts: &settingsv1.Guide{Text: &text,
		Replace: &replace}}}
}

// TestGuidanceLimits refuses a text that is too long, and lets everybody say how an answer reads and nothing else.
func TestGuidanceLimits(t *testing.T) {
	if Validate(facts(strings.Repeat("ä", LongestGuide), false)) != nil {
		t.Error("the longest text was refused")
	}
	if Validate(facts(strings.Repeat("a", LongestGuide+1), false)) == nil {
		t.Error("a text that is too long was accepted")
	}
	answer := &settingsv1.Settings{Guidance: &settingsv1.Guidance{Answers: &settingsv1.Guide{Text: new("Short.")}}}
	if !Harmless(t.Context(), answer) || Harmless(t.Context(), facts("x", false)) {
		t.Error("the wrong guidance needs a right")
	}
}

// Tests of settings layering: fields merge by path, every layer overrides the one below, the sources name each
// field's layer, an LLM-free namespace turns every model step off and the guard refuses those calls.

// fixed returns a source that always answers st.
func fixed(st *settingsv1.Settings) Source {
	return func(context.Context, scope.Scope) (*settingsv1.Settings, error) { return st, nil }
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

// TestScopeModelsFeedLLM checks a namespace's model choice reaches ports/llm and a request still wins.
func TestScopeModelsFeedLLM(t *testing.T) {
	prev := Current()
	defer Install(prev)
	defer llmgateway.SetScopeModels(nil, nil)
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
		Search:  &settingsv1.Search{Reranker: new("x"), MaxHops: proto.Int32(99), TimeoutMs: proto.Int32(0)},
		Ask:     &settingsv1.Ask{TimeoutMs: proto.Int32(MostTimeoutMS + 1)},
		Review:  &settingsv1.Review{Mode: new("blocking")},
		Uploads: &settingsv1.Uploads{MaxMb: proto.Int32(0)}}
	err := Validate(bad)
	if err == nil {
		t.Fatal("bad settings passed")
	}
	if n := len(err.(interface{ Unwrap() []error }).Unwrap()); n != 7 {
		t.Fatalf("got %d problems, want 7: %v", n, err)
	}
}

// TestEvidenceLimits refuses support that nothing or everything would have.
func TestEvidenceLimits(t *testing.T) {
	for _, e := range []*settingsv1.Evidence{{Examples: proto.Int32(0)}, {Documents: proto.Int32(1001)},
		{Pairs: proto.Int32(-1)}, {LinkPairs: proto.Int32(0)}, {DocumentShare: proto.Float64(0.51)},
		{DocumentShare: proto.Float64(-0.1)}, {DocumentShare: proto.Float64(math.NaN())}} {
		if Validate(&settingsv1.Settings{Evidence: e}) == nil {
			t.Errorf("%v passed", e)
		}
	}
	half := &settingsv1.Evidence{DocumentShare: proto.Float64(0.5)}
	if err := Validate(&settingsv1.Settings{Evidence: half}); err != nil {
		t.Error(err)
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
