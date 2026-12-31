// Command llm-plugin is an example out-of-process LLM provider written in Go. It serves
// argus.llmgateway.v1.ProviderService with ports/llmgateway/providers.Serve: generate repeats the last user message
// (streamed word by word), embed uses the hashing embedder and decide picks the option that shares the most words
// with the input. Replace the methods with calls to a real upstream. The server, the capability list and the
// error codes come from providers.Serve.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
)

// echo is the example provider.
type echo struct {
	emb *textutil.LabelEmbedder
}

// Info names the provider. The capabilities are found from the methods it implements.
func (e echo) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "echo", Version: "0.1.0", Models: []*gatewayv1.Model{{Id: "echo-1",
		Name: "Echo", Description: "Says what it was told", ContextTokens: 100_000, AnswerTokens: 100_000}}}
}

// lastText is the text of the last message of a request.
func lastText(req *gatewayv1.GenerateRequest) string {
	msgs := req.GetMessages()
	if len(msgs) == 0 {
		return ""
	}
	return llmgateway.TextOf(msgs[len(msgs)-1].GetContent())
}

// Generate repeats the last message.
func (e echo) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	text := lastText(req)
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(text)},
		Structured: inForm(req, text), StopReason: "end_turn", Model: "echo-1", Provider: "echo",
		Usage: &gatewayv1.Usage{InputTokens: int32(len(strings.Fields(text)))}}, nil
}

// inForm answers in the form that a request asks for: the first of the choices of each field, or else the text. A real
// model gets the schema and fills it in itself.
func inForm(req *gatewayv1.GenerateRequest, text string) *structpb.Struct {
	if req.GetOutputSchema() == nil {
		return nil
	}
	fields, _ := llmgateway.StructMap(req.GetOutputSchema())["properties"].(map[string]any)
	for name, about := range fields {
		fields[name] = text
		if m, ok := about.(map[string]any); ok {
			if choices, ok := m["enum"].([]any); ok && len(choices) > 0 {
				fields[name] = choices[0]
			}
		}
	}
	return llmgateway.MapStruct(fields)
}

// Stream repeats the last message word by word, then sends the whole answer.
func (e echo) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	for i, w := range strings.Fields(lastText(req)) {
		if i > 0 {
			w = " " + w
		}
		if err := emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: w}}); err != nil {
			return err
		}
	}
	done, err := e.Generate(ctx, req)
	if err != nil {
		return err
	}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: done}})
}

// Embed embeds with the hashing embedder.
func (e echo) Embed(_ context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{Model: e.emb.Version(), Provider: "echo"}
	for _, t := range req.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: e.emb.Embed(t)})
	}
	return out, nil
}

// Decide picks the option with the most words in common with the input.
func (e echo) Decide(_ context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	words := map[string]bool{}
	for w := range strings.FieldsSeq(strings.ToLower(req.GetInput())) {
		words[w] = true
	}
	out := &gatewayv1.DecideResponse{Provider: "echo", Scores: map[string]float64{}}
	best := -1.0
	for _, o := range req.GetOptions() {
		score := 0.0
		for w := range strings.FieldsSeq(strings.ToLower(o)) {
			if words[w] {
				score++
			}
		}
		out.Scores[o] = score
		if score > best {
			out.Choice, best = o, score
		}
	}
	return out, nil
}

// main serves the plug-in until it is told to stop.
func main() {
	addr := flag.String("addr", "127.0.0.1:9090", "address to serve on")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("llm plug-in serving", "addr", *addr)
	if err := providers.Serve(ctx, *addr, echo{emb: textutil.NewLabelEmbedder(256)}); err != nil {
		slog.Error("llm plug-in failed", "err", err)
		stop()
		os.Exit(1)
	}
}
