// Asking a language model. Every step of the domain that may ask one is a stage of internal/algo with an algorithm that
// needs none, which is the standard, and one called model. A step asks a model when the settings name that algorithm,
// or when somebody asks for it in one call. The answer always has a fixed shape, and what it says about something that
// was not asked is passed over.

package clusters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// byAModel is the name that the algorithms with a language model have in every stage.
const byAModel = "model"

// canAsk tells whether a language model may take a step here.
func (s *Service) canAsk(ctx context.Context, step string) bool {
	return s.LLM != nil && kset.LLMOn(ctx, step)
}

// mayAsk tells whether whoever calls has the right to spend calls of a language model. Jobs have every right.
func mayAsk(ctx context.Context) bool {
	sc := scope.Of(ctx)
	ok, _, err := access.May(ctx, access.AskQuery, access.Resource{Tenant: sc.Tenant, Namespace: sc.Namespace})
	return err == nil && ok
}

// choose builds the algorithm of a stage that the settings name, or the one with a language model when a call wants it.
// Without a language model, or without the right to ask one, the settings fall back to the standard, and a call that
// wants one is refused. The names of topics are the exception: what they show is there already, and only a job asks for
// more. The second result tells whether a model is asked.
func choose[A any](ctx context.Context, s *Service, st *algo.Stage[llmgateway.Generator, A], step string,
	wanted bool) (A, bool, error) {
	spec, can := kset.Algorithm(ctx, st.Name()), s.canAsk(ctx, step)
	may := step == NameStep || mayAsk(ctx)
	switch {
	case wanted && !may:
		var none A
		return none, false, fault.Forbidden("asking the language model takes the right to ask questions here")
	case wanted && !can:
		var none A
		return none, false, fault.Invalid("no language model is set up for this here. Ask without use_model, or " +
			"set one up in the settings")
	case wanted && spec.Name != byAModel:
		spec = algo.Spec{Name: byAModel}
	case (!can || !may) && spec.Name == byAModel:
		spec = algo.Spec{}
	}
	how, err := st.Build(s.LLM, spec, nil)
	return how, spec.Name == byAModel, err
}

// question is one call of a language model.
type question struct {
	step   string
	system string
	text   string
	answer map[string]any // the fields of the answer, each with its shape
}

// The shapes of simple fields.
var (
	aText   = map[string]any{"type": "string"}
	aNumber = map[string]any{"type": "integer"}
	aYesNo  = map[string]any{"type": "boolean"}
	texts   = map[string]any{"type": "array", "items": aText}
	numbers = map[string]any{"type": "array", "items": aNumber}
)

// objectOf is the shape of an object that has all of some fields and no others.
func objectOf(fields map[string]any) map[string]any {
	names := make([]any, 0, len(fields))
	for _, name := range sortedKeys(fields) {
		names = append(names, name)
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": names, "properties": fields}
}

// listOf is the shape of a list of such objects.
func listOf(fields map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": objectOf(fields)}
}

// oneOf is the shape of a text that is one of some words.
func oneOf(words ...any) map[string]any { return map[string]any{"type": "string", "enum": words} }

// errUnusable is an answer that nothing can be read from. The next one may well be good.
var errUnusable = errors.New("the model gave no answer that can be read")

// ask makes the call, with what people say about the namespace, and reads the answer into out.
func ask(ctx context.Context, gen llmgateway.Generator, q question, out any) error {
	schema, err := structpb.NewStruct(objectOf(q.answer))
	if err != nil {
		return err
	}
	call := &gatewayv1.CallContext{Step: q.step}
	if s, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, q.step, nil)
	resp, err := gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: guidance.Add(ctx, q.system), MaxTokens: spec.GetMaxTokens(), OutputSchema: schema,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{{
			Part: &gatewayv1.ContentPart_Text{Text: q.text}}}}}})
	if err != nil {
		return fault.Unavailable("the language model did not answer: %s", grouping.Short(err.Error(), 200))
	}
	if resp.GetStructured() == nil {
		unusable(q.step)
		return errUnusable
	}
	raw, err := json.Marshal(resp.GetStructured().AsMap())
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		unusable(q.step)
		return fmt.Errorf("%w: %w", errUnusable, err)
	}
	return nil
}

// shortened cuts texts to what a model is shown.
func shortened(all []string, chars int) []string {
	out := make([]string, len(all))
	for i, t := range all {
		out[i] = grouping.Short(t, chars)
	}
	return out
}

// lines writes values as JSON, one to a line, which is how a message to a model lists things.
func lines[T any](all []T) (string, error) {
	out := ""
	for i, x := range all {
		raw, err := json.Marshal(x)
		if err != nil {
			return "", err
		}
		if i > 0 {
			out += "\n"
		}
		out += string(raw)
	}
	return out, nil
}

// sizes are the parameters that the algorithms with a model share: how many examples it is shown, and how many
// characters of each.
type sizes struct {
	Examples int `json:"examples"`
	Chars    int `json:"chars"`
}

// Check refuses calls that show nothing or too much to pay for.
func (z sizes) Check() error {
	if z.Examples < 1 || z.Examples > 20 {
		return errors.New("examples must be between 1 and 20")
	}
	if z.Chars < 50 || z.Chars > 8000 {
		return errors.New("chars must be between 50 and 8000")
	}
	return nil
}
