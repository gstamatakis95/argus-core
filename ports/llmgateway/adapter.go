// Adapter holds what the typed provider adapters share: the cost of a call, decide answered through generate with
// structured output, a server-sent events reader and conversions between protobuf structs and JSON values.

package llmgateway

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// OptionsOf merges the provider options of a model spec and of a request. The request wins.
func OptionsOf(spec *commonv1.ModelSpec, req map[string]string) map[string]string {
	out := map[string]string{}
	maps.Copy(out, spec.GetOptions())
	maps.Copy(out, req)
	return out
}

// Temperature returns the temperature to send, if any: the request's when set, else the spec's.
func Temperature(req *gatewayv1.GenerateRequest) (float64, bool) {
	if req.GetTemperature() != 0 {
		return req.GetTemperature(), true
	}
	if m := req.GetModel(); m != nil && m.Temperature != nil {
		return req.GetModel().GetTemperature(), true
	}
	return 0, false
}

// MaxTokens returns the output cap of a request, def when neither the request nor its spec sets one.
func MaxTokens(req *gatewayv1.GenerateRequest, def int32) int32 {
	if req.GetMaxTokens() > 0 {
		return req.GetMaxTokens()
	}
	if req.GetModel().GetMaxTokens() > 0 {
		return req.GetModel().GetMaxTokens()
	}
	return def
}

// StructMap turns a protobuf struct into a JSON object, nil stays nil.
func StructMap(s *structpb.Struct) map[string]any {
	if s == nil {
		return nil
	}
	return s.AsMap()
}

// JSONStruct parses a JSON object into a protobuf struct, anything else is nil.
func JSONStruct(data []byte) *structpb.Struct {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return nil
	}
	s, err := structpb.NewStruct(m)
	if err != nil {
		return nil
	}
	return s
}

// MapStruct turns a JSON object into a protobuf struct, values that do not convert give an empty struct.
func MapStruct(m map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(m)
	if err != nil {
		return &structpb.Struct{}
	}
	return s
}

// TextOf joins the text parts of a response.
func TextOf(parts []*gatewayv1.ContentPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.GetText())
	}
	return b.String()
}

// TextPart is a content part holding text.
func TextPart(s string) *gatewayv1.ContentPart {
	return &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_Text{Text: s}}
}

// ToolUsePart is a content part holding a tool use.
func ToolUsePart(id, name string, input *structpb.Struct) *gatewayv1.ContentPart {
	return &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_ToolUse{ToolUse: &gatewayv1.ToolUse{Id: id, Name: name,
		Input: input}}}
}

// The error of a stream that broke off, with what the provider had used by then.

// Broken puts the usage of a stream that broke off on its error, so that the gateway records what it cost. u is
// the usage the provider has reported, and uncounted is generated text which that usage leaves out. Tokens the provider
// has not reported are estimated. The error stays as it is when nothing had come yet.
func Broken(req *gatewayv1.GenerateRequest, u *gatewayv1.Usage, uncounted string, err error) error {
	in := u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens()
	if in+u.GetOutputTokens() == 0 && uncounted == "" {
		return err
	}
	if u == nil {
		u = &gatewayv1.Usage{}
	}
	if in == 0 {
		u.InputTokens = EstimatePrompt(req)
	}
	u.OutputTokens = max(u.GetOutputTokens(), EstimateTokens(uncounted))
	return &BrokenStream{Err: err, Usage: u}
}

// Decide answered through generate: the options become an enum in a structured output schema, so any provider
// that does structured output can decide.

// DecideVia answers a decision with one structured generate call of gen.
func DecideVia(ctx context.Context, gen Generator, req *gatewayv1.DecideRequest) (
	*gatewayv1.DecideResponse, error) {
	if len(req.GetOptions()) == 0 {
		return nil, fmt.Errorf("decide needs at least one option")
	}
	schema, err := decideSchema(req.GetOptions())
	if err != nil {
		return nil, err
	}
	g := &gatewayv1.GenerateRequest{Context: req.GetContext(), Model: req.GetModel(),
		System: prompts.Text("llmgateway/decide"),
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
		return nil, &BrokenStream{Usage: resp.GetUsage(),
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
	var options strings.Builder
	for _, o := range req.GetOptions() {
		if help := req.GetOptionsHelp()[o]; help != "" {
			fmt.Fprintf(&options, "- %s: %s\n", o, help)
		} else {
			fmt.Fprintf(&options, "- %s\n", o)
		}
	}
	input := ""
	if req.GetInput() != "" {
		input = "\nInput:\n" + req.GetInput() + "\n"
	}
	return prompts.Fill("llmgateway/decide_message", "question", req.GetQuestion(), "options", options.String(),
		"input", input)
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

// longPrompt is the number of prompt tokens above which a model with long_prompt_times charges that many times as much.
const longPrompt = 100_000

// Cost fills in what a usage costs at the prices a model is registered with, in USD per million tokens. Writing to the
// cache costs 1.25 times the price of the prompt.
func Cost(m *gatewayv1.Model, u *gatewayv1.Usage) {
	in := float64(u.GetInputTokens()) * m.GetInputUsd()
	read := float64(u.GetCacheReadTokens()) * cmp.Or(m.GetCachedUsd(), m.GetInputUsd()/10)
	write := float64(u.GetCacheWriteTokens()) * m.GetInputUsd() * 1.25
	u.CostUsd = (in + read + write + float64(u.GetOutputTokens())*m.GetOutputUsd()) / 1e6
	if m.GetLongPromptTimes() > 0 &&
		u.GetInputTokens()+u.GetCacheReadTokens()+u.GetCacheWriteTokens() > longPrompt {
		u.CostUsd *= m.GetLongPromptTimes()
	}
}

// A reader of server-sent events, as the Anthropic and OpenAI-compatible streaming APIs send them.

// Event is one server-sent event.
type Event struct {
	Name string
	Data string
}

// ReadSSE calls fn for every event of a stream until it ends, fn returns an error or fn returns stop. A broken
// stream is a transient error.
func ReadSSE(r io.Reader, fn func(Event) (stop bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var ev Event
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line != "" {
			ev, data = sseLine(line, ev, data)
			continue
		}
		if len(data) == 0 {
			continue
		}
		ev.Data = strings.Join(data, "\n")
		stop, err := fn(ev)
		if err != nil || stop {
			return err
		}
		ev, data = Event{}, nil
	}
	if err := sc.Err(); err != nil {
		return &Transient{Err: err, Lost: true}
	}
	if len(data) > 0 {
		ev.Data = strings.Join(data, "\n")
		_, err := fn(ev)
		return err
	}
	return nil
}

// sseLine reads one non-empty line of an event.
func sseLine(line string, ev Event, data []string) (Event, []string) {
	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "event":
		ev.Name = value
	case "data":
		data = append(data, value)
	}
	return ev, data
}
