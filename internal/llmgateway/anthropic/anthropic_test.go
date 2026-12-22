// Tests of the Anthropic adapter against a fake Messages API: request fields from the model spec, tools, structured
// output, the refusal fallback, streaming, transient errors and cost.

package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter/adaptertest"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// fakeAPI records each request and answers with a fixed status, headers and body.
type fakeAPI struct {
	status  int
	header  map[string]string
	answer  string
	bodies  []map[string]any
	headers []http.Header
}

// ServeHTTP records the request and answers.
func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.bodies = append(f.bodies, body)
	f.headers = append(f.headers, r.Header.Clone())
	for k, v := range f.header {
		w.Header().Set(k, v)
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.answer)
}

// serve starts a fake API and a provider pointed at it.
func serve(t *testing.T, f *fakeAPI) *Provider {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return New(Config{BaseURL: srv.URL, APIKey: "test-key", Fallbacks: true, Client: srv.Client()})
}

const toolAnswer = `{"id":"msg_01","type":"message","role":"assistant","model":"claude-haiku-5-5",
"content":[{"type":"thinking","thinking":"","signature":"x"},{"type":"text","text":"Looking it up."},
{"type":"tool_use","id":"toolu_01","name":"search","input":{"query":"Acme plan","limit":3}}],
"stop_reason":"tool_use","stop_sequence":null,
"usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":500,"cache_creation_input_tokens":100}}`

// schema is a small output schema.
func schema(t *testing.T) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(map[string]any{"type": "object", "properties": map[string]any{
		"verdict": map[string]any{"type": "string"}}, "required": []any{"verdict"}, "additionalProperties": false})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSpecMapsOntoRequest checks model, effort, thinking budget, max tokens, temperature, system caching and tools.
func TestSpecMapsOntoRequest(t *testing.T) {
	f := &fakeAPI{answer: toolAnswer}
	p := serve(t, f)
	req := &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5", Effort: "high", MaxTokens: 1234,
			Temperature: proto.Float64(0.3), ThinkingBudgetTokens: 2048},
		System:   "You extract knowledge",
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{adapter.TextPart("hi")}}},
		Tools:    []*gatewayv1.Tool{{Name: "search", Description: "Search the graph", InputSchema: schema(t)}},
		Stop:     []string{"END"},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	adaptertest.Expect(t, f.bodies[0], map[string]any{
		"model": "claude-haiku-5-5", "max_tokens": 1234, "temperature": 0.3, "output_config.effort": "high",
		"thinking.type": "enabled", "thinking.budget_tokens": 2048, "system.0.text": "You extract knowledge",
		"system.0.cache_control.type": "ephemeral", "tools.0.name": "search", "tools.0.input_schema.type": "object",
		"stop_sequences.0": "END", "fallbacks": adaptertest.Absent,
	})
	if h := f.headers[0]; h.Get("x-api-key") != "test-key" || h.Get("anthropic-version") != "2023-06-01" ||
		h.Get("anthropic-beta") != "" {
		t.Fatalf("headers %v", h)
	}
	checkToolAnswer(t, resp)
}

// checkToolAnswer checks the answer to toolAnswer: the tool use, the cache tokens and the cost.
func checkToolAnswer(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[1].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "toolu_01" ||
		use.GetInput().GetFields()["limit"].GetNumberValue() != 3 || len(resp.GetContent()) != 2 {
		t.Fatalf("response %v", resp)
	}
	want := (1000*0.10 + 500*0.10*0.1 + 100*0.10*1.25 + 200*0.50) / 1e6
	if u := resp.GetUsage(); u.GetCacheReadTokens() != 500 || u.GetCacheWriteTokens() != 100 ||
		math.Abs(u.GetCostUsd()-want) > 1e-12 {
		t.Fatalf("usage %v, want cost %v", u, want)
	}
}

// TestDefaultsSendOnlyWhatIsSet mirrors the Python request: no temperature, thinking or tool choice by default.
func TestDefaultsSendOnlyWhatIsSet(t *testing.T) {
	f := &fakeAPI{answer: toolAnswer}
	p := serve(t, f)
	_, err := p.Generate(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "fast"}})
	if err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	for _, k := range []string{"temperature", "thinking", "tool_choice", "fallbacks", "output_config", "system"} {
		if _, ok := b[k]; ok {
			t.Errorf("%s sent by default: %v", k, b)
		}
	}
	if b["model"] != "claude-haiku-5-5" || b["max_tokens"] != 4096.0 {
		t.Fatalf("alias or default max tokens: %v", b)
	}
}

// TestStructuredOutputAndFallback checks the json_schema format, the parsed answer, and that Opus asks for the
// server-side refusal fallback as the Python backend does.
func TestStructuredOutputAndFallback(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-opus-5-5","content":[{"type":"text","text":"{\"verdict\":\"same\"}"}],
		"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`}
	p := serve(t, f)
	resp, err := p.Generate(context.Background(), &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "strong", Effort: "medium"}, OutputSchema: schema(t)})
	if err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	format := b["output_config"].(map[string]any)["format"].(map[string]any)
	if format["type"] != "json_schema" || format["schema"].(map[string]any)["required"] == nil {
		t.Fatalf("format %v", format)
	}
	if b["fallbacks"] != "default" || f.headers[0].Get("anthropic-beta") != fallbackBeta {
		t.Fatalf("fallback %v %v", b["fallbacks"], f.headers[0])
	}
	if resp.GetStructured().GetFields()["verdict"].GetStringValue() != "same" {
		t.Fatalf("structured %v", resp)
	}
	if want := (10*4.0 + 5*20.0) / 1e6; math.Abs(resp.GetUsage().GetCostUsd()-want) > 1e-12 {
		t.Fatalf("cost %v want %v", resp.GetUsage().GetCostUsd(), want)
	}
	_, _ = p.Generate(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "strong",
		Options: map[string]string{"fallbacks": "off"}}})
	if f.bodies[1]["fallbacks"] != nil {
		t.Fatal("fallbacks=off is honoured")
	}
}

// TestRefusalHasNoStructuredAnswer drops the structured answer of a refusal, as Python returns None.
func TestRefusalHasNoStructuredAnswer(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-haiku-5-5","content":[{"type":"text","text":"{}"}],
		"stop_reason":"refusal","usage":{"input_tokens":1,"output_tokens":1}}`}
	resp, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{OutputSchema: schema(t),
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil || resp.GetStructured() != nil || resp.GetStopReason() != "refusal" {
		t.Fatalf("%v %v", resp, err)
	}
}

// TestTransientErrors marks 429 and 529 transient with the upstream's Retry-After, 400 is not transient.
func TestTransientErrors(t *testing.T) {
	cases := []struct {
		status    int
		transient bool
		wait      time.Duration
	}{{429, true, 7 * time.Second}, {529, true, 0}, {400, false, 0}}
	for _, c := range cases {
		f := &fakeAPI{status: c.status, answer: `{"type":"error","error":{"type":"x","message":"y"}}`}
		if c.wait > 0 {
			f.header = map[string]string{"Retry-After": "7"}
		}
		_, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
		var tr *llmgateway.Transient
		if errors.As(err, &tr) != c.transient || (c.transient && tr.RetryAfter != c.wait) {
			t.Fatalf("status %d: %v", c.status, err)
		}
	}
}

// TestUnknownModelCostsTheMost assumes the most expensive price for an unknown model, as Python does.
func TestUnknownModelCostsTheMost(t *testing.T) {
	u := &gatewayv1.Usage{InputTokens: 1e6}
	adapter.ClaudePrices.Cost("claude-future-9", u, true)
	if u.GetCostUsd() != 8.0 {
		t.Fatalf("cost %v", u.GetCostUsd())
	}
}

// sse is a recorded-shape stream of the Messages API: text, a tool use with partial JSON, the final usage.
var sse = events(
	"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model`+
		`":"claude-haiku-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_to`+
		`kens":1,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}}`,
	"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	"ping", `{"type": "ping"}`,
	"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
	"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}`,
	"content_block_stop", `{"type":"content_block_stop","index":0}`,
	"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_9",`+
		`"name":"search","input":{}}}`,
	"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+
		`"{\"query\": \"Ac"}}`,
	"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+
		`"me\"}"}}`,
	"content_block_stop", `{"type":"content_block_stop","index":1}`,
	"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"`+
		`output_tokens":42}}`,
	"message_stop", `{"type":"message_stop"}`,
)

// events writes name and data pairs as server-sent events.
func events(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		b.WriteString("event: " + pairs[i] + "\ndata: " + pairs[i+1] + "\n\n")
	}
	return b.String()
}

// TestStream folds server-sent events into deltas, a tool use and the whole answer.
func TestStream(t *testing.T) {
	f := &fakeAPI{answer: sse, header: map[string]string{"Content-Type": "text/event-stream"}}
	p := serve(t, f)
	var deltas []string
	var uses []*gatewayv1.ToolUse
	var done *gatewayv1.GenerateResponse
	err := p.Stream(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "fast"}},
		func(ev *gatewayv1.StreamEvent) error {
			switch {
			case ev.GetTextDelta() != "":
				deltas = append(deltas, ev.GetTextDelta())
			case ev.GetToolUse() != nil:
				uses = append(uses, ev.GetToolUse())
			case ev.GetDone() != nil:
				done = ev.GetDone()
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["stream"] != true || len(deltas) != 2 || len(uses) != 1 ||
		uses[0].GetInput().GetFields()["query"].GetStringValue() != "Acme" {
		t.Fatalf("deltas %v uses %v", deltas, uses)
	}
	if adapter.Text(done.GetContent()) != "Hello world" || done.GetStopReason() != "tool_use" ||
		done.GetUsage().GetOutputTokens() != 42 || done.GetUsage().GetInputTokens() != 25 ||
		done.GetUsage().GetCacheReadTokens() != 10 || done.GetUsage().GetCostUsd() <= 0 {
		t.Fatalf("done %v", done)
	}
}

// TestStreamOverloaded turns an error event into a transient error.
func TestStreamOverloaded(t *testing.T) {
	f := &fakeAPI{answer: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"," +
		"\"message\":\"Overloaded\"}}\n\n"}
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) {
		t.Fatalf("want transient, got %v", err)
	}
}

// TestDecide answers a decision through structured output.
func TestDecide(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-haiku-5-5","content":[{"type":"text",
		"text":"{\"choice\":\"no\",\"rationale\":\"the text says otherwise\"}"}],"stop_reason":"end_turn",
		"usage":{"input_tokens":3,"output_tokens":4}}`}
	d, err := serve(t, f).Decide(context.Background(), &gatewayv1.DecideRequest{Question: "Is it so?",
		Options: []string{"yes", "no"}, OptionsHelp: map[string]string{"yes": "it is"}, Input: "It is not.",
		Model: &commonv1.ModelSpec{Model: "fast", Effort: "low"}})
	if err != nil || d.GetChoice() != "no" || d.GetRationale() == "" || d.GetProvider() != Name {
		t.Fatalf("%v %v", d, err)
	}
	adaptertest.Expect(t, f.bodies[0], map[string]any{
		"output_config.format.schema.properties.choice.enum": []any{"yes", "no"}})
}

// TestStreamCutReportsUsage says what a stream cost that broke off: the tokens reported by then, and an estimate of the
// text that was not counted yet.
func TestStreamCutReportsUsage(t *testing.T) {
	stop := strings.Index(sse, "event: message_stop")
	last := strings.Index(sse, "event: message_delta")
	for name, c := range map[string]struct {
		body string
		out  int32
	}{"before the final count": {sse[:last], 9}, "after it": {sse[:stop], 42}} {
		var done *gatewayv1.GenerateResponse
		err := serve(t, &fakeAPI{answer: c.body}).Stream(context.Background(), &gatewayv1.GenerateRequest{},
			func(ev *gatewayv1.StreamEvent) error {
				if ev.GetDone() != nil {
					done = ev.GetDone()
				}
				return nil
			})
		var tr *llmgateway.Transient
		if !errors.As(err, &tr) {
			t.Errorf("%s: want transient, got %v", name, err)
		}
		u := done.GetUsage()
		if u.GetInputTokens() != 25 || u.GetCacheReadTokens() != 10 || u.GetOutputTokens() != c.out ||
			u.GetCostUsd() <= 0 || done.GetStopReason() != adapter.Interrupted || len(done.GetContent()) > 0 {
			t.Errorf("%s: %v", name, done)
		}
	}
}
