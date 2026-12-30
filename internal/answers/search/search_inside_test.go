// Test of the list that orders what was found by its distance from what a question names.

package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TestGraphListPutsTheBetterMatchFirst checks that the closest come first, that those as far away keep the order of
// the other lists, and that what was not reached is left out.
func TestGraphListPutsTheBetterMatchFirst(t *testing.T) {
	got := ranked{Docs: map[string]Doc{}}
	for _, id := range []string{"a", "b", "c", "far"} {
		got.Docs[id] = Doc{"id": id}
	}
	reach := &Reach{Nodes: map[string]int{"a": 1, "b": 1, "c": 0}}
	lists := map[string][]string{"lexical": {"far", "b", "a", "c"}, "vector": {"far", "c", "x", "y", "a"}}
	if ids := graphList("entities", got, lists, reach); !slices.Equal(ids, []string{"c", "b", "a"}) {
		t.Fatal(ids)
	}
}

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

// Tests of the last step of a search: one order over all kinds, scores that fall along it, and a reranker that fails.

// backwards is a reranker that turns the order around, or fails.
type backwards struct{ err error }

// Info names it.
func (backwards) Info() rerank.Info { return rerank.Info{Name: "backwards"} }

// Rerank gives the last candidate the best score.
func (b backwards) Rerank(_ context.Context, r rerank.Request) ([]rerank.Score, error) {
	var out []rerank.Score
	for i, c := range r.Candidates {
		out = append(out, rerank.Score{ID: c.ID, Relevance: float64(i)})
	}
	return out, b.err
}

// threeKinds are candidates of different kinds, two of them with the same id.
func threeKinds() []candidate {
	made := func(kind, id string, score float64) candidate {
		return candidate{Fused: Fused{ID: id, Score: score, Explain: &Explain{}}, kind: kind, doc: Doc{"text": id}}
	}
	return []candidate{made("facts", "x", 0.2), made("chunks", "x", 0.9), made("entities", "y", 0.5)}
}

// TestReorder checks that the reranker orders the candidates of all kinds as one list, that the scores stay those of
// the fusion and fall, and that a reranker that fails leaves the order of the fusion.
func TestReorder(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	for _, c := range []struct {
		name  string
		order rerank.Reranker
		by    string
		want  []string
	}{
		{"turned around", backwards{}, "backwards", []string{"facts", "entities", "chunks"}},
		{"failed", backwards{err: errors.New("away")}, "none", []string{"chunks", "entities", "facts"}},
	} {
		got, by := reorder(t.Context(), &plan{order: c.order}, threeKinds())
		var kinds []string
		var scores []float64
		for _, g := range got {
			kinds, scores = append(kinds, g.kind), append(scores, g.Score)
			if g.Explain.Reranker != c.by {
				t.Errorf("%s: %s says it was ranked by %q", c.name, g.kind, g.Explain.Reranker)
			}
		}
		if by != c.by || !slices.Equal(kinds, c.want) || !slices.Equal(scores, []float64{0.9, 0.5, 0.2}) {
			t.Errorf("%s: %v %v by %s", c.name, kinds, scores, by)
		}
	}
	for _, outcome := range []string{"ok", "failed"} {
		tags := map[string]string{"reranker": "backwards", "outcome": outcome}
		if n := mem.Total("argus.search.reranks", tags); n != 1 {
			t.Errorf("counted %v rerankers %s, want 1", n, outcome)
		}
	}
}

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

// ids are the candidates in the order a reranker puts them.
func ids(t *testing.T, r rerank.Reranker, query string, cs []rerank.Candidate) string {
	t.Helper()
	got, err := r.Rerank(context.Background(), rerank.Request{Query: query, Candidates: cs})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, i := range rerank.Order(cs, got) {
		out = append(out, cs[i].ID)
	}
	return strings.Join(out, " ")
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

// TestWithoutAModelOrAService falls back to the words.
func TestWithoutAModelOrAService(t *testing.T) {
	for _, name := range []string{"", "model", "service"} {
		if got := build(t, name, RerankInput{}).Info().Name; got != "words" {
			t.Errorf("%q runs %s", name, got)
		}
	}
}

// TestWords puts the fact that answers before the ones that only share a name with the question.
func TestWords(t *testing.T) {
	cs := porttest.Candidates()
	for q, want := range map[string]string{
		"Which plan does Acme Corp subscribe to?":      "f2",
		"acme bulk export":                             "f1",
		"seats of globex":                              "c1",
		"Which plan does ACME have a subscription for": "f2",
		"nothing here knows this":                      "e1",
	} {
		if got := ids(t, build(t, "words", RerankInput{}), q, cs); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", q, got)
		}
	}
	greek := []rerank.Candidate{{ID: "a", Text: "Η Αθήνα είναι πόλη", Score: 2},
		{ID: "b", Text: "Ο Πειραιάς έχει λιμάνι"}}
	if got := ids(t, build(t, "words", RerankInput{}), "λιμανι πειραιας", greek); got != "b a" {
		t.Error("words of another alphabet, without their accents:", got)
	}
}

// TestCloseness prefers words that stand together.
func TestCloseness(t *testing.T) {
	cs := []rerank.Candidate{{ID: "far", Text: "bulk orders come first and then there is the export of data", Score: 1},
		{ID: "near", Text: "first there is data and orders then come the bulk export of it", Score: 1}}
	if got := ids(t, build(t, "words", RerankInput{}), "bulk export", cs); got != "near far" {
		t.Error(got)
	}
}

// TestDiverse moves a repeat behind something new.
func TestDiverse(t *testing.T) {
	cs := []rerank.Candidate{{ID: "a", Score: 1, Vector: []float32{1, 0}},
		{ID: "a2", Score: 0.9, Vector: []float32{1, 0}}, {ID: "b", Score: 0.8, Vector: []float32{0, 1}}}
	if got := ids(t, build(t, "diverse", RerankInput{}), "", cs); got != "a b a2" {
		t.Error(got)
	}
}

// TestNear prefers what is close in the graph, and leaves a list without paths alone.
func TestNear(t *testing.T) {
	cs := []rerank.Candidate{{ID: "none", Score: 1, Hops: -1}, {ID: "two", Score: 0.9, Hops: 2},
		{ID: "zero", Score: 0.8}}
	if got := ids(t, build(t, "near", RerankInput{}), "", cs); got != "zero two none" {
		t.Error(got)
	}
	if got := ids(t, build(t, "near", RerankInput{}), "", cs[:1]); got != "none" {
		t.Error(got)
	}
}

// TestModel keeps to the model's order, puts what it left out last, and passes its errors on.
func TestModel(t *testing.T) {
	m := &says{order: []any{3, 3, 42, -1, 1}}
	got := ids(t, build(t, "model", RerankInput{Gen: m}), "which plan?", porttest.Candidates())
	if got != "f2 e1 f1 c1 c2" {
		t.Error(got)
	}
	if m.asked.GetContext().GetStep() != RerankStep || !strings.Contains(m.asked.Messages[0].Content[0].GetText(),
		"[5]") {
		t.Error("the model was asked", m.asked)
	}
	m.err = errors.New("down")
	if _, err := build(t, "model", RerankInput{Gen: m}).Rerank(context.Background(),
		rerank.Request{Candidates: porttest.Candidates()}); !errors.Is(err, m.err) {
		t.Error(err)
	}
}

// TestServiceErrors tells an answer that cannot be used from one that can.
func TestServiceErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"index":7,"relevance_score":1}]}`))
	}))
	defer ts.Close()
	r := rerank.Request{Candidates: porttest.Candidates()}
	if _, err := NewHTTPOrder(ts.URL, "", "").Rerank(context.Background(), r); err == nil {
		t.Error("document 7 of 5 was accepted")
	}
	ts.Close()
	if _, err := NewHTTPOrder(ts.URL, "", "").Rerank(context.Background(), r); err == nil {
		t.Error("a service that is down gave an answer")
	}
}

// TestParametersAreChecked refuses values that make no sense.
func TestParametersAreChecked(t *testing.T) {
	for _, s := range []string{"reranker=words:cover=2", "reranker=diverse:lambda=-1", "reranker=model:top=1",
		"reranker=service:top=1000", "reranker=rrf"} {
		if _, err := algo.Parse(s); err == nil {
			t.Error(s, "was accepted")
		}
	}
	if !slices.Contains(algo.Stages(), "reranker") {
		t.Error("no reranker stage")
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
