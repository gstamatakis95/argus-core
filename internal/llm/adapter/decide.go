// Decide answered through generate: the options become an enum in a structured output schema, so any provider
// that does structured output can decide.

package adapter

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/ports/llm"
)

// decideSystem is the system prompt of a decision.
const decideSystem = "You make one decision. Read the question and the input, then choose exactly one of the " +
	"options, written exactly as given, and say briefly why. Answer as JSON."

// DecideVia answers a decision with one structured generate call of gen.
func DecideVia(ctx context.Context, gen llm.Generator, req *llmv1.DecideRequest) (*llmv1.DecideResponse, error) {
	if len(req.GetOptions()) == 0 {
		return nil, fmt.Errorf("decide needs at least one option")
	}
	schema, err := decideSchema(req.GetOptions())
	if err != nil {
		return nil, err
	}
	g := &llmv1.GenerateRequest{Context: req.GetContext(), Model: req.GetModel(), System: decideSystem,
		Messages:     []*llmv1.Message{{Role: "user", Content: []*llmv1.ContentPart{TextPart(decidePrompt(req))}}},
		OutputSchema: schema, MaxTokens: req.GetModel().GetMaxTokens()}
	resp, err := gen.Generate(ctx, g)
	if err != nil {
		return nil, err
	}
	out := &llmv1.DecideResponse{Usage: resp.GetUsage(), Provider: resp.GetProvider()}
	if st := resp.GetStructured(); st != nil {
		out.Choice = st.GetFields()["choice"].GetStringValue()
		out.Rationale = st.GetFields()["rationale"].GetStringValue()
	}
	if out.Choice == "" {
		return nil, fmt.Errorf("the model gave no choice (stop reason %s)", resp.GetStopReason())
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
func decidePrompt(req *llmv1.DecideRequest) string {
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
