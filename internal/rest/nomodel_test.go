// The whole product without a language model: with settings that ask for one everywhere and none set up, and with one
// set up that nobody may call.

package rest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	sorting "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
)

// forbidden is a model nobody may call. It counts who does.
type forbidden struct{ calls atomic.Int32 }

// Info names it.
func (*forbidden) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "forbidden"} }

// Generate counts the call.
func (f *forbidden) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.GenerateResponse{}, nil
}

// Decide counts the call.
func (f *forbidden) Decide(context.Context, *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.DecideResponse{}, nil
}

// Embed counts the call.
func (f *forbidden) Embed(context.Context, *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.EmbedResponse{}, nil
}

// wantModels are settings that name a model wherever they can, with every model step off or not.
func wantModels(off bool) *settingsv1.Settings {
	llm, model := proto.String("llm"), proto.String("model")
	return &settingsv1.Settings{Llm: &settingsv1.LLM{Off: &off}, Extraction: &settingsv1.Extraction{Backend: llm},
		Knowledge: &settingsv1.Knowledge{Contradiction: model, Summaries: model},
		Search:    &settingsv1.Search{Embedder: llm, Reranker: model}, Align: &settingsv1.Align{Embedder: llm},
		Algorithms: map[string]*settingsv1.Algorithm{"taxonomy_build": {Name: model}, "taxonomy_names": {Name: model},
			"taxonomy_filing": {Name: model}, "taxonomy_upkeep": {Name: model}}}
}

// askForModels makes every setting that can name a model do so, and returns an API with the
// given provider, nil for none.
func askForModels(t *testing.T, only *forbidden, off bool) client {
	t.Helper()
	ctx := context.Background()
	o := core.Options{URL: dbtest.Database(t), Config: config.Config{
		Settings: config.Settings{Settings: wantModels(off)}}}
	if only != nil {
		dom, err := llmgateway.Build(ctx, llmgateway.Options{})
		if err != nil {
			t.Fatal(err)
		}
		dom.Gateway.Register(only)
		o.LLM = dom
	}
	d, err := core.Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return client{t: t, d: d, srv: srv}
}

// TestEverythingWorksWithoutAModel reads documents, searches, asks, corrects, tests and exports.
func TestEverythingWorksWithoutAModel(t *testing.T) {
	for name, only := range map[string]*forbidden{"none is set up": nil, "models are off": {}} {
		t.Run(name, func(t *testing.T) {
			l := askForModels(t, only, only != nil)
			l.read()
			l.want(l.obj("GET", "/health", nil, nil)["backend"] == "heuristic", "the rules do not read")
			l.findsAndAnswers()
			l.keepsUp()
			if only != nil && only.calls.Load() != 0 {
				t.Errorf("the model was called %d times", only.calls.Load())
			}
		})
	}
}

// findsAndAnswers searches with the reranker that needs no model, asks for a wording by a model and gets one by rules,
// and grades an answer.
func (l client) findsAndAnswers() {
	l.t.Helper()
	found := l.hits(map[string]string{"q": "Acme Corp subscribes to", "kinds": "facts,chunks"})
	l.want(len(found) > 0, "nothing found")
	for _, r := range found {
		how, _ := r["explain"].(map[string]any)
		l.want(how["reranker"] == "words", "ranked by %v", how["reranker"])
	}
	st := l.obj("GET", "/search/status", nil, nil)
	l.want(strings.HasPrefix(st["embedder"].(string), "hash"), "embedder %v", st["embedder"])
	a := l.obj("GET", "/ask", map[string]string{"q": "Which plan does Acme Corp subscribe to?", "mode": "claude"}, nil)
	l.want(a["status"] == "answered" && a["writer"] == "rules" && len(a["citations"].([]any)) > 0 &&
		strings.Contains(a["answer"].(string), "Summit"), "answer %v", a)
	a = l.obj("GET", "/ask", map[string]string{"q": "Which plan does Acme Corp subscribe to?", "mode": "reflect",
		"max_facts": "1", "exclude": "passages", "min_confidence": "0.1", "reranker": "none"}, nil)
	kinds := map[any]int{}
	for _, c := range a["citations"].([]any) {
		kinds[c.(map[string]any)["kind"]]++
	}
	l.want(a["writer"] == "rules" && kinds["fact"] == 1 && kinds["summary"] == 1 && kinds["passage"] == 0,
		"reflect without a model %v", a)
	for _, bad := range []string{"mode=x", "include=x", "recipe=x", "rounds=99", "today=x"} {
		code, _ := l.as("", "GET", "/ask?q=who&"+bad, "")
		l.want(code == 400, "%s: %d", bad, code)
	}
	w := l.obj("GET", "/ask/suggest", nil, nil)["writer"].(map[string]any)
	l.want(w["available"] == false && w["why"] != "", "writer %v", w)
	rs := l.tested(nil, &pb.Question{Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{
		Facts: []*pb.Fact{{Subject: "Acme Corp", Property: "subscribes to", Value: "Summit"}}}})
	l.want(rs[0].Done && rs[0].Verdict == pb.Verdict_VERDICT_RIGHT, "answer test %v", rs[0])
}

// keepsUp corrects a name, runs the upkeep of the graph, and reads what the other screens and the exports show.
func (l client) keepsUp() {
	l.t.Helper()
	acme := l.hits(map[string]string{"q": "Acme Corp", "kinds": "entities"})[0]["id"].(string)
	l.obj("PATCH", "/ui/entities/"+acme, nil, map[string]any{"name": "Acme Corporation", "effective": "now"})
	l.obj("POST", "/knowledge/run", nil, map[string]any{"wait": true})
	sum := string(l.do(200, "GET", "/entities/"+acme+"/summary", nil, nil))
	l.want(strings.Contains(sum, "Summit"), "summary %s", sum)
	for _, path := range []string{"/ui/summary", "/ui/team/queue", "/ui/learn", "/ui/graph", "/ui/align", "/ui/rules",
		"/ui/settings", "/ui/settings/effective", "/ui/team/alerts", "/ui/team/quality", "/ontology/export",
		"/temporal/export", "/validate"} {
		l.want(len(l.do(200, "GET", path, nil, nil)) > 0, "%s is empty", path)
	}
	l.sortsAway()
}

// sortsAway drafts a taxonomy where the settings ask for a model in every step, and asks for changes that only a model
// can find.
func (l client) sortsAway() {
	l.t.Helper()
	l.letters("refund", 0, 12)
	l.letters("parcel", 0, 12)
	tax := &sorting.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Reasons"}`, tax)
	tax = l.taxonomy(tax.Id)
	l.want(tax.Filed >= 24 && tax.SubjectCount >= 2, "taxonomy without a model %v", tax)
	for _, kind := range []string{"KIND_CHECK", "KIND_NAMES", "KIND_REQUEST"} {
		code := l.sorts("AskForChanges", fmt.Sprintf(`{"taxonomyId":%q,"kind":%q,"request":"Split it"}`, tax.Id, kind),
			&sorting.ListSuggestionsResponse{})
		l.want(code == http.StatusBadRequest || code == http.StatusPreconditionFailed, "%s: %d", kind, code)
	}
}
