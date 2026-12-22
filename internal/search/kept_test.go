// Tests of what is kept inside the search domain: past indexes for a while, and the name of the embedding model.

package search

import (
	"context"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
)

// TestPastIndexesAreKeptForAWhile checks the age, the number and that one key is kept once.
func TestPastIndexesAreKeptForAWhile(t *testing.T) {
	s := New(Options{})
	put := func(key string, age time.Duration) {
		s.keepPast(pastIndex{key: key, ix: index.NewLocal(), made: time.Now().Add(-age)})
	}
	put("old", 2*pastFor)
	if s.pastOf("old") != nil || len(s.past) != 0 {
		t.Error("an old index is still there")
	}
	for _, k := range []string{"a", "b", "b", "c", "d", "b"} {
		put(k, 0)
	}
	if len(s.past) != pastKept || s.pastOf("a") == nil {
		t.Errorf("%d are kept", len(s.past))
	}
	put("e", 0)
	if len(s.past) != pastKept || s.pastOf("a") != nil || s.pastOf("b") == nil {
		t.Error("the oldest makes room")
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

// TestAnEmbedderIsNamedByItsModel checks that vectors of two models never share an index.
func TestAnEmbedderIsNamedByItsModel(t *testing.T) {
	ctx := context.Background()
	names := map[string]bool{}
	for _, m := range []string{"small", "large"} {
		e := NewLLMEmbedder(ctx, vectors(-1), &commonv1.Models{All: &commonv1.ModelSpec{Provider: "p", Model: m}})
		names[e.Name()] = true
		if e.Name() != "llm:p:"+m {
			t.Errorf("named %s", e.Name())
		}
	}
	if len(names) != 2 {
		t.Errorf("names %v", names)
	}
}

// TestAnEmbedderGivesAVectorForEachText checks the count, and that calls may run at once.
func TestAnEmbedderGivesAVectorForEachText(t *testing.T) {
	ctx := context.Background()
	for _, n := range []vectors{0, 1, 3} {
		if vs, err := NewLLMEmbedder(ctx, n, nil).Embed(ctx, []string{"a", "b"}); err == nil {
			t.Errorf("%d vectors for two texts are taken: %v", n, vs)
		}
	}
	e := NewLLMEmbedder(ctx, vectors(-1), nil)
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
