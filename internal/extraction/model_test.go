// The model backend against a fake generator (tests/test_claude_backend.py): request shape, model per step,
// one request per prompt, refusal handling, gleaning, targeted extraction and valid time.

package extraction

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// fakeGen answers by the first key found in the system prompt.
type fakeGen struct {
	mu      sync.Mutex
	answers map[string]any
	stop    string
	calls   []*gatewayv1.GenerateRequest
}

// Generate records the request and answers it.
func (g *fakeGen) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, req)
	for k, v := range g.answers {
		if strings.Contains(req.GetSystem(), k) {
			b, _ := json.Marshal(v)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			st, _ := structpb.NewStruct(m)
			return &gatewayv1.GenerateResponse{Structured: st, StopReason: g.stop,
				Usage: &gatewayv1.Usage{InputTokens: 1000, OutputTokens: 200}}, nil
		}
	}
	return &gatewayv1.GenerateResponse{StopReason: "end_turn"}, nil
}

// userText is the user message of a request.
func userText(r *gatewayv1.GenerateRequest) string {
	return r.GetMessages()[0].GetContent()[0].GetText()
}

const modelText = "Dana: We are on the Summit plan. Sam: Acme Corp is not on the Apex plan."

// modelAnswers are the canned answers per step.
func modelAnswers() map[string]any {
	return map[string]any{
		"You extract knowledge": map[string]any{
			"mentions": []any{map[string]any{"text": "Acme Corp", "type": "account"},
				map[string]any{"text": "Summit", "type": "plan"}},
			"facts": []any{
				map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
					"object": "Summit", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
					"quote": "We are on the Summit plan.", "speaker": "Dana", "confidence": 0.9},
				map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
					"object": "Zenith", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
					"quote": "This sentence is not in the text.", "speaker": "", "confidence": 0.9}},
			"hints": []any{}},
		"Two candidate ontology elements": map[string]any{"verdict": "same", "confidence": 0.93},
		"Check one extracted fact":        map[string]any{"supported": true, "confidence": 0.88},
	}
}

// modelChunk is the test chunk.
func modelChunk(text string) Chunk {
	return Chunk{ID: "c1", DocID: "d1", End: utf8.RuneCountInString(text), Text: text, SourceType: "transcript"}
}

// TestModelExtractKeepsOnlyVerbatimQuotes drops a fact with an invented quote and locates the rest.
func TestModelExtractKeepsOnlyVerbatimQuotes(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ex, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Facts) != 1 || ex.Facts[0].Object != "Summit" {
		t.Fatalf("facts %+v", ex.Facts)
	}
	f := ex.Facts[0]
	if sl(modelText, f.Start, f.End) != "We are on the Summit plan." {
		t.Fatalf("span %d..%d", f.Start, f.End)
	}
	checkMentions(t, ex, "Acme Corp", "Summit")
	checkExtractCalls(t, g)
	if _, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if len(g.calls) != 2 || b.Usage().CacheHits != 2 {
		t.Fatalf("the same prompts were asked again: %d calls, %d hits", len(g.calls), b.Usage().CacheHits)
	}
}

// TestGuidanceReachesItsSteps tells the steps that read documents and build the ontology what people say, and nothing
// of it to the check of a fact.
func TestGuidanceReachesItsSteps(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ctx := kset.WithOverrides(context.Background(), &settingsv1.Settings{Guidance: &settingsv1.Guidance{
		Facts:    &settingsv1.Guide{Text: new("Note prices."), Replace: new(true)},
		Ontology: &settingsv1.Guide{Text: new("Keep it small.")}}})
	if _, err := b.Extract(ctx, modelChunk(modelText), &SchemaView{}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if s := g.calls[0].GetSystem(); !strings.Contains(s, "Note prices.") || strings.Contains(s, "Keep it small.") ||
		strings.Contains(s, "unnamed case of the business") || !strings.Contains(s, "- Name an entity by its name") {
		t.Errorf("reading was told %s", s)
	}
	n := len(g.calls)
	if _, _, err := b.SameConcept(ctx, ConceptCard{Label: "a"}, ConceptCard{Label: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Verify(ctx, &RawFact{Subject: "a"}, "a"); err != nil {
		t.Fatal(err)
	}
	if s := g.calls[n].GetSystem(); !strings.Contains(s, "Keep it small.") {
		t.Errorf("comparing was told %s", s)
	}
	if s := g.calls[n+1].GetSystem(); strings.Contains(s, "Note prices.") || strings.Contains(s, "Keep it small.") {
		t.Errorf("checking was told %s", s)
	}
}

// checkMentions fails unless an extraction mentions exactly the given names.
func checkMentions(t *testing.T, ex *Extraction, want ...string) {
	t.Helper()
	names := map[string]bool{}
	for _, m := range ex.Mentions {
		names[m.Text] = true
	}
	ok := len(names) == len(want)
	for _, w := range want {
		ok = ok && names[w]
	}
	if !ok {
		t.Fatalf("mentions %v", names)
	}
}

// checkExtractCalls fails unless the extract step asked the fast model with a schema, then gleaned once.
func checkExtractCalls(t *testing.T, g *fakeGen) {
	t.Helper()
	c := g.calls[0]
	if c.GetModel().GetModel() != "claude-haiku-5-5" || c.GetContext().GetStep() != "extract" ||
		c.GetOutputSchema() == nil {
		t.Fatalf("request %v", c)
	}
	if len(g.calls) != 2 || !strings.Contains(userText(g.calls[1]), "A first pass over this text already reported") {
		t.Fatalf("no gleaning pass: %d calls", len(g.calls))
	}
}

// TestModelSchemaStepsUseTheStrongModel resolves the judgement steps to their own default model.
func TestModelSchemaStepsUseTheStrongModel(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	v, c, err := b.SameConcept(context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"})
	if err != nil || v != "same" || c != 0.93 {
		t.Fatalf("%s %v %v", v, c, err)
	}
	if m := g.calls[len(g.calls)-1].GetModel().GetModel(); m != "claude-opus-5-5" {
		t.Fatalf("model %s", m)
	}
}

// TestModelRefusalDegradesToTheConservativeAnswer treats a refusal as no answer.
func TestModelRefusalDegradesToTheConservativeAnswer(t *testing.T) {
	g := &fakeGen{answers: modelAnswers(), stop: "refusal"}
	b := newModel(g, defaultModelConfig())
	ok, c, err := b.Verify(context.Background(), &RawFact{Subject: "a", Predicate: "p", Object: "b", HasObject: true},
		"text")
	if err != nil || ok || c != 0 {
		t.Fatalf("%v %v %v", ok, c, err)
	}
	if f := b.Failures(); len(f) != 1 || f[0]["stop_reason"] != "refusal" {
		t.Fatalf("failures %v", f)
	}
}

// TestModelTargetedExtractionListsThePairs puts the pairs of interest in the prompt.
func TestModelTargetedExtractionListsThePairs(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	_, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{},
		map[string]any{"focus_pairs": []any{[]any{"Acme Corp", "Summit"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(userText(g.calls[0]), `"Acme Corp" -> "Summit"`) {
		t.Fatal(userText(g.calls[0]))
	}
}

const timedText = "Sam: When did you move? Dana: We moved to the Summit plan. That was on the 14th of April. " +
	"Renewal is 3 March 2027."

// timedFact is a fact answer with valid-time fields.
func timedFact(kw map[string]any) map[string]any {
	f := map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
		"object": "Summit", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
		"quote": "We moved to the Summit plan.", "speaker": "Dana", "confidence": 0.9, "valid_from": "",
		"valid_to": "", "time_phrase": ""}
	maps.Copy(f, kw)
	return f
}

// extractTimed extracts the timed text with one canned fact.
func extractTimed(t *testing.T, fact map[string]any, validTime bool) (*Model, *fakeGen, *RawFact) {
	t.Helper()
	g := &fakeGen{answers: map[string]any{"You extract knowledge": map[string]any{"mentions": []any{},
		"facts": []any{fact}, "hints": []any{}}}}
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.ValidTime = 0, validTime
	b := newModel(g, cfg)
	ex, err := b.Extract(context.Background(), modelChunk(timedText), &SchemaView{},
		map[string]any{"date": "2026-06-09"})
	if err != nil || len(ex.Facts) != 1 {
		t.Fatalf("%v %v", ex, err)
	}
	return b, g, ex.Facts[0]
}

// TestModelKeepsAGroundedValidTime asks for valid time and keeps one said in the next sentence.
func TestModelKeepsAGroundedValidTime(t *testing.T) {
	b, g, f := extractTimed(t, timedFact(map[string]any{"valid_from": "2026-04-14",
		"time_phrase": "on the 14th of April"}), true)
	c := g.calls[0]
	if !strings.Contains(c.GetSystem(), "Valid time.") || !strings.Contains(userText(c), "dated 2026-06-09") {
		t.Fatal("no valid-time rule or date in the request")
	}
	fact := factSchema(c)
	if _, ok := fact["properties"].(map[string]any)["valid_from"]; !ok {
		t.Fatal("no valid_from in the schema")
	}
	if f.ValidFrom != "2026-04-14" || f.ValidTo != "" || f.TimePhrase != "on the 14th of April" {
		t.Fatalf("%+v", f)
	}
	if s := b.TimeStats(); len(s) != 1 || s["kept"] != 1 {
		t.Fatalf("time stats %v", s)
	}
}

// TestModelDropsAnUngroundedOrMalformedValidTime counts why each bad interval was dropped.
func TestModelDropsAnUngroundedOrMalformedValidTime(t *testing.T) {
	for _, c := range []struct {
		fields map[string]any
		why    string
	}{
		{map[string]any{"valid_from": "2026-04-14", "time_phrase": "in mid April"}, "no_phrase"},
		{map[string]any{"valid_from": "2026-04-14"}, "no_phrase"},
		{map[string]any{"valid_from": "April 14", "time_phrase": "on the 14th of April"}, "bad_date"},
		{map[string]any{"valid_from": "2026-04-14", "valid_to": "2026-04-01", "time_phrase": "on the 14th of April"},
			"empty_interval"},
		{map[string]any{"predicate": "renewal date", "object": "", "value": "3 March 2027", "datatype": "date",
			"quote": "Renewal is 3 March 2027.", "valid_from": "2027-03-03", "time_phrase": "3 March 2027"},
			"phrase_is_value"},
	} {
		b, _, f := extractTimed(t, timedFact(c.fields), true)
		if f.ValidFrom != "" || f.ValidTo != "" || f.TimePhrase != "" {
			t.Errorf("%s: kept %+v", c.why, f)
		}
		if s := b.TimeStats(); len(s) != 1 || s[c.why] != 1 {
			t.Errorf("%s: time stats %v", c.why, s)
		}
	}
}

// TestModelWithValidTimeOff leaves the valid-time rule and fields out of the request.
func TestModelWithValidTimeOff(t *testing.T) {
	_, g, f := extractTimed(t, timedFact(map[string]any{"valid_from": "2026-04-14",
		"time_phrase": "on the 14th of April"}), false)
	c := g.calls[0]
	if strings.Contains(c.GetSystem(), "Valid time.") || strings.Contains(c.GetSystem(), "{time}") {
		t.Fatal("valid-time rule in the request")
	}
	fact := factSchema(c)
	if _, ok := fact["properties"].(map[string]any)["valid_from"]; ok {
		t.Fatal("valid_from in the schema")
	}
	if f.ValidFrom != "" {
		t.Fatalf("%+v", f)
	}
}

// factSchema is the schema of one fact in a request's answer schema.
func factSchema(c *gatewayv1.GenerateRequest) map[string]any {
	props := c.GetOutputSchema().AsMap()["properties"].(map[string]any)
	return props["facts"].(map[string]any)["items"].(map[string]any)
}

// TestAgainSharesAnswersUntilSalted counts usage apart, reuses the answers, and asks again for a new salt.
func TestAgainSharesAnswersUntilSalted(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ctx, x, y := context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"}
	ask := func(be Backend) Usage {
		if _, _, err := be.SameConcept(ctx, x, y); err != nil {
			t.Fatal(err)
		}
		return be.Usage()
	}
	ask(b)
	if u := ask(b.Again("")); u.Calls != 0 || u.CacheHits != 1 || len(g.calls) != 1 {
		t.Errorf("the answer was not shared: %+v", u)
	}
	if u := ask(b.Again("seed1")); u.Calls != 1 || len(g.calls) != 2 || b.Usage().Calls != 1 {
		t.Errorf("a new salt did not ask again: %+v", u)
	}
}

// TestJudgeEntailment asks the judge's own model with the evidence and the fact.
func TestJudgeEntailment(t *testing.T) {
	g := &fakeGen{answers: map[string]any{"You are grading": map[string]any{"entailed": true, "reason": "stated"}}}
	b := newModel(g, defaultModelConfig())
	f := &RawFact{Subject: "Acme", Predicate: "uses", Object: "Summit", Status: "asserted"}
	ok, why, err := b.JudgeEntailment(context.Background(), f, "Acme uses Summit.")
	if err != nil || !ok || why != "stated" {
		t.Fatalf("%v %q %v", ok, why, err)
	}
	if c := g.calls[0]; c.GetModel().GetModel() != b.JudgeModel() || c.GetContext().GetStep() != "judge" ||
		!strings.Contains(userText(c), "Evidence:\nAcme uses Summit.\nFact: ") {
		t.Errorf("request %v", c)
	}
	g.answers = nil
	ok, why, err = b.JudgeEntailment(context.Background(), f, "other")
	if ok || why != "judge unavailable" || err != nil {
		t.Errorf("no answer: %v %q %v", ok, why, err)
	}
}

// wordyGen cuts off every answer that may have fewer tokens than it needs.
type wordyGen struct {
	fakeGen
	needs int32
}

// Generate answers as fakeGen does, cut off when there is too little room.
func (g *wordyGen) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out, err := g.fakeGen.Generate(ctx, req)
	if req.GetMaxTokens() < g.needs {
		out.StopReason = "max_tokens"
	}
	return out, err
}

// TestCutOffAnswerGetsMoreRoom asks once more with four times the room, and gives up when that is not enough.
func TestCutOffAnswerGetsMoreRoom(t *testing.T) {
	for needs, failures := range map[int32]int{20000: 0, 100000: 1} {
		g := &wordyGen{fakeGen: fakeGen{answers: modelAnswers()}, needs: needs}
		b := newModel(g, defaultModelConfig())
		ex, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if len(g.calls) < 2 || g.calls[1].GetMaxTokens() != 64000 || len(b.Failures()) != failures {
			t.Errorf("needs %d: %d calls, failures %v", needs, len(g.calls), b.Failures())
		}
		if failures == 0 && len(ex.Facts) != 1 {
			t.Errorf("facts %+v", ex.Facts)
		}
	}
}
