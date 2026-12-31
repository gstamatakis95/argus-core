// Tests of the providers against stand-ins of their upstreams.

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
)

// Tests of the Anthropic adapter against a fake Messages API: request fields from the model spec, tools, structured
// output, the refusal fallback, streaming, transient errors and cost.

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
func serve(t *testing.T, f *fakeAPI) *Anthropic {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewAnthropic(Config{ProviderInfo: &gatewayv1.ProviderInfo{Url: srv.URL}, Key: Fixed("test-key"),
		Client: srv.Client()})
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
			Temperature: new(0.3), ThinkingBudgetTokens: 2048},
		System:   "You extract knowledge",
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{llmgateway.TextPart("hi")}}},
		Tools:    []*gatewayv1.Tool{{Name: "search", Description: "Search the graph", InputSchema: schema(t)}},
		Stop:     []string{"END"},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"model": "claude-haiku-5-5", "max_tokens": 1234, "temperature": 0.3, "output_config.effort": "high",
		"thinking.type": "enabled", "thinking.budget_tokens": 2048, "system.0.text": "You extract knowledge",
		"system.0.cache_control.type": "ephemeral", "tools.0.name": "search", "tools.0.input_schema.type": "object",
		"stop_sequences.0": "END", "fallbacks": porttest.Absent,
	})
	if h := f.headers[0]; h.Get("x-api-key") != "test-key" || h.Get("anthropic-version") != "2023-06-01" ||
		h.Get("anthropic-beta") != "" {
		t.Fatalf("headers %v", h)
	}
	checkToolAnswer(t, resp)
}

// checkToolAnswer checks the answer to toolAnswer: the tool use and the cache tokens.
func checkToolAnswer(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[1].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "toolu_01" ||
		use.GetInput().GetFields()["limit"].GetNumberValue() != 3 || len(resp.GetContent()) != 2 {
		t.Fatalf("response %v", resp)
	}
	if u := resp.GetUsage(); u.GetCacheReadTokens() != 500 || u.GetCacheWriteTokens() != 100 {
		t.Fatalf("usage %v", u)
	}
}

// TestRefusalHasNoStructuredAnswer drops the structured answer of a refusal, as the first version returns None.
func TestRefusalHasNoStructuredAnswer(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-haiku-5-5","content":[{"type":"text","text":"{}"}],
		"stop_reason":"refusal","usage":{"input_tokens":1,"output_tokens":1}}`}
	resp, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{OutputSchema: schema(t),
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil || resp.GetStructured() != nil || resp.GetStopReason() != "refusal" {
		t.Fatalf("%v %v", resp, err)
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

// TestStreamOverloaded turns an error event into a transient error.
func TestStreamOverloaded(t *testing.T) {
	f := &fakeAPI{answer: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"," +
		"\"message\":\"Overloaded\"}}\n\n"}
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if _, ok := errors.AsType[*llmgateway.Transient](err); !ok {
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
	if err != nil || d.GetChoice() != "no" || d.GetRationale() == "" || d.GetProvider() != config.Anthropic {
		t.Fatalf("%v %v", d, err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"output_config.format.schema.properties.choice.enum": []any{"yes", "no"}})
}

// TestStreamCutReportsUsage says what a stream cost that broke off: the tokens reported by then, and an estimate of
// the text that was not counted yet.
func TestStreamCutReportsUsage(t *testing.T) {
	before, _, _ := strings.Cut(sse, "event: message_stop")
	before0, _, _ := strings.Cut(sse, "event: message_delta")
	for name, c := range map[string]struct {
		body string
		out  int32
	}{"before the final count": {before0, 9}, "after it": {before, 42}} {
		err := serve(t, &fakeAPI{answer: c.body}).Stream(context.Background(), &gatewayv1.GenerateRequest{},
			porttest.NoAnswer(t))
		if _, ok := errors.AsType[*llmgateway.Transient](err); !ok {
			t.Errorf("%s: want transient, got %v", name, err)
		}
		u := porttest.Used(err)
		if u.GetInputTokens() != 25 || u.GetCacheReadTokens() != 10 || u.GetOutputTokens() != c.out {
			t.Errorf("%s: %v", name, u)
		}
	}
}

// Tests of the OpenAI-compatible adapter against a fake server: request fields, tool calls and tool results,
// structured output, streaming with tool call fragments, embeddings and transient errors.

// fakeServer answers each path with a fixed status and body, and records requests.
type fakeServer struct {
	status  int
	answers map[string]string
	paths   []string
	bodies  []map[string]any
	auth    []string
}

// ServeHTTP records the request and answers.
func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.paths, f.bodies, f.auth = append(f.paths, r.URL.Path), append(f.bodies, body),
		append(f.auth, r.Header.Get("Authorization"))
	if f.status != 0 {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.answers[r.URL.Path])
}

// openaiServe starts a fake server and a provider on it.
func openaiServe(t *testing.T, f *fakeServer) *OpenAI {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewOpenAI(Config{ProviderInfo: &gatewayv1.ProviderInfo{Url: srv.URL + "/v1"}, Key: Fixed("k"),
		Client: srv.Client()})
}

const toolCompletion = `{"id":"chatcmpl-1","object":"chat.completion","model":"local-model","choices":[{"index":0,
"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",
"function":{"name":"search","arguments":"{\"query\":\"Acme\"}"}}]},"finish_reason":"tool_calls"}],
"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":40}}}`

// TestRequestAndToolCalls maps the spec and the conversation, and reads a tool call and cached tokens.
func TestRequestAndToolCalls(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": toolCompletion}}
	p := openaiServe(t, f)
	input, _ := structpb.NewStruct(map[string]any{"query": "x"})
	req := &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "local-model", Effort: "high", MaxTokens: 500,
			Temperature: proto.Float64(0)},
		System: "Be brief.",
		Messages: []*gatewayv1.Message{
			{Role: "user", Content: []*gatewayv1.ContentPart{llmgateway.TextPart("Find Acme")}},
			{Role: "assistant", Content: []*gatewayv1.ContentPart{llmgateway.ToolUsePart("call_0", "search", input)}},
			{Role: "user", Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolResult{
				ToolResult: &gatewayv1.ToolResult{ToolUseId: "call_0", Content: "nothing"}}}}},
		},
		Tools: []*gatewayv1.Tool{{Name: "search", Description: "Search"}},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"model": "local-model", "max_tokens": 500, "reasoning_effort": "high", "temperature": 0.0,
		"messages.0.role": "system", "messages.1.content": "Find Acme", "messages.2.tool_calls.0.id": "call_0",
		"messages.3.role": "tool", "messages.3.tool_call_id": "call_0", "tools.0.function.name": "search",
		"tools.0.function.parameters.type": "object",
	})
	if f.auth[0] != "Bearer k" {
		t.Fatalf("auth %q", f.auth[0])
	}
	checkToolCall(t, resp)
}

// checkToolCall checks the answer to toolCompletion: the tool use and cached tokens.
func checkToolCall(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[0].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "call_1" ||
		use.GetInput().GetFields()["query"].GetStringValue() != "Acme" {
		t.Fatalf("response %v", resp)
	}
	u := resp.GetUsage()
	if u.GetInputTokens() != 60 || u.GetCacheReadTokens() != 40 {
		t.Fatalf("usage %v", u)
	}
}

// streamBody is a recorded-shape chat completions stream: text, a tool call in fragments, then usage.
var streamBody = chunks(
	`{"model":"local-model","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}`+
		`]}`,
	`{"model":"local-model","choices":[{"index":0,"delta":{"content":"lo"}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_7","type":"function","`+
		`function":{"name":"search","arguments":"{\"q\":"}}]}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}`+
		`}]}}]}`,
	`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`,
	`[DONE]`,
)

// chunks writes each piece of data as a server-sent event.
func chunks(data ...string) string {
	var b strings.Builder
	for _, d := range data {
		b.WriteString("data: " + d + "\n\n")
	}
	return b.String()
}

// TestOpenaiStream folds chunks into deltas, a tool use and the whole answer with its usage.
func TestOpenaiStream(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": streamBody}}
	var deltas string
	var done *gatewayv1.GenerateResponse
	var use *gatewayv1.ToolUse
	err := openaiServe(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{}, func(
		ev *gatewayv1.StreamEvent) error {
		deltas += ev.GetTextDelta()
		if ev.GetToolUse() != nil {
			use = ev.GetToolUse()
		}
		if ev.GetDone() != nil {
			done = ev.GetDone()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["stream"] != true || f.bodies[0]["stream_options"].(map[string]any)["include_usage"] != true {
		t.Fatalf("body %v", f.bodies[0])
	}
	if deltas != "Hello" || use.GetInput().GetFields()["q"].GetStringValue() != "x" ||
		done.GetStopReason() != "tool_use" || done.GetUsage().GetOutputTokens() != 6 {
		t.Fatalf("deltas %q use %v done %v", deltas, use, done)
	}
}

// TestRateLimited is transient with the server's Retry-After.
func TestRateLimited(t *testing.T) {
	f := &fakeServer{status: 429, answers: map[string]string{}}
	_, err := openaiServe(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) || tr.RetryAfter != 3*time.Second {
		t.Fatalf("%v", err)
	}
}

// TestStreamCut fails for a stream that ends early or carries an error, and says what it has cost by then.
func TestStreamCut(t *testing.T) {
	const half = `{"model":"local-model","choices":[{"delta":{"content":"half an ans"}}]}`
	const usage = `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`
	cases := []struct {
		name      string
		body      string
		transient bool
		in, out   int32
	}{
		{"cut", chunks(half), true, 2, 3},
		{"cut after the usage", chunks(half, usage), true, 12, 6},
		{"error", chunks(half, `{"error":{"message":"overloaded","code":502}}`), true, 2, 3},
		{"error as text", chunks(half, `{"error":"overloaded"}`), true, 2, 3},
		{"refused", chunks(half, `{"error":{"message":"bad","type":"invalid_request_error"}}`), false, 2, 3},
		{"unreadable", chunks(half, `{`), false, 2, 3},
		{"error at once", chunks(`{"error":{"message":"overloaded"}}`), true, 0, 0},
		{"nothing", "", true, 0, 0},
	}
	req := &gatewayv1.GenerateRequest{System: "Be brief"}
	for _, c := range cases {
		f := &fakeServer{answers: map[string]string{"/v1/chat/completions": c.body}}
		err := openaiServe(t, f).Stream(context.Background(), req, porttest.NoAnswer(t))
		var tr *llmgateway.Transient
		if err == nil || errors.As(err, &tr) != c.transient {
			t.Errorf("%s: %v", c.name, err)
		}
		u := porttest.Used(err)
		if u.GetInputTokens() != c.in || u.GetOutputTokens() != c.out {
			t.Errorf("%s: usage %v", c.name, u)
		}
	}
}

// TestStreamWithoutDone accepts a stream that gave a finish reason and then just ended.
func TestStreamWithoutDone(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": chunks(
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"error":null}`)}}
	err := openaiServe(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}

// Every provider answers the questions of porttest.Model alike, each on a stand-in of its upstream.

// filled is a value that a JSON schema allows: the first of the choices, and a word for a text.
func filled(schema map[string]any) any {
	if all, ok := schema["enum"].([]any); ok {
		return all[0]
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		out := map[string]any{}
		for k, v := range props {
			out[k] = filled(v.(map[string]any))
		}
		return out
	}
	return "hello"
}

// textFor is what a stand-in writes: a value of the schema, or a greeting.
func textFor(schema any) string {
	if m, ok := schema.(map[string]any); ok {
		out, _ := json.Marshal(filled(m))
		return string(out)
	}
	return "hello there"
}

// within reads a value inside a decoded body.
func within(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

// anthropic stands in for the Anthropic API.
func anthropic(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	text := textFor(within(body, "output_config", "format", "schema"))
	said, _ := json.Marshal(text)
	if body["stream"] == true {
		_, _ = io.WriteString(w, events(
			"message_start", `{"type": "message_start", `+
				`"message": {"model": "claude-haiku-5-5", "usage": {"input_tokens": 9}}}`,
			"content_block_start", `{"type": "content_block_start", `+
				`"index": 0, "content_block": {"type": "text", "text": ""}}`,
			"content_block_delta", `{"type": "content_block_delta", `+
				`"index": 0, "delta": {"type": "text_delta", "text": `+string(said)+`}}`,
			"content_block_stop", `{"type": "content_block_stop", "index": 0}`,
			"message_delta", `{"type": "message_delta", `+
				`"delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 3}}`,
			"message_stop", `{"type": "message_stop"}`))
		return
	}
	_, _ = io.WriteString(w, `{"model": "claude-haiku-5-5", "content": [{"type": "text", "text": `+string(said)+
		`}], "stop_reason": "end_turn", "usage": {"input_tokens": 9, "output_tokens": 3}}`)
}

// vectors answers a request for vectors with the length of each text.
func vectors(texts []any) (out []map[string]any) {
	for i, t := range texts {
		out = append(out, map[string]any{"index": i, "embedding": []int{len(t.(string)), 1}})
	}
	return out
}

// chatty stands in for a server that speaks as OpenAI does.
func chatty(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	text := textFor(within(body, "response_format", "json_schema", "schema"))
	said, _ := json.Marshal(text)
	switch r.URL.Path {
	case "/embeddings":
		texts, _ := body["input"].([]any)
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "vendor/embed", "data": vectors(texts),
			"usage": map[string]any{"prompt_tokens": 4}})
	case "/chat/completions":
		if body["stream"] == true {
			_, _ = io.WriteString(w, chunks(`{"model": "vendor/large", "choices": [{"delta": {"content": `+
				string(said)+`}, "finish_reason": "stop"}]}`,
				`{"choices": [], "usage": {"prompt_tokens": 9, "completion_tokens": 3}}`, "[DONE]"))
			return
		}
		_, _ = io.WriteString(w, `{"model": "vendor/large", "choices": [{"message": {"content": `+string(said)+
			`}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 9, "completion_tokens": 3}}`)
	default:
		http.NotFound(w, r)
	}
}

// custom stands in for an upstream of the kind http.
func custom(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	use := map[string]any{"input_tokens": 9, "output_tokens": 3, "cost_usd": 0.01}
	out := map[string]any{"model": "small", "usage": use}
	switch r.URL.Path {
	case "/chat":
		out["text"] = "hello there"
		if form, ok := body["schema"].(map[string]any); ok {
			out["structured"] = filled(form)
		}
	case "/embed":
		var all [][]float32
		for _, t := range body["texts"].([]any) {
			all = append(all, []float32{float32(len(t.(string))), 1})
		}
		out["vectors"] = all
	case "/decide":
		out["choice"] = body["options"].([]any)[0]
	}
	_ = json.NewEncoder(w).Encode(out)
}

// mine is the smallest provider there can be, as the guide shows it.
type mine struct{}

// Info names it.
func (mine) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "mine", Models: []*gatewayv1.Model{{Id: "small"}}}
}

// Generate greets.
func (mine) Generate(ctx context.Context, _ *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(`{"choice": "yes"}`)},
		Structured: llmgateway.JSONStruct([]byte(`{"choice": "yes"}`)), Provider: "mine", StopReason: "end_turn",
		Usage: &gatewayv1.Usage{InputTokens: 9, OutputTokens: 3}}, ctx.Err()
}

// at serves a stand-in for the test.
func at(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// plugin serves a provider as a plug-in and dials it.
func plugin(t *testing.T, p llmgateway.Provider) llmgateway.Provider {
	t.Helper()
	srv := rpc.NewServer(nil)
	srv.Mount(Calls(p)...)
	out, err := llmgateway.DialPlugin(t.Context(), nil, at(t, srv.Mux.ServeHTTP))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestEveryProvider asks each provider the same questions.
func TestEveryProvider(t *testing.T) {
	of := func(h http.HandlerFunc) Config {
		return Config{ProviderInfo: &gatewayv1.ProviderInfo{Url: at(t, h), Models: []*gatewayv1.Model{{Id: "small"},
			{Id: "vectors", Embeds: true}}}, Key: Fixed("k")}
	}
	router := NewOpenRouter(of(chatty))
	for name, p := range map[string]llmgateway.Provider{
		"anthropic":            NewAnthropic(of(anthropic)),
		"openai":               NewOpenAI(of(chatty)),
		"openrouter":           router,
		"http":                 NewHTTPJSON(of(custom)),
		"hash":                 NewHash(8),
		"mine":                 mine{},
		"a plug-in":            plugin(t, router),
		"a plug-in, no models": plugin(t, mine{}),
	} {
		t.Run(name, func(t *testing.T) { porttest.Model(t, p) })
	}
}

// Tests of what can be registered, and what becomes of it.

// TestARegistrationIsChecked refuses what cannot work, in words that name the provider and the model.
func TestARegistrationIsChecked(t *testing.T) {
	good := func() *gatewayv1.ProviderInfo {
		return &gatewayv1.ProviderInfo{Name: "work-key", Kind: config.OpenAI, Models: []*gatewayv1.Model{
			{Id: "m", StandsFor: []string{"fast"}}, {Id: "m", Name: "m-careful", Effort: "high"}}}
	}
	if err := Check(good()); err != nil {
		t.Fatal(err)
	}
	for want, spoil := range map[string]func(p *gatewayv1.ProviderInfo){
		"no kind of provider":         func(p *gatewayv1.ProviderInfo) { p.Kind = "openia" },
		"small letters":               func(p *gatewayv1.ProviderInfo) { p.Name = "Work Key" },
		"the name hash is taken":      func(p *gatewayv1.ProviderInfo) { p.Name = "hash" },
		"needs a url":                 func(p *gatewayv1.ProviderInfo) { p.Kind = config.HTTP },
		"a limit of work-key":         func(p *gatewayv1.ProviderInfo) { p.RequestsPerMinute = -1 },
		"needs the models":            func(p *gatewayv1.ProviderInfo) { p.Models = nil },
		"two models are called":       func(p *gatewayv1.ProviderInfo) { p.Models[1].Name = "" },
		"needs an id":                 func(p *gatewayv1.ProviderInfo) { p.Models[0].Id = "" },
		"cannot be called like":       func(p *gatewayv1.ProviderInfo) { p.Models[0].Name = "strong" },
		`has the effort "much"`:       func(p *gatewayv1.ProviderInfo) { p.Models[0].Effort = "much" },
		"has a number below 0":        func(p *gatewayv1.ProviderInfo) { p.Models[0].InputUsd = math.NaN() },
		`cannot stand for "biggest"`:  func(p *gatewayv1.ProviderInfo) { p.Models[0].StandsFor = []string{"biggest"} },
		"more than 500 characters":    func(p *gatewayv1.ProviderInfo) { p.Models[0].Name = strings.Repeat("x", 501) },
		"has more than 100 models":    func(p *gatewayv1.ProviderInfo) { p.Models = make([]*gatewayv1.Model, 101) },
		"the url of work-key is too ": func(p *gatewayv1.ProviderInfo) { p.Url = strings.Repeat("x", 501) },
	} {
		p := good()
		spoil(p)
		if err := Check(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// TestClaudeModelsAreKnown registers none and has all of them, or some with what everybody knows of them. What the
// registration says stays.
func TestClaudeModelsAreKnown(t *testing.T) {
	of := func(kind string, models ...*gatewayv1.Model) []*gatewayv1.Model {
		return Known(&gatewayv1.ProviderInfo{Kind: kind, Models: models}).Models
	}
	if all := of(config.Anthropic); len(all) != len(claude) || all[0] == claude[0] || of(config.OpenAI) != nil {
		t.Errorf("without models: %v", all)
	}
	first := &gatewayv1.Model{Id: "claude-opus-5-5-20260901", InputUsd: 1, StandsFor: []string{"fast"}}
	got := of(config.Anthropic, first,
		&gatewayv1.Model{Id: "claude-fable-5-2", Effort: "max", AnswerTokens: 9}, &gatewayv1.Model{Id: "claude-new"})
	if m := got[0]; m.Id != "claude-opus-5-5-20260901" || m.InputUsd != 1 || m.OutputUsd != 20 {
		t.Errorf("the first: %v", m)
	}
	if m := got[1]; m.Effort != "max" || m.AnswerTokens != 9 || m.OutputUsd != 40 || len(m.StandsFor) > 0 {
		t.Errorf("the second: %v", m)
	}
	if m := got[2]; m.OutputUsd != 0 {
		t.Errorf("nobody knows the third: %v", m)
	}
	if m := of(config.OpenAI, &gatewayv1.Model{Id: "claude-opus-5-5"})[0]; m.OutputUsd != 0 {
		t.Errorf("the price of Anthropic for another company: %v", m)
	}
}

// TestClaudeBehindAGateway knows a Claude model whose id has something before it.
func TestClaudeBehindAGateway(t *testing.T) {
	for _, id := range []string{"argus/claude-opus-5-5", "eu.anthropic.claude-opus-5-5"} {
		p := Known(&gatewayv1.ProviderInfo{Kind: config.Anthropic, Models: []*gatewayv1.Model{{Id: id}}})
		if m := p.Models[0]; m.Id != id || m.OutputUsd != 20 {
			t.Errorf("%s: %v", id, m)
		}
	}
}

// TestManyOfOneKind opens two accounts of one company from the settings. Each sends its own key and answers under its
// own name.
func TestManyOfOneKind(t *testing.T) {
	api := &fakeAPI{answer: `{"model": "claude-haiku-5-5", "content": [], "usage": {}}`}
	srv := httptest.NewServer(api)
	defer srv.Close()
	account := func(name, key string) config.Provider {
		return config.Provider{ProviderInfo: &gatewayv1.ProviderInfo{Name: name, Kind: config.Anthropic, Url: srv.URL},
			Key: key}
	}
	all, err := Configured(t.Context(), config.Models{Providers: []config.Provider{account("team", "k1"),
		account("batch", "k2")}})
	if err != nil || len(all) != 3 || all[0].Info().GetName() != llmgateway.HashProvider {
		t.Fatal(all, err)
	}
	for i, p := range all[1:] {
		out, err := p.(llmgateway.Generator).Generate(t.Context(), &gatewayv1.GenerateRequest{})
		if want := []string{"team", "batch"}[i]; err != nil || out.GetProvider() != want || !p.Info().GetHasKey() ||
			api.headers[i].Get("X-Api-Key") != []string{"k1", "k2"}[i] {
			t.Errorf("%s: %v %v with %v", want, out, err, api.headers[i])
		}
	}
	if _, err := Configured(t.Context(), config.Models{Providers: []config.Provider{{
		ProviderInfo: &gatewayv1.ProviderInfo{Name: "x", Kind: config.OpenAI}}}}); err == nil {
		t.Error("a provider without models was opened")
	}
}

// TestAPluginIsAskedOnce describes itself when it is registered, with its key, and not when that is known already.
func TestAPluginIsAskedOnce(t *testing.T) {
	var asked []string
	srv := rpc.NewServer(nil)
	srv.Mount(Calls(mine{})...)
	url := at(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]+" "+r.Header.Get("Authorization"))
		srv.Mux.ServeHTTP(w, r)
	})
	c := Config{ProviderInfo: &gatewayv1.ProviderInfo{Name: "local", Kind: config.Plugin, Url: url}, Key: Fixed("k"),
		Client: http.DefaultClient}
	p, err := Open(t.Context(), c)
	if err != nil || p.Info().GetName() != "local" || p.Info().GetModels()[0].GetId() != "small" {
		t.Fatal(p, err)
	}
	c.ProviderInfo = p.Info()
	if p, err = Open(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := p.(llmgateway.Generator).Generate(t.Context(), &gatewayv1.GenerateRequest{}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Describe Bearer k", "Generate Bearer k"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q", asked)
	}
	c.ProviderInfo = &gatewayv1.ProviderInfo{Name: "gone", Kind: config.Plugin, Url: at(t, http.NotFound)}
	if _, err := Open(t.Context(), c); err == nil {
		t.Error("a plug-in that does not answer was registered")
	}
}
