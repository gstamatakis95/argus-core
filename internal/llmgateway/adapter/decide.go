// Decide answered through generate: the options become an enum in a structured output schema, so any provider
// that does structured output can decide.

package adapter

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// decideSystem is the system prompt of a decision.
const decideSystem = "You make one decision. Read the question and the input, then choose exactly one of the " +
	"options, written exactly as given, and say briefly why. Answer as JSON."

// DecideVia answers a decision with one structured generate call of gen.
func DecideVia(ctx context.Context, gen llmgateway.Generator, req *gatewayv1.DecideRequest) (
	*gatewayv1.DecideResponse, error) {
	if len(req.GetOptions()) == 0 {
		return nil, fmt.Errorf("decide needs at least one option")
	}
	schema, err := decideSchema(req.GetOptions())
	if err != nil {
		return nil, err
	}
	g := &gatewayv1.GenerateRequest{Context: req.GetContext(), Model: req.GetModel(), System: decideSystem,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{TextPart(decidePrompt(
			req))}}},
		OutputSchema: schema, MaxTokens: req.GetModel().GetMaxTokens()}
	resp, err := gen.Generate(ctx, g)
	if err != nil {
		return nil, err
	}
	out := &gatewayv1.DecideResponse{Usage: resp.GetUsage(), Provider: resp.GetProvider()}
	if st := resp.GetStructured(); st != nil {
		out.Choice = st.GetFields()["choice"].GetStringValue()
		out.Rationale = st.GetFields()["rationale"].GetStringValue()
	}
	if out.Choice == "" {
		return nil, &llmgateway.BrokenStream{Usage: resp.GetUsage(),
			Err: fmt.Errorf("the model gave no choice (stop reason %s)", resp.GetStopReason())}
	}
	return out, nil
}

// decideSchema is the output schema of a decision.
func decideSchema(options []string) (*structpb.Struct, error) {
	enum := make([]any, len(options))
	for i, o := range options {
		enum[i] = o
	}
	return structpb.NewStruct(map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"choice", "rationale"},
		"properties": map[string]any{
			"choice":    map[string]any{"type": "string", "enum": enum},
			"rationale": map[string]any{"type": "string"},
		},
	})
}

// decidePrompt writes the question, the options with their meaning and the input.
func decidePrompt(req *gatewayv1.DecideRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Question: %s\n\nOptions:\n", req.GetQuestion())
	for _, o := range req.GetOptions() {
		if help := req.GetOptionsHelp()[o]; help != "" {
			fmt.Fprintf(&b, "- %s: %s\n", o, help)
		} else {
			fmt.Fprintf(&b, "- %s\n", o)
		}
	}
	if req.GetInput() != "" {
		fmt.Fprintf(&b, "\nInput:\n%s\n", req.GetInput())
	}
	return b.String()
}

// SortedKeys lists a map's keys in order.
func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
