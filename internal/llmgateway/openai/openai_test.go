// Tests of the OpenAI-compatible adapter against a fake server: request fields, tool calls and tool results,
// structured output, streaming with tool call fragments, embeddings and transient errors.

package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/adapter"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/adapter/adaptertest"
)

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

// serve starts a fake server and a provider on it.
func serve(t *testing.T, f *fakeServer) *Provider {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return New(Config{BaseURL: srv.URL + "/v1", APIKey: "k", SendEffort: true, Client: srv.Client(),
		Models: adapter.ModelMap{"*": "local-model"}, Prices: adapter.Prices{"local-model": {Input: 1, Output: 2}}})
}

const toolCompletion = `{"id":"chatcmpl-1","object":"chat.completion","model":"local-model","choices":[{"index":0,
"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",
"function":{"name":"search","arguments":"{\"query\":\"Acme\"}"}}]},"finish_reason":"tool_calls"}],
"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":40}}}`

// TestRequestAndToolCalls maps the spec and the conversation, and reads a tool call and cached tokens.
func TestRequestAndToolCalls(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": toolCompletion}}
	p := serve(t, f)
	input, _ := structpb.NewStruct(map[string]any{"query": "x"})
	req := &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5", Effort: "high", MaxTokens: 500,
			Temperature: proto.Float64(0)},
		System: "Be brief.",
		Messages: []*gatewayv1.Message{
			{Role: "user", Content: []*gatewayv1.ContentPart{adapter.TextPart("Find Acme")}},
			{Role: "assistant", Content: []*gatewayv1.ContentPart{adapter.ToolUsePart("call_0", "search", input)}},
			{Role: "user", Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolResult{
				ToolResult: &gatewayv1.ToolResult{ToolUseId: "call_0", Content: "nothing"}}}}},
		},
		Tools: []*gatewayv1.Tool{{Name: "search", Description: "Search"}},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	adaptertest.Expect(t, f.bodies[0], map[string]any{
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

// checkToolCall checks the answer to toolCompletion: the tool use, cached tokens and cost.
func checkToolCall(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[0].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "call_1" ||
		use.GetInput().GetFields()["query"].GetStringValue() != "Acme" {
		t.Fatalf("response %v", resp)
	}
	u := resp.GetUsage()
	if u.GetInputTokens() != 60 || u.GetCacheReadTokens() != 40 ||
		u.GetCostUsd() != (60*1+40*1*0.1+20*2)/1e6 {
		t.Fatalf("usage %v", u)
	}
}

// TestStructuredOutput sends a json_schema response format and parses the answer.
func TestStructuredOutput(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": `{"model":"local-model","choices":[{
		"message":{"role":"assistant","content":"{\"choice\":\"yes\",\"rationale\":\"r\"}"},"finish_reason":"stop"}]}`}}
	p := serve(t, f)
	d, err := p.Decide(context.Background(), &gatewayv1.DecideRequest{Options: []string{"yes", "no"}, Question: "?"})
	if err != nil || d.GetChoice() != "yes" {
		t.Fatalf("%v %v", d, err)
	}
	rf := f.bodies[0]["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["strict"] != true || js["schema"] == nil {
		t.Fatalf("response_format %v", rf)
	}
	if _, ok := f.bodies[0]["reasoning_effort"]; ok {
		t.Fatal("no effort is sent when the spec has none")
	}
}

// TestReportedCost takes the cost a server reports before the one from the price table, whole and streamed.
func TestReportedCost(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.0123}`
	const whole = `{"model":"local-model","choices":[{"message":{"content":"Hi"},"finish_reason":"stop"}],` +
		usage + `}`
	const streamed = `data: {"model":"local-model","choices":[{"delta":{"content":"Hi"},"finish_reason":"stop"}],` +
		usage + "}\n\ndata: [DONE]\n\n"
	req := &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "x"}}
	resp, err := serve(t, &fakeServer{answers: map[string]string{"/v1/chat/completions": whole}}).
		Generate(context.Background(), req)
	if err != nil || resp.GetUsage().GetCostUsd() != 0.0123 {
		t.Fatalf("whole: %v, %v", resp.GetUsage(), err)
	}
	var done *gatewayv1.GenerateResponse
	err = serve(t, &fakeServer{answers: map[string]string{"/v1/chat/completions": streamed}}).
		Stream(context.Background(), req, func(ev *gatewayv1.StreamEvent) error {
			if d := ev.GetDone(); d != nil {
				done = d
			}
			return nil
		})
	if err != nil || done.GetUsage().GetCostUsd() != 0.0123 {
		t.Fatalf("streamed: %v, %v", done.GetUsage(), err)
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

// TestStream folds chunks into deltas, a tool use and the whole answer with its usage.
func TestStream(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": streamBody}}
	var deltas string
	var done *gatewayv1.GenerateResponse
	var use *gatewayv1.ToolUse
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{}, func(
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

// TestEmbed embeds with the configured model when the spec names a chat model, keeping the server's order.
func TestEmbed(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/embeddings": `{"object":"list","model":"embedder","data":[
		{"object":"embedding","index":1,"embedding":[0,1]},{"object":"embedding","index":0,"embedding":[1,0]}],
		"usage":{"prompt_tokens":4,"total_tokens":4}}`}}
	p := serve(t, f)
	p.cfg.Models = nil
	p.cfg.EmbedModel = "embedder"
	out, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a", "b"},
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["model"] != "embedder" || out.GetVectors()[0].GetValues()[0] != 1 ||
		out.GetUsage().GetInputTokens() != 4 {
		t.Fatalf("%v %v", f.bodies[0], out)
	}
}

// TestRateLimited is transient with the server's Retry-After.
func TestRateLimited(t *testing.T) {
	f := &fakeServer{status: 429, answers: map[string]string{}}
	_, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) || tr.RetryAfter != 3*time.Second {
		t.Fatalf("%v", err)
	}
}

// TestEmbedIgnoresChatEntries embeds with the embedding model when the map sends chat calls to another one.
func TestEmbedIgnoresChatEntries(t *testing.T) {
	for _, models := range []adapter.ModelMap{{"claude-haiku-5-5": "gpt-4o-mini"}, {"*": "gpt-4o-mini"}} {
		f := &fakeServer{answers: map[string]string{"/v1/embeddings": `{"data":[{"index":0,"embedding":[1]}]}`}}
		p := serve(t, f)
		p.cfg.Models, p.cfg.EmbedModel = models, "embedder"
		_, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a"},
			Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
		if err != nil || f.bodies[0]["model"] != "embedder" {
			t.Errorf("%s: %v %v", models, f.bodies[0], err)
		}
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
		err := serve(t, f).Stream(context.Background(), req, adaptertest.NoAnswer(t))
		var tr *llmgateway.Transient
		if err == nil || errors.As(err, &tr) != c.transient {
			t.Errorf("%s: %v", c.name, err)
		}
		u := adaptertest.Used(err)
		if u.GetInputTokens() != c.in || u.GetOutputTokens() != c.out || (c.in > 0) != (u.GetCostUsd() > 0) {
			t.Errorf("%s: usage %v", c.name, u)
		}
	}
}

// TestStreamWithoutDone accepts a stream that gave a finish reason and then just ended.
func TestStreamWithoutDone(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": chunks(
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"error":null}`)}}
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}
