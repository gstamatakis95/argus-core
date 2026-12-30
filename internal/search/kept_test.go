// Tests of what is kept inside the search domain: past indexes for a while, and the name of the embedding model.

package search

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// TestPastIndexesAreKept checks when one goes, the number, that one key is kept once and that a purge drops those of
// its scope.
func TestPastIndexesAreKept(t *testing.T) {
	s, here, there := New(Options{}), scope.Default, scope.Scope{Tenant: "other", Namespace: "one"}
	put := func(key string, sc scope.Scope, until time.Time) {
		s.keepPast(pastIndex{key: key, scope: sc, ix: index.NewLocal(), until: until})
	}
	put("over", here, time.Now().Add(-time.Second))
	if s.pastOf("over", here, "") != nil || len(s.past) != 0 {
		t.Error("an index whose time is over is still there")
	}
	for _, k := range []string{"a", "b", "b", "c", "d", "b"} {
		put(k, here, time.Time{})
	}
	if len(s.past) != pastKept || s.pastOf("a", here, "") == nil {
		t.Errorf("%d are kept", len(s.past))
	}
	put("e", there, time.Now().Add(time.Minute))
	if len(s.past) != pastKept || s.pastOf("a", here, "") != nil || s.pastOf("b", here, "") == nil {
		t.Error("the oldest makes room")
	}
	if s.pastOf("b", here, "now") != nil || len(s.past) != 1 || s.pastOf("e", there, "") == nil {
		t.Errorf("%d are kept after a purge of one scope", len(s.past))
	}
}

// vectors embeds with a fixed number of vectors for any texts, one each when negative.
type vectors int

// Embed answers with vectors of two numbers.
func (n vectors) Embed(_ context.Context, r *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{}
	count := int(n)
	if count < 0 {
		count = len(r.GetTexts())
	}
	for range count {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: []float32{1, 0}})
	}
	return out, nil
}

// paying is a gateway that keeps the context of the last call.
type paying struct {
	vectors
	last *gatewayv1.CallContext
}

// Embed notes who pays.
func (p *paying) Embed(ctx context.Context, r *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	p.last = r.GetContext()
	return p.vectors.Embed(ctx, r)
}

// TestARunPaysForItsVectors names the run and its budget in the calls of its embedder, and in no others.
func TestARunPaysForItsVectors(t *testing.T) {
	ctx, gate := context.Background(), &paying{vectors: -1}
	own := newLLMEmbedder(ctx, gate, nil)
	run := ForRun(own, "run_1", 2.5)
	if _, err := run.Embed(ctx, []string{"a"}); err != nil || gate.last.GetRunId() != "run_1" ||
		gate.last.GetBudgetUsd() != 2.5 || run.Name() != own.Name() {
		t.Errorf("paid by %v as %s: %v", gate.last, run.Name(), err)
	}
	if _, err := own.Embed(ctx, []string{"a"}); err != nil || gate.last.GetRunId() != "" {
		t.Errorf("a search is paid by %v: %v", gate.last, err)
	}
	if words := index.NewHashEmbedder(8); ForRun(words, "run_1", 1) != Embedder(words) {
		t.Error("an embedder without a model became another one")
	}
}

// TestAnEmbedderIsNamedByItsModel checks that vectors of two models never share an index.
func TestAnEmbedderIsNamedByItsModel(t *testing.T) {
	ctx := context.Background()
	names := map[string]bool{}
	for _, m := range []string{"small", "large"} {
		e := newLLMEmbedder(ctx, vectors(-1), &commonv1.Models{
			All:   &commonv1.ModelSpec{Provider: "chat", Model: "writes"},
			Steps: map[string]*commonv1.ModelSpec{"embed": {Provider: "p", Model: m}}})
		names[e.Name()] = true
		if e.Name() != "llm:p:"+m {
			t.Errorf("named %s", e.Name())
		}
	}
	if len(names) != 2 {
		t.Errorf("names %v", names)
	}
}

// named is an embedder whose provider picks the model.
type named struct{ vectors }

// EmbedsWith names the provider and its model.
func (named) EmbedsWith(context.Context, *commonv1.ModelSpec) (string, string) {
	return "local", "bge-m3"
}

// TestAnEmbedderIsNamedByTheModelOfItsProvider checks the name when the settings name no model, so that an index is
// built again when the provider gets another one.
func TestAnEmbedderIsNamedByTheModelOfItsProvider(t *testing.T) {
	if got := newLLMEmbedder(context.Background(), named{-1}, nil).Name(); got != "llm:local:bge-m3" {
		t.Error(got)
	}
}

// TestAnEmbedderGivesAVectorForEachText checks the count, and that calls may run at once.
func TestAnEmbedderGivesAVectorForEachText(t *testing.T) {
	ctx := context.Background()
	for _, n := range []vectors{0, 1, 3} {
		if vs, err := newLLMEmbedder(ctx, n, nil).Embed(ctx, []string{"a", "b"}); err == nil {
			t.Errorf("%d vectors for two texts are taken: %v", n, vs)
		}
	}
	e := newLLMEmbedder(ctx, vectors(-1), nil)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if vs, err := e.Embed(ctx, []string{"a", "b"}); err != nil || len(vs) != 2 {
				t.Errorf("%v %v", vs, err)
			}
		})
	}
	wg.Wait()
	if e.Dims() != 2 {
		t.Errorf("%d dimensions", e.Dims())
	}
}

// TestUnreadableSettingsKeepTheEmbedder checks that a search fails while the settings cannot be read, and that the
// embedder and the index of the namespace stay for the time after.
func TestUnreadableSettingsKeepTheEmbedder(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	var down error
	kset.Install(&kset.Resolver{Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
		return &settingsv1.Settings{Search: &settingsv1.Search{Embedder: new("llm")}}, down
	}})
	s, ctx := New(Options{Embed: vectors(-1)}), scope.With(context.Background(), scope.Default)
	want, err := s.embedder(ctx, scope.Default)
	if err != nil || !strings.HasPrefix(want.Name(), "llm") {
		t.Fatalf("%v %v", want, err)
	}
	state := s.follow.stateOf(scope.Default)
	down = errors.New("the database is away")
	kset.Current().Forget(scope.Default)
	if e, err := s.embedder(ctx, scope.Default); !errors.Is(err, kset.ErrUnreadable) {
		t.Errorf("searched with %v, %v", e, err)
	}
	down = nil
	if e, err := s.embedder(ctx, scope.Default); err != nil || e != want || s.follow.stateOf(scope.Default) != state {
		t.Errorf("the index starts over with %v, %v", e, err)
	}
}
