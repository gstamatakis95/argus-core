// Rerank holds core's rerankers (ports/rerank), each an algorithm of the reranker stage and chosen by name.
// The standard one compares words and needs no model, no network and no key. Those that need something, a model or a
// service, give way to it when that is not set up, so a search always works.

package search

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// RerankInput is what a reranker is built from. Gen is nil when no model may be called, Service when none is
// plugged in.
type RerankInput struct {
	Gen     llmgateway.Generator
	Service rerank.Reranker
}

// Rerankers are the algorithms that put search results in order.
var Rerankers = algo.NewStage[RerankInput, rerank.Reranker]("reranker", "words")

// init registers the rerankers.
func init() {
	algo.Register(Rerankers, "words",
		"Puts first what holds the rare words of the question, close together and in its "+
			"name. Calls no model.", defaultWords(), func(_ RerankInput, p Words) (rerank.Reranker, error) {
			return p,
				nil
		})
	algo.Register(Rerankers, "none", "Keeps the order of the search methods.", struct{}{},
		func(RerankInput, struct{}) (rerank.Reranker, error) { return None{}, nil })
	algo.Register(Rerankers, "diverse", "Puts results that say something new before repeats. Calls no model.",
		Diverse{Lambda: 0.7}, func(_ RerankInput, p Diverse) (rerank.Reranker, error) { return p, nil })
	algo.Register(Rerankers, "near", "Puts first what is few links away from what the question names. Calls no model.",
		struct{}{}, func(RerankInput, struct{}) (rerank.Reranker, error) { return Near{}, nil })
	algo.Register(Rerankers, "model", "Has a language model order the best results.", ModelOrder{Top: 20, Chars: 4000},
		func(in RerankInput, p ModelOrder) (rerank.Reranker, error) {
			if in.Gen == nil {
				return defaultWords(), nil
			}
			p.gen = in.Gen
			return p, nil
		})
	algo.Register(Rerankers, "service", "Asks a reranking service, such as a cross-encoder you host.",
		Outside{Top: 150},
		func(in RerankInput, p Outside) (rerank.Reranker, error) {
			if in.Service == nil {
				return defaultWords(), nil
			}
			p.to = in.Service
			return p, nil
		})
}

// None keeps the order of the search methods.
type None struct{}

// Info names it.
func (None) Info() rerank.Info { return rerank.Info{Name: "none"} }

// Rerank scores nothing, so every candidate stays where it is.
func (None) Rerank(context.Context, rerank.Request) ([]rerank.Score, error) { return nil, nil }

// Near divides the score of a candidate by its distance from what the question names. One without a path keeps a
// quarter of its score.
type Near struct{}

// Info names it.
func (Near) Info() rerank.Info { return rerank.Info{Name: "near"} }

// Rerank scores every candidate, unless none has a path.
func (Near) Rerank(_ context.Context, r rerank.Request) ([]rerank.Score, error) {
	out, reached := make([]rerank.Score, len(r.Candidates)), false
	for i, c := range r.Candidates {
		f := 0.25
		if c.Hops >= 0 {
			f, reached = 1/(1+float64(c.Hops)), true
		}
		out[i] = rerank.Score{ID: c.ID, Relevance: c.Score * f}
	}
	if !reached {
		return nil, nil
	}
	return out, nil
}

// Maximal marginal relevance: each next result trades its score against its likeness to what stands before it.

// Diverse avoids repeats. Lambda 1 looks at the score only, 0 at being different only.
type Diverse struct {
	Lambda float64 `json:"lambda"`
}

// Check refuses a lambda that is no share.
func (d Diverse) Check() error { return shares(map[string]float64{"lambda": d.Lambda}) }

// Info names it and asks for vectors.
func (Diverse) Info() rerank.Info { return rerank.Info{Name: "diverse", Vectors: true} }

// Rerank picks one candidate after the other. The relevance of a pick is the share of candidates it comes before.
func (d Diverse) Rerank(_ context.Context, r rerank.Request) ([]rerank.Score, error) {
	n := len(r.Candidates)
	if n == 0 {
		return nil, nil
	}
	top := r.Candidates[0].Score
	if top == 0 {
		top = 1
	}
	like, taken := make([]float64, n), make([]bool, n)
	out := make([]rerank.Score, 0, n)
	for len(out) < n {
		best, value := -1, math.Inf(-1)
		for i, c := range r.Candidates {
			if v := d.Lambda*c.Score/top - (1-d.Lambda)*like[i]; !taken[i] && v > value {
				best, value = i, v
			}
		}
		pick := r.Candidates[best]
		taken[best] = true
		out = append(out, rerank.Score{ID: pick.ID, Relevance: float64(n-len(out)) / float64(n)})
		for i, c := range r.Candidates {
			like[i] = math.Max(like[i], docs.Dot(c.Vector, pick.Vector))
		}
	}
	return out, nil
}

// The reranker that asks a language model through the LLM Gateway, step rerank.

// RerankStep is the step of the LLM Gateway that settings and requests choose a model for.
const RerankStep = "rerank"

// ModelOrder has a language model order the first Top candidates.
type ModelOrder struct {
	Top   int `json:"top"`
	Chars int `json:"chars"` // how much of each candidate the model is shown
	gen   llmgateway.Generator
}

// Check refuses a list too short to order or too long to show, and texts too short to judge or too long to pay for.
func (m ModelOrder) Check() error {
	if m.Chars < 100 || m.Chars > 8000 {
		return errors.New("chars must be between 100 and 8000")
	}
	return topRange(m.Top)
}

// topRange reports a number of candidates that cannot be asked about.
func topRange(n int) error {
	if n < 2 || n > 200 {
		return errors.New("top must be between 2 and 200")
	}
	return nil
}

// Info names it.
func (ModelOrder) Info() rerank.Info { return rerank.Info{Name: "model"} }

// Rerank makes one call. Numbers that are not on the list, or that come twice, are passed over.
func (m ModelOrder) Rerank(ctx context.Context, r rerank.Request) ([]rerank.Score, error) {
	cs := r.Candidates[:min(m.Top, len(r.Candidates))]
	if len(cs) < 2 {
		return nil, nil
	}
	list := make([]string, len(cs))
	for i, c := range cs {
		text := []rune(strings.Join(strings.Fields(c.Title+": "+c.Text), " "))
		list[i] = fmt.Sprintf("[%d] %s", i+1, string(text[:min(m.Chars, len(text))]))
	}
	order, err := m.ask(ctx, r, prompts.Fill("search/rerank_message", "question", r.Query, "results",
		strings.Join(list, "\n")))
	if err != nil {
		return nil, err
	}
	var out []rerank.Score
	seen := map[int]bool{}
	for _, x := range order {
		i := int(x.GetNumberValue()) - 1
		if i < 0 || i >= len(cs) || seen[i] {
			continue
		}
		seen[i] = true
		out = append(out, rerank.Score{ID: cs[i].ID, Relevance: float64(len(cs)-len(out)) / float64(len(cs))})
	}
	return out, nil
}

// ask returns the numbers the model gives.
func (m ModelOrder) ask(ctx context.Context, r rerank.Request, text string) ([]*structpb.Value, error) {
	schema, err := structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"order"}, "properties": map[string]any{"order": map[string]any{"type": "array",
			"items": map[string]any{"type": "integer"}}}})
	if err != nil {
		return nil, err
	}
	call := &gatewayv1.CallContext{Step: RerankStep, RunId: r.RunID, BudgetUsd: r.BudgetUSD}
	if s, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, RerankStep, r.Models)
	resp, err := m.gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: prompts.Text("search/rerank"), MaxTokens: spec.GetMaxTokens(), OutputSchema: schema,
		Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: text}}}}}})
	if err != nil {
		return nil, err
	}
	order := resp.GetStructured().GetFields()["order"].GetListValue()
	if order == nil {
		return nil, errors.New("the model gave no order")
	}
	return order.GetValues(), nil
}

// The reranker behind an address: a cross-encoder you host or a reranking API. It speaks the /rerank call that Cohere
// introduced and that vLLM and several gateways answer too, so no text leaves for anywhere but the address you set.

// Outside passes the first Top candidates to the reranker that is plugged in.
type Outside struct {
	Top int `json:"top"`
	to  rerank.Reranker
}

// Check refuses a list too short to order or too long to send.
func (s Outside) Check() error { return topRange(s.Top) }

// Info is what the reranker behind it says of itself.
func (s Outside) Info() rerank.Info { return s.to.Info() }

// Rerank asks the reranker behind it.
func (s Outside) Rerank(ctx context.Context, r rerank.Request) ([]rerank.Score, error) {
	r.Candidates = r.Candidates[:min(s.Top, len(r.Candidates))]
	return s.to.Rerank(ctx, r)
}

// HTTPOrder is a reranking service at an address.
type HTTPOrder struct {
	model string
	http  llmgateway.HTTP
}

// NewHTTPOrder makes a client for a base URL, to which /rerank is added, with an optional model name and bearer token.
func NewHTTPOrder(url, model, token string) *HTTPOrder {
	return &HTTPOrder{model: model, http: llmgateway.HTTP{BaseURL: strings.TrimRight(url, "/"),
		Client: telemetry.Client("reranker", &http.Client{Timeout: 10 * time.Second}),
		Headers: func(context.Context) (map[string]string, error) {
			if token == "" {
				return nil, nil
			}
			return map[string]string{"Authorization": "Bearer " + token}, nil
		}}}
}

// Info names it.
func (*HTTPOrder) Info() rerank.Info { return rerank.Info{Name: "service"} }

// question is the body of the call.
type question struct {
	Model     string   `json:"model,omitempty"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

// answer is what comes back: the position of a document in the question and how relevant it is.
type answer struct {
	Results []struct {
		Index     int     `json:"index"`
		Relevance float64 `json:"relevance_score"`
	} `json:"results"`
}

// Rerank makes one call.
func (h *HTTPOrder) Rerank(ctx context.Context, r rerank.Request) ([]rerank.Score, error) {
	if len(r.Candidates) < 2 {
		return nil, nil
	}
	q := question{Model: h.model, Query: r.Query}
	for _, c := range r.Candidates {
		q.Documents = append(q.Documents, head(strings.TrimSpace(c.Title+"\n"+c.Text)))
	}
	var a answer
	if err := h.http.PostJSON(ctx, "/rerank", q, &a); err != nil {
		return nil, fmt.Errorf("reranking service: %w", err)
	}
	out := make([]rerank.Score, 0, len(a.Results))
	for _, x := range a.Results {
		if x.Index < 0 || x.Index >= len(r.Candidates) {
			return nil, fmt.Errorf("reranking service: there is no document %d", x.Index)
		}
		out = append(out, rerank.Score{ID: r.Candidates[x.Index].ID, Relevance: x.Relevance})
	}
	return out, nil
}

// The reranker that needs no model. It looks at what the search methods cannot see one document at a time: which words
// of the question tell these candidates apart, whether they stand close together, and whether they are in the name.

// mostText is how many bytes of a text are compared.
const mostText = 4000

// rerankAlike is what a word counts that only shares its stem with a word of the question.
const rerankAlike = 0.8

// Words weighs four things, each between 0 and 1: the score of the search, how much of the question the candidate
// covers, how much of it stands in the title, and how close together the words stand.
type Words struct {
	Search float64 `json:"search"`
	Cover  float64 `json:"cover"`
	Title  float64 `json:"title"`
	Close  float64 `json:"close"`
}

// defaultWords are the weights that did best on the saas documents of the search benchmark, of 81 that were tried. The
// insurance documents were not looked at for it.
func defaultWords() Words { return Words{Search: 0.2, Cover: 0.4, Title: 0.3, Close: 0.1} }

// Check refuses weights that are no shares.
func (w Words) Check() error {
	return shares(map[string]float64{"search": w.Search, "cover": w.Cover, "title": w.Title, "close": w.Close})
}

// shares reports a parameter that is not between 0 and 1.
func shares(params map[string]float64) error {
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if v := params[name]; !(v >= 0 && v <= 1) {
			return fmt.Errorf("%s must be between 0 and 1", name)
		}
	}
	return nil
}

// Info names it.
func (Words) Info() rerank.Info { return rerank.Info{Name: "words"} }

// match is how the words of the question were found in one candidate: how well each fits, in the text and in the title,
// and where they stand.
type match struct {
	all, title []float64
	at         []rerankPlace
}

// rerankPlace is where a word of the question stands.
type rerankPlace struct{ word, pos int }

// Rerank scores every candidate. Words that no candidate has say nothing about their order and are left out.
func (w Words) Rerank(_ context.Context, r rerank.Request) ([]rerank.Score, error) {
	var words []string
	for _, x := range textutil.Words(r.Query) {
		if !slices.Contains(words, x) {
			words = append(words, x)
		}
	}
	found := make([]match, len(r.Candidates))
	in := make([]float64, len(words))
	for i, c := range r.Candidates {
		found[i] = matchOf(words, c)
		for k, fit := range found[i].all {
			if fit > 0 {
				in[k]++
			}
		}
	}
	rare, total := make([]float64, len(words)), 0.0
	for k, n := range in {
		if n > 0 {
			rare[k] = math.Log(1 + (float64(len(found))-n+0.5)/(n+0.5))
			total += rare[k]
		}
	}
	if total == 0 {
		return nil, nil
	}
	top := max(r.Candidates[0].Score, math.SmallestNonzeroFloat64)
	out := make([]rerank.Score, len(found))
	for i, m := range found {
		c := r.Candidates[i]
		out[i] = rerank.Score{ID: c.ID, Relevance: w.Search*c.Score/top + w.Cover*weigh(m.all, rare)/total +
			w.Title*weigh(m.title, rare)/total + w.Close*closeness(m.at)*weigh(m.all, rare)/total}
	}
	return out, nil
}

// weigh adds up how well the words fit, the rare ones counting most.
func weigh(fits, rare []float64) float64 {
	s := 0.0
	for k, f := range fits {
		s += f * rare[k]
	}
	return s
}

// matchOf looks for the words of the question in a candidate.
func matchOf(words []string, c rerank.Candidate) match {
	m := match{all: make([]float64, len(words)), title: make([]float64, len(words))}
	title := textutil.Words(c.Title)
	for pos, x := range append(title, textutil.Words(head(c.Text))...) {
		for k, q := range words {
			f := fit(q, x)
			if f == 0 {
				continue
			}
			m.all[k] = max(m.all[k], f)
			if pos < len(title) {
				m.title[k] = max(m.title[k], f)
				continue
			}
			m.at = append(m.at, rerankPlace{word: k, pos: pos})
		}
	}
	return m
}

// head is the start of a long text, cut between two characters.
func head(s string) string {
	if len(s) <= mostText {
		return s
	}
	n := mostText
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fit is 1 for the same word, less for two words with a long common start such as subscribe and subscription, else 0.
func fit(a, b string) float64 {
	if a == b {
		return 1
	}
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	if n >= 4 && 2*n > max(len(a), len(b)) {
		return rerankAlike
	}
	return 0
}

// closeness is the number of different words divided by the length of the shortest stretch that has them all, 0 for
// fewer than two words.
func closeness(at []rerankPlace) float64 {
	count := map[int]int{}
	for _, p := range at {
		count[p.word] = 0
	}
	need, have, from := len(count), 0, 0
	if need < 2 {
		return 0
	}
	best := math.MaxInt
	for _, p := range at {
		if count[p.word]++; count[p.word] == 1 {
			have++
		}
		for have == need {
			best = min(best, p.pos-at[from].pos+1)
			if count[at[from].word]--; count[at[from].word] == 0 {
				have--
			}
			from++
		}
	}
	return min(1, float64(need)/float64(best))
}
