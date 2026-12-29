// Model choice for every call: good defaults per step, which a deployment, a tenant, a request and a step override in
// turn. A ModelSpec is merged field by field, so a request that sets only effort keeps the default model. The built-in
// defaults are the ones the backend was tuned and evaluated with.

package llmgateway

import (
	"context"
	"maps"
	"sync"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

const (
	fast   = "claude-haiku-5-5"
	strong = "claude-opus-5-5"
	judge  = "claude-fable-5-2"
)

// spec builds a default ModelSpec.
func spec(model, effort string, maxTokens int32) *commonv1.ModelSpec {
	return &commonv1.ModelSpec{Model: model, Effort: effort, MaxTokens: maxTokens}
}

// Defaults are the built-in settings per step. "default" covers any step not listed.
var Defaults = map[string]*commonv1.ModelSpec{
	"default":          spec(fast, "low", 4000),
	"extract":          spec(fast, "medium", 16000),
	"verify":           spec(fast, "low", 2000),
	"cluster":          spec(fast, "low", 4000),
	"define":           spec(fast, "low", 2000),
	"same_concept":     spec(strong, "medium", 3000),
	"choose_parent":    spec(strong, "medium", 3000),
	"curate":           spec(strong, "medium", 6000),
	"canon_types":      spec(strong, "high", 16000),
	"canon_preds":      spec(strong, "high", 16000),
	"taxonomy":         spec(strong, "high", 16000),
	"questions":        spec(fast, "low", 8000),
	"repair":           spec(fast, "medium", 2000),
	"judge":            spec(judge, "high", 6000),
	"contradict":       spec(fast, "low", 2000),
	"summarize":        spec(fast, "low", 6000),
	"name_topics":      spec(fast, "low", 6000),
	"read_pattern":     spec(fast, "medium", 6000),
	"explain_cluster":  spec(fast, "low", 3000),
	"check_clusters":   spec(fast, "medium", 6000),
	"regroup_clusters": spec(fast, "medium", 6000),
	"report_clusters":  spec(fast, "low", 3000),
	"label_documents":  spec(fast, "low", 6000),
	"draft_labels":     spec(strong, "medium", 12000),
	"answer":           spec(fast, "low", 4000),
	"reflect":          spec(fast, "medium", 8000),
	"document":         spec(fast, "medium", 8000),
	"grade":            spec(strong, "low", 4000),
	"rerank":           spec(fast, "low", 2000),
	"ask_model":        spec(fast, "low", 2000),
	"investigate":      spec(strong, "medium", 6000),
	"subjects":         spec(strong, "medium", 12000),
	"file_documents":   spec(fast, "low", 4000),
	EmbedStep:          {}, // the embedding model of whichever provider serves it
}

// ScopeModels returns the settings a scope adds for a step (the tenant's, the namespace's and the request's
// settings overrides, already layered), or nil, internal/kit/settings installs one.
type ScopeModels func(ctx context.Context, s scope.Scope, step string) *commonv1.ModelSpec

var (
	scopeMu sync.RWMutex
	scopeFn ScopeModels
)

// SetScopeModels installs the source of per-scope settings.
func SetScopeModels(fn ScopeModels) {
	scopeMu.Lock()
	defer scopeMu.Unlock()
	scopeFn = fn
}

// Resolve gives the settings for one step: built-in defaults, then the scope's settings (deployment, tenant, namespace,
// request overrides), then the request's
// settings for every step, then the request's settings for this step. Later layers win field by field. What is set for
// every step names a model that writes, so the step that makes vectors takes only what is set for itself.
func Resolve(ctx context.Context, step string, req *commonv1.Models) *commonv1.ModelSpec {
	out := &commonv1.ModelSpec{}
	if step != EmbedStep {
		merge(out, Defaults["default"])
	}
	merge(out, Defaults[step])
	scopeMu.RLock()
	fn := scopeFn
	scopeMu.RUnlock()
	if fn != nil {
		s, ok := scope.From(ctx)
		if !ok {
			s = scope.Default
		}
		merge(out, fn(ctx, s, step))
	}
	if step != EmbedStep {
		merge(out, req.GetAll())
	}
	merge(out, req.GetSteps()[step])
	return out
}

// ResolveSpec is Resolve for a call that carries a single spec instead of per-step settings.
func ResolveSpec(ctx context.Context, step string, req *commonv1.ModelSpec) *commonv1.ModelSpec {
	return Resolve(ctx, step, &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{step: req}})
}

// merge copies the fields src sets onto dst.
func merge(dst, src *commonv1.ModelSpec) {
	if src == nil {
		return
	}
	if src.GetProvider() != "" {
		dst.Provider = src.GetProvider()
	}
	if src.GetModel() != "" {
		dst.Model = src.GetModel()
	}
	if src.GetEffort() != "" {
		dst.Effort = src.GetEffort()
	}
	if src.GetMaxTokens() > 0 {
		dst.MaxTokens = src.GetMaxTokens()
	}
	if src.Temperature != nil {
		dst.Temperature = new(src.GetTemperature())
	}
	if src.GetThinkingBudgetTokens() > 0 {
		dst.ThinkingBudgetTokens = src.GetThinkingBudgetTokens()
	}
	if len(src.GetOptions()) > 0 {
		if dst.Options == nil {
			dst.Options = map[string]string{}
		}
		maps.Copy(dst.Options, src.GetOptions())
	}
}
