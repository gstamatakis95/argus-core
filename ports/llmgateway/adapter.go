// Adapter holds what the typed provider adapters share: model aliases and per-provider model maps, the
// price table and cost of a call, decide answered through generate with structured output, a server-sent events
// reader and conversions between protobuf structs and JSON values.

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

// ModelMap maps model ids or aliases (fast, strong, judge) to the ids a provider knows, "*" maps any other model.
type ModelMap map[string]string

// ClaudeAliases are the step aliases as Claude model ids: the models of the built-in defaults.
var ClaudeAliases = ModelMap{"fast": "claude-haiku-5-5", "strong": "claude-opus-5-5", "judge": "claude-fable-5-2"}

// With returns a copy of the map with over's entries on top.
func (m ModelMap) With(over ModelMap) ModelMap {
	out := maps.Clone(m)
	if out == nil {
		out = ModelMap{}
	}
	maps.Copy(out, over)
	return out
}

// Lookup returns the provider's id for a model: its entry, else the "*" entry, else the model unchanged.
func (m ModelMap) Lookup(model string) string {
	if v, ok := m[model]; ok {
		return v
	}
	if v, ok := m["*"]; ok {
		return v
	}
	return model
}

// isAlias tells whether a model name is one of the step aliases rather than an id.
func isAlias(model string) bool {
	switch model {
	case "fast", "strong", "judge", "default":
		return true
	}
	return false
}

// EmbedModel picks the embedding model for a call: the requested one, unless it is empty, an alias or a chat
// model of the built-in defaults (the resolved spec of a step with no embedding default names a chat model). The
// provider's map then applies only where it names that model, since its "*" entry is for chat calls.
func EmbedModel(requested, def string, models ModelMap) string {
	if requested == "" || isAlias(requested) || strings.HasPrefix(requested, "claude-") {
		requested = def
	}
	if v, ok := models[requested]; ok {
		return v
	}
	return requested
}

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
// the usage the provider has reported, uncounted is generated text which that usage leaves out, and price fills in the
// cost. Tokens the provider has not reported are estimated. The error stays as it is when nothing had come yet.
func Broken(req *gatewayv1.GenerateRequest, u *gatewayv1.Usage, uncounted string,
	price func(*gatewayv1.Usage), err error) error {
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
	price(u)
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

// Prices and the cost of a call: USD per million tokens, cache reads at a share of the input price and cache writes at
// 1.25 times it.

// longPrompt is the number of prompt tokens above which a model with a Long price charges it.
const longPrompt = 100_000

// Price is what a model costs, in USD per million tokens. CacheRead is the share of the input price that a token read
// from the cache costs, a tenth when it is not set. Long is how many times as much a request with a long prompt costs,
// for models that charge more for one.
type Price struct {
	Input     float64
	Output    float64
	CacheRead float64
	Long      float64
}

// Prices maps model ids, or parts of them, to prices.
type Prices map[string]Price

// ClaudePrices are the first-party list prices (2026-12).
var ClaudePrices = Prices{
	"claude-haiku-5-5":  {Input: 0.10, Output: 0.50, Long: 5},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.05},
	"claude-sonnet-5-6": {Input: 2, Output: 10, CacheRead: 0.05},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.05},
	"claude-opus-5-6":   {Input: 4, Output: 20, CacheRead: 0.05},
	"claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.025},
}

// With returns the prices with others on top, each as dollars per million tokens, input and output. What
// is known of a model's cache and long prompts stays.
func (p Prices) With(over map[string][2]float64) Prices {
	out := maps.Clone(p)
	if out == nil {
		out = Prices{}
	}
	for k, v := range over {
		own := out[k]
		own.Input, own.Output = v[0], v[1]
		out[k] = own
	}
	return out
}

// Of returns a model's price: the longest key the id contains. An unknown id costs the most expensive price when
// assumeMax is set, else nothing.
func (p Prices) Of(model string, assumeMax bool) Price {
	best, found := "", false
	for k := range p {
		if strings.Contains(model, k) && len(k) > len(best) {
			best, found = k, true
		}
	}
	if found {
		return p[best]
	}
	if !assumeMax {
		return Price{}
	}
	var top Price
	for _, v := range p {
		if v.Input+v.Output > top.Input+top.Output {
			top = v
		}
	}
	return top
}

// Cost fills a usage's cost from its token counts.
func (p Prices) Cost(model string, u *gatewayv1.Usage, assumeMax bool) {
	if u == nil {
		return
	}
	pr := p.Of(model, assumeMax)
	in := float64(u.GetInputTokens()) * pr.Input
	read := float64(u.GetCacheReadTokens()) * pr.Input * cmp.Or(pr.CacheRead, 0.1)
	write := float64(u.GetCacheWriteTokens()) * pr.Input * 1.25
	u.CostUsd = (in + read + write + float64(u.GetOutputTokens())*pr.Output) / 1e6
	if pr.Long > 0 && u.GetInputTokens()+u.GetCacheReadTokens()+u.GetCacheWriteTokens() > longPrompt {
		u.CostUsd *= pr.Long
	}
}

// Models lists the ids of a price table, for a provider's description.
func (p Prices) Models() []string {
	out := make([]string, 0, len(p))
	for k := range p {
		out = append(out, k)
	}
	return out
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
