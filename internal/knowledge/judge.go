// The model steps of the knowledge passes: does a newer fact end an older one, and the sentences of a summary.
// llmJudge asks them of the LLM port with structured output. Every call resolves its model from the request's
// Models for its step (contradict, summarize), so a caller can pick, say, Opus with effort high.

package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Judge is a backend for the model steps.
type Judge interface {
	Name() string
	Contradicts(ctx context.Context, models *commonv1.Models, newF, oldF FactCard) (string, float64, error)
	Summarize(ctx context.Context, models *commonv1.Models, entity map[string]any,
		facts []map[string]any) ([]Drafted, error)
}

// Drafted is one sentence a backend wrote, with the ids of the facts it restates.
type Drafted struct {
	Text    string   `json:"text"`
	FactIDs []string `json:"fact_ids"`
}

// llmJudge asks the LLM port.
type llmJudge struct {
	Gen llmgateway.Generator
}

// Name names the backend in summaries it wrote.
func (j llmJudge) Name() string {
	return "llm"
}

// StepPrompt is the prompt of a model step of this package, with what people say about it.
func StepPrompt(ctx context.Context, step string) guidance.Prompt {
	switch step {
	case "contradict":
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("knowledge/contradict", "changes",
			guidance.Standard(ctx, guidance.Changes)), guidance.Changes),
			Message: prompts.Form("knowledge/contradict_message")}
	case "summarize":
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("knowledge/summarize", "summaries",
			guidance.Standard(ctx, guidance.Summaries)), guidance.Summaries),
			Message: prompts.Form("knowledge/summarize_message")}
	}
	return guidance.Prompt{}
}

// Contradicts asks whether the newer fact ends the older one.
func (j llmJudge) Contradicts(ctx context.Context, models *commonv1.Models, newF, oldF FactCard) (string, float64,
	error) {
	show := func(f FactCard) string {
		return promptObject([]kv{{"subject", f.Subject}, {"property", f.Property}, {"value", f.Value},
			{"date", loose.OrNil(f.Date)}, {"quotes", stringsAny(f.Quotes)}})
	}
	schema := objSchema(map[string]any{"verdict": map[string]any{"type": "string",
		"enum": []any{"contradicts", "compatible"}}, "confidence": map[string]any{"type": "number"}},
		"verdict", "confidence")
	out, err := j.call(ctx, models, "contradict", StepPrompt(ctx, "contradict").System,
		prompts.Fill("knowledge/contradict_message", "newer", show(newF), "older", show(oldF)), schema)
	if err != nil || out == nil {
		return "compatible", 0, err
	}
	v, _ := out["verdict"].(string)
	c, _ := out["confidence"].(float64)
	return v, c, nil
}

// Summarize asks for the sentences of a summary.
func (j llmJudge) Summarize(ctx context.Context, models *commonv1.Models, entity map[string]any,
	facts []map[string]any) ([]Drafted, error) {
	lines := make([]string, len(facts))
	for i, f := range facts {
		lines[i] = promptObject([]kv{{"id", f["id"]}, {"property", f["property"]}, {"direction", f["direction"]},
			{"other", f["other"]}, {"assertion_status", f["assertion_status"]}, {"ended", f["ended"]},
			{"valid_from", f["valid_from"]}, {"valid_to", f["valid_to"]}, {"quotes", f["quotes"]}})
	}
	sentence := objSchema(map[string]any{"text": map[string]any{"type": "string"},
		"fact_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "text", "fact_ids")
	schema := objSchema(map[string]any{"sentences": map[string]any{"type": "array", "items": sentence}}, "sentences")
	user := prompts.Fill("knowledge/summarize_message", "name", loose.Show(entity["name"]), "class",
		loose.Show(entity["class"]), "facts", strings.Join(lines, "\n"))
	out, err := j.call(ctx, models, "summarize", StepPrompt(ctx, "summarize").System, user, schema)
	if err != nil || out == nil {
		return nil, err
	}
	b, err := json.Marshal(out["sentences"])
	if err != nil {
		return nil, err
	}
	var ds []Drafted
	return ds, json.Unmarshal(b, &ds)
}

// call makes one structured request for a step, with the model the request's Models resolve to.
func (j llmJudge) call(ctx context.Context, models *commonv1.Models, step, system, user string,
	schema map[string]any) (map[string]any, error) {
	st, err := structpb.NewStruct(schema)
	if err != nil {
		return nil, err
	}
	cc := &gatewayv1.CallContext{Step: step}
	if s, ok := scope.From(ctx); ok {
		cc.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, step, models)
	resp, err := j.Gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: cc, Model: spec, System: system,
		MaxTokens: spec.GetMaxTokens(), OutputSchema: st, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: user}}}}}})
	if err != nil {
		return nil, err
	}
	if resp.GetStructured() != nil {
		return resp.GetStructured().AsMap(), nil
	}
	for _, p := range resp.GetContent() {
		var out map[string]any
		if t := p.GetText(); t != "" && json.Unmarshal([]byte(t), &out) == nil {
			return out, nil
		}
	}
	return nil, nil
}

// objSchema is a closed JSON Schema object whose listed properties are all required.
func objSchema(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": stringsAny(required),
		"additionalProperties": false}
}

type kv struct {
	k string
	v any
}

// promptObject writes a JSON object for a prompt, its keys in the given order.
func promptObject(pairs []kv) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = promptJSON(p.k) + ": " + promptJSON(p.v)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// promptJSON writes one value as JSON for a prompt, with a space after each colon and comma. Kept answers of a model
// are found by their prompt, so the text must not change.
func promptJSON(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = promptJSON(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		return promptJSON(stringsAny(x))
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimRight(b.String(), "\n")
}

// stringsAny turns strings into a list of values.
func stringsAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
