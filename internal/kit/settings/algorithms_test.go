// Tests of the algorithm settings: parameters merge by name across the layers, a layer that names an algorithm
// starts afresh, wrong choices are refused, and a context carries choices to the work.

package settings

import (
	"context"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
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

// TestAlgorithmLayers checks how the layers combine and that each value names its layer.
func TestAlgorithmLayers(t *testing.T) {
	r := &Resolver{Deployment: choose(t, "one", map[string]any{"a": 1, "b": 1}),
		Tenant: fixed(choose(t, "", map[string]any{"b": 2}))}
	st, src, err := r.Resolve(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := choicesOf(st.GetAlgorithms()).String(); got != "test_stage=one:a=1,b=2" {
		t.Fatalf("merged by parameter: %s", got)
	}
	const path = "algorithms.test_stage."
	if src[path+"name"] != LayerDeployment || src[path+"params.b"] != LayerTenant {
		t.Fatalf("sources %v", src)
	}
	st, src, err = r.Resolve(context.Background(), choose(t, "two", map[string]any{"a": 5}))
	if err != nil {
		t.Fatal(err)
	}
	if got := choicesOf(st.GetAlgorithms()).String(); got != "test_stage=two:a=5" {
		t.Fatalf("a named algorithm starts afresh: %s", got)
	}
	if _, left := src[path+"params.b"]; left || src[path+"params.a"] != LayerRequest {
		t.Fatalf("sources %v", src)
	}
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

// TestWithAlgorithms checks that choices travel in the context.
func TestWithAlgorithms(t *testing.T) {
	c := algo.Choices{"test_stage": {Name: "two", Params: map[string]any{"a": 0.5}}}
	ctx, err := WithAlgorithms(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got := Algorithm(ctx, "test_stage"); got.Name != "two" || got.Params["a"] != 0.5 {
		t.Fatalf("chose %v", got)
	}
	if got := Chosen(ctx).String(); got != c.String() {
		t.Fatalf("chose %s", got)
	}
	if got := Algorithm(context.Background(), "test_stage"); got.Name != "" {
		t.Fatalf("another context chose %v", got)
	}
}
