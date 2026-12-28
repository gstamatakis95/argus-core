// The rerankers against the contract of the port, and what each is for. Models and services are faked.

package rerank

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank/reranktest"
)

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
func service(t *testing.T) *HTTP {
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
	return NewHTTP(ts.URL+"/v2/", "cross", "secret")
}

// build makes a reranker by name.
func build(t *testing.T, name string, in Input) port.Reranker {
	t.Helper()
	r, err := Stage.Build(in, algo.Spec{Name: name}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// ids are the candidates in the order a reranker puts them.
func ids(t *testing.T, r port.Reranker, query string, cs []port.Candidate) string {
	t.Helper()
	got, err := r.Rerank(context.Background(), port.Request{Query: query, Candidates: cs})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, i := range port.Order(cs, got) {
		out = append(out, cs[i].ID)
	}
	return strings.Join(out, " ")
}

// TestContract runs every reranker of the stage against the contract.
func TestContract(t *testing.T) {
	in := Input{Gen: &says{order: []any{3, 1, 3, 99, 0}}, Service: service(t)}
	for _, a := range algo.List() {
		if a.Stage == Stage.Name() {
			t.Run(a.Name, func(t *testing.T) {
				r := build(t, a.Name, in)
				if r.Info().Name != a.Name {
					t.Errorf("%s calls itself %s", a.Name, r.Info().Name)
				}
				reranktest.Run(t, r)
			})
		}
	}
}

// TestWithoutAModelOrAService falls back to the words.
func TestWithoutAModelOrAService(t *testing.T) {
	for _, name := range []string{"", "model", "service"} {
		if got := build(t, name, Input{}).Info().Name; got != "words" {
			t.Errorf("%q runs %s", name, got)
		}
	}
}

// TestWords puts the fact that answers before the ones that only share a name with the question.
func TestWords(t *testing.T) {
	cs := reranktest.Candidates()
	for q, want := range map[string]string{
		"Which plan does Acme Corp subscribe to?":      "f2",
		"acme bulk export":                             "f1",
		"seats of globex":                              "c1",
		"Which plan does ACME have a subscription for": "f2",
		"nothing here knows this":                      "e1",
	} {
		if got := ids(t, build(t, "words", Input{}), q, cs); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", q, got)
		}
	}
	greek := []port.Candidate{{ID: "a", Text: "Η Αθήνα είναι πόλη", Score: 2},
		{ID: "b", Text: "Ο Πειραιάς έχει λιμάνι"}}
	if got := ids(t, build(t, "words", Input{}), "λιμανι πειραιας", greek); got != "b a" {
		t.Error("words of another alphabet, without their accents:", got)
	}
}

// TestCloseness prefers words that stand together.
func TestCloseness(t *testing.T) {
	cs := []port.Candidate{{ID: "far", Text: "bulk orders come first and then there is the export of data", Score: 1},
		{ID: "near", Text: "first there is data and orders then come the bulk export of it", Score: 1}}
	if got := ids(t, build(t, "words", Input{}), "bulk export", cs); got != "near far" {
		t.Error(got)
	}
}

// TestDiverse moves a repeat behind something new.
func TestDiverse(t *testing.T) {
	cs := []port.Candidate{{ID: "a", Score: 1, Vector: []float32{1, 0}},
		{ID: "a2", Score: 0.9, Vector: []float32{1, 0}}, {ID: "b", Score: 0.8, Vector: []float32{0, 1}}}
	if got := ids(t, build(t, "diverse", Input{}), "", cs); got != "a b a2" {
		t.Error(got)
	}
}

// TestNear prefers what is close in the graph, and leaves a list without paths alone.
func TestNear(t *testing.T) {
	cs := []port.Candidate{{ID: "none", Score: 1, Hops: -1}, {ID: "two", Score: 0.9, Hops: 2}, {ID: "zero", Score: 0.8}}
	if got := ids(t, build(t, "near", Input{}), "", cs); got != "zero two none" {
		t.Error(got)
	}
	if got := ids(t, build(t, "near", Input{}), "", cs[:1]); got != "none" {
		t.Error(got)
	}
}

// TestModel keeps to the model's order, puts what it left out last, and passes its errors on.
func TestModel(t *testing.T) {
	m := &says{order: []any{3, 3, 42, -1, 1}}
	got := ids(t, build(t, "model", Input{Gen: m}), "which plan?", reranktest.Candidates())
	if got != "f2 e1 f1 c1 c2" {
		t.Error(got)
	}
	if m.asked.GetContext().GetStep() != Step || !strings.Contains(m.asked.Messages[0].Content[0].GetText(), "[5]") {
		t.Error("the model was asked", m.asked)
	}
	m.err = errors.New("down")
	if _, err := build(t, "model", Input{Gen: m}).Rerank(context.Background(),
		port.Request{Candidates: reranktest.Candidates()}); !errors.Is(err, m.err) {
		t.Error(err)
	}
}

// TestServiceErrors tells an answer that cannot be used from one that can.
func TestServiceErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"index":7,"relevance_score":1}]}`))
	}))
	defer ts.Close()
	r := port.Request{Candidates: reranktest.Candidates()}
	if _, err := NewHTTP(ts.URL, "", "").Rerank(context.Background(), r); err == nil {
		t.Error("document 7 of 5 was accepted")
	}
	ts.Close()
	if _, err := NewHTTP(ts.URL, "", "").Rerank(context.Background(), r); err == nil {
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
	_, err := NewHTTP(up.URL, "cross", "secret").Rerank(t.Context(),
		port.Request{Query: "words", Candidates: []port.Candidate{{Text: "one"}, {Text: "two"}}})
	if err == nil || called {
		t.Errorf("error %v, the other host was called: %v", err, called)
	}
}
