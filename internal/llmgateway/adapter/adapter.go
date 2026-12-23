// Package adapter holds what the typed provider adapters share: model aliases and per-provider model maps, the
// price table and cost of a call, decide answered through generate with structured output, a server-sent events
// reader and conversions between protobuf structs and JSON values.
package adapter

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

// ModelMap maps model ids or aliases (fast, strong, judge) to the ids a provider knows, "*" maps any other model.
type ModelMap map[string]string

// ClaudeAliases are the step aliases as Claude model ids: the models of the built-in defaults.
var ClaudeAliases = ModelMap{"fast": "claude-haiku-5-5", "strong": "claude-opus-5-5", "judge": "claude-fable-5-2"}

// ParseModelMap reads a map in its setting form, `fast=a;strong=b;*=c`.
func ParseModelMap(s string) ModelMap {
	out := ModelMap{}
	for _, entry := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if ok && strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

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

// IsAlias tells whether a model name is one of the step aliases rather than an id.
func IsAlias(model string) bool {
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
	if requested == "" || IsAlias(requested) || strings.HasPrefix(requested, "claude-") {
		requested = def
	}
	if v, ok := models[requested]; ok {
		return v
	}
	return requested
}

// Options merges the provider options of a model spec and of a request. The request wins.
func Options(spec *commonv1.ModelSpec, req map[string]string) map[string]string {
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

// Text joins the text parts of a response.
func Text(parts []*gatewayv1.ContentPart) string {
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

// Secret reads a credential: ARGUS_<name>, else the provider's own variable.
func Secret(name, fallback string) string {
	return config.Get(name, os.Getenv(fallback))
}

// HTTPClient is the client adapters call upstreams with. ARGUS_LLM_TIMEOUT bounds one request, stream included.
func HTTPClient() *http.Client {
	return &http.Client{Timeout: Timeout()}
}

// Timeout is how long one request to a provider may take, from ARGUS_LLM_TIMEOUT.
func Timeout() time.Duration {
	return config.Duration("LLM_TIMEOUT", 10*time.Minute)
}
