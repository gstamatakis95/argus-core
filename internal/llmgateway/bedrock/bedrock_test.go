// Tests of the Bedrock adapter against a fake runtime endpoint: Converse request fields from the model spec, tool
// uses, structured output, ConverseStream events, Titan and Cohere embeddings, throttling and SigV4 signing.

package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/smithy-go/eventstream"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter/adaptertest"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// fakeRuntime answers Bedrock runtime paths and records requests.
type fakeRuntime struct {
	paths  []string
	bodies []map[string]any
	auth   []string
	handle func(w http.ResponseWriter, path string, body map[string]any)
}

// ServeHTTP records the request and hands it to handle.
func (f *fakeRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.paths, f.bodies, f.auth = append(f.paths, r.URL.Path), append(f.bodies, body),
		append(f.auth, r.Header.Get("Authorization"))
	f.handle(w, r.URL.Path, body)
}

// serve starts a fake runtime and a provider with static credentials pointed at it.
func serve(t *testing.T, f *fakeRuntime) *Provider {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg := Config{Region: "eu-west-1", Endpoint: srv.URL, ModelPrefix: "global.anthropic.", EmbedDim: 256,
		Prices: adapter.ClaudePrices}
	p, err := New(context.Background(), cfg, awsconfig.WithCredentialsProvider(
		credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", "")))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const converseAnswer = `{"output":{"message":{"role":"assistant","content":[{"text":"Checking."},
{"toolUse":{"toolUseId":"tooluse_1","name":"search","input":{"query":"Acme","limit":2}}}]}},
"stopReason":"tool_use","usage":{"inputTokens":1000,"outputTokens":200,"totalTokens":1200,
"cacheReadInputTokens":300,"cacheWriteInputTokens":0},"metrics":{"latencyMs":420}}`

// TestConverse maps the spec onto Converse and reads a tool use, usage and cost.
func TestConverse(t *testing.T) {
	f := &fakeRuntime{handle: func(w http.ResponseWriter, _ string, _ map[string]any) {
		_, _ = io.WriteString(w, converseAnswer)
	}}
	p := serve(t, f)
	schema, _ := structpb.NewStruct(map[string]any{"type": "object"})
	resp, err := p.Generate(context.Background(), &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "fast", Effort: "high", MaxTokens: 900, Temperature: proto.Float64(0.5),
			ThinkingBudgetTokens: 1024},
		System:       "You extract knowledge",
		Messages:     []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{adapter.TextPart("hi")}}},
		Tools:        []*gatewayv1.Tool{{Name: "search", Description: "Search"}},
		OutputSchema: schema,
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.paths[0] != "/model/global.anthropic.claude-haiku-5-5/converse" ||
		!strings.HasPrefix(f.auth[0], "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") {
		t.Fatalf("path %s auth %s", f.paths[0], f.auth[0])
	}
	adaptertest.Expect(t, f.bodies[0], map[string]any{
		"inferenceConfig.maxTokens": 900, "inferenceConfig.temperature": 0.5, "outputConfig.effort": "high",
		"outputConfig.textFormat.type": "json_schema", "system.0.text": "You extract knowledge",
		"system.1.cachePoint.type": "default", "additionalModelRequestFields.thinking.budget_tokens": 1024,
		"toolConfig.tools.0.toolSpec.name": "search",
	})
	use := resp.GetContent()[1].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetName() != "search" ||
		use.GetInput().GetFields()["limit"].GetNumberValue() != 2 {
		t.Fatalf("resp %v", resp)
	}
	want := (1000*0.10 + 300*0.10*0.1 + 200*0.50) / 1e6
	if u := resp.GetUsage(); u.GetCacheReadTokens() != 300 || math.Abs(u.GetCostUsd()-want) > 1e-12 {
		t.Fatalf("usage %v", u)
	}
}

// TestThrottled is transient.
func TestThrottled(t *testing.T) {
	f := &fakeRuntime{handle: func(w http.ResponseWriter, _ string, _ map[string]any) {
		w.Header().Set("X-Amzn-Errortype", "ThrottlingException")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, `{"message":"Too many requests"}`)
	}}
	_, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) || len(f.paths) != 1 {
		t.Fatalf("want one transient try, got %v after %d", err, len(f.paths))
	}
}

// event encodes one event-stream message.
func event(t *testing.T, buf *bytes.Buffer, kind, payload string) {
	t.Helper()
	var h eventstream.Headers
	h.Set(":message-type", eventstream.StringValue("event"))
	h.Set(":event-type", eventstream.StringValue(kind))
	h.Set(":content-type", eventstream.StringValue("application/json"))
	msg := eventstream.Message{Headers: h, Payload: []byte(payload)}
	if err := eventstream.NewEncoder().Encode(buf, msg); err != nil {
		t.Fatal(err)
	}
}

// TestConverseStream folds events into deltas, a tool use and the whole answer.
func TestConverseStream(t *testing.T) {
	var buf bytes.Buffer
	event(t, &buf, "messageStart", `{"role":"assistant"}`)
	event(t, &buf, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`)
	event(t, &buf, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"lo"}}`)
	event(t, &buf, "contentBlockStop", `{"contentBlockIndex":0}`)
	event(t, &buf, "contentBlockStart",
		`{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"tu_1","name":"search"}}}`)
	event(t, &buf, "contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"q\":"}}}`)
	event(t, &buf, "contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"\"x\"}"}}}`)
	event(t, &buf, "contentBlockStop", `{"contentBlockIndex":1}`)
	event(t, &buf, "messageStop", `{"stopReason":"tool_use"}`)
	event(t, &buf, "metadata", `{"usage":{"inputTokens":10,"outputTokens":7,"totalTokens":17},`+
		`"metrics":{"latencyMs":5}}`)
	f := &fakeRuntime{handle: func(w http.ResponseWriter, _ string, _ map[string]any) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(buf.Bytes())
	}}
	var deltas string
	var use *gatewayv1.ToolUse
	var done *gatewayv1.GenerateResponse
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{
		Model: "claude-opus-5-5"}}, func(ev *gatewayv1.StreamEvent) error {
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
	if f.paths[0] != "/model/global.anthropic.claude-opus-5-5/converse-stream" || deltas != "Hello" ||
		use.GetInput().GetFields()["q"].GetStringValue() != "x" {
		t.Fatalf("path %s deltas %q use %v", f.paths[0], deltas, use)
	}
	if adapter.Text(done.GetContent()) != "Hello" || done.GetStopReason() != "tool_use" ||
		done.GetUsage().GetOutputTokens() != 7 || len(done.GetContent()) != 2 {
		t.Fatalf("done %v", done)
	}
}

// TestEmbed embeds with Titan v2 one text per call and with Cohere as a batch.
func TestEmbed(t *testing.T) {
	f := &fakeRuntime{handle: func(w http.ResponseWriter, path string, body map[string]any) {
		if strings.Contains(path, "cohere") {
			_, _ = io.WriteString(w, `{"id":"e1","embeddings":[[1,0],[0,1]],"texts":["a","b"],
				"response_type":"embeddings_floats"}`)
			return
		}
		_, _ = io.WriteString(w, `{"embedding":[0.6,0.8],"inputTextTokenCount":3}`)
	}}
	p := serve(t, f)
	out, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a", "b"},
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.paths) != 2 || f.paths[0] != "/model/amazon.titan-embed-text-v2:0/invoke" ||
		f.bodies[0]["inputText"] != "a" || f.bodies[0]["dimensions"] != 256.0 || out.GetUsage().GetInputTokens() != 6 {
		t.Fatalf("titan %v %v %v", f.paths, f.bodies, out)
	}
	out, err = p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a", "b"}, Purpose: "query",
		Model: &commonv1.ModelSpec{Model: "cohere.embed-multilingual-v3"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[2]["input_type"] != "search_query" || len(out.GetVectors()) != 2 ||
		out.GetVectors()[1].GetValues()[1] != 1 {
		t.Fatalf("cohere %v %v", f.bodies[2], out)
	}
}

// TestEmbedIgnoresChatEntries embeds with the embedding model when the map sends chat calls to another one.
func TestEmbedIgnoresChatEntries(t *testing.T) {
	f := &fakeRuntime{handle: func(w http.ResponseWriter, _ string, _ map[string]any) {
		_, _ = io.WriteString(w, `{"embedding":[0.6,0.8],"inputTextTokenCount":3}`)
	}}
	p := serve(t, f)
	p.cfg.Models = adapter.ParseModelMap("claude-haiku-5-5=amazon.nova-lite-v1:0;*=amazon.nova-lite-v1:0")
	_, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a"},
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil || f.paths[0] != "/model/amazon.titan-embed-text-v2:0/invoke" {
		t.Fatalf("%v %v", f.paths, err)
	}
}

// TestConverseStreamCut fails for a stream that ends before messageStop, and says what it has cost by then.
func TestConverseStreamCut(t *testing.T) {
	var buf bytes.Buffer
	event(t, &buf, "messageStart", `{"role":"assistant"}`)
	event(t, &buf, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello you"}}`)
	f := &fakeRuntime{handle: func(w http.ResponseWriter, _ string, _ map[string]any) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(buf.Bytes())
	}}
	var done *gatewayv1.GenerateResponse
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{System: "Be brief",
		Model: &commonv1.ModelSpec{Model: "claude-opus-5-5"}}, func(ev *gatewayv1.StreamEvent) error {
		if ev.GetDone() != nil {
			done = ev.GetDone()
		}
		return nil
	})
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) {
		t.Fatalf("want transient, got %v", err)
	}
	want := (2*4.0 + 3*20.0) / 1e6
	if u := done.GetUsage(); u.GetInputTokens() != 2 || u.GetOutputTokens() != 3 ||
		math.Abs(u.GetCostUsd()-want) > 1e-12 || done.GetStopReason() != adapter.Interrupted {
		t.Fatalf("done %v", done)
	}
}
