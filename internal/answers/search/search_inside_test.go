// Test of the list that orders what was found by its distance from what a question names.

package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
)

// Tests of what is kept inside the search domain: past indexes for a while, and the name of the embedding model.

// TestPastIndexesAreKept checks when one goes, the number, that one key is kept once and that a purge drops those of
// its scope.
func TestPastIndexesAreKept(t *testing.T) {
	s, here, there := New(Options{}), scope.Default, scope.Scope{Tenant: "other", Namespace: "one"}
	put := func(key string, sc scope.Scope, until time.Time) {
		s.keepPast(pastIndex{key: key, scope: sc, ix: docs.NewLocalIndex(), until: until})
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
	if words := docs.NewHashEmbedder(8); ForRun(words, "run_1", 1) != Embedder(words) {
		t.Error("an embedder without a model became another one")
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

// Tests of the last step of a search: one order over all kinds, scores that fall along it, and a reranker that fails.

// The rerankers against the contract of the port, and what each is for. Models and services are faked.

// says is a model that always gives the same order.
type says struct {
	order []any
	err   error
	asked *gatewayv1.GenerateRequest
}

// Generate answers with the order.
func (s *says) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	s.asked = r
	if s.err != nil {
		return nil, s.err
	}
	st, err := structpb.NewStruct(map[string]any{"order": s.order})
	return &gatewayv1.GenerateResponse{Structured: st}, err
}

// service is a reranking service that prefers long documents.
func service(t *testing.T) *HTTPOrder {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q question
		if r.URL.Path != "/v2/rerank" || r.Header.Get("Authorization") != "Bearer secret" ||
			json.NewDecoder(r.Body).Decode(&q) != nil || q.Model != "cross" {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		out := []map[string]any{}
		for i, d := range q.Documents {
			out = append(out, map[string]any{"index": i, "relevance_score": float64(len(d)) / 1000})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
	}))
	t.Cleanup(ts.Close)
	return NewHTTPOrder(ts.URL+"/v2/", "cross", "secret")
}

// build makes a reranker by name.
func build(t *testing.T, name string, in RerankInput) rerank.Reranker {
	t.Helper()
	r, err := Rerankers.Build(in, algo.Spec{Name: name}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestContract runs every reranker of the stage against the contract.
func TestContract(t *testing.T) {
	in := RerankInput{Gen: &says{order: []any{3, 1, 3, 99, 0}}, Service: service(t)}
	for _, a := range algo.List() {
		if a.Stage == Rerankers.Name() {
			t.Run(a.Name, func(t *testing.T) {
				r := build(t, a.Name, in)
				if r.Info().Name != a.Name {
					t.Errorf("%s calls itself %s", a.Name, r.Info().Name)
				}
				porttest.Reranker(t, r)
			})
		}
	}
}

// TestNoRedirectIsFollowed answers with a redirect to another host, which does not get the question and the passages.
func TestNoRedirectIsFollowed(t *testing.T) {
	called := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer other.Close()
	up := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer up.Close()
	_, err := NewHTTPOrder(up.URL, "cross", "secret").Rerank(t.Context(),
		rerank.Request{Query: "words", Candidates: []rerank.Candidate{{Text: "one"}, {Text: "two"}}})
	if err == nil || called {
		t.Errorf("error %v, the other host was called: %v", err, called)
	}
}

// TestPlainRecipes lists what a recipe is before the settings change it.
func TestPlainRecipes(t *testing.T) {
	ctx := scope.With(context.Background(), scope.Default)
	ctx = kset.WithOverrides(ctx, &settingsv1.Settings{Search: &settingsv1.Search{MaxHops: new(int32(5))}})
	got, err := (&Bound{s: New(Options{})}).rankings(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, p := got.GetRecipes()[0], got.GetPlain()[0]; k.GetRecipe() != "ask" || k.GetMaxHops() != 5 ||
		p.GetMaxHops() != 3 || p.GetReranker() != "words" {
		t.Errorf("as it is %v, plain %v", k, p)
	}
}
