// Defaults, the deployment layer and the resolver that layers them with the tenant's and namespace's settings and
// the request's overrides.

package settings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Layer names, lowest first.
const (
	LayerDefault    = "default"
	LayerDeployment = "deployment"
	LayerTenant     = "tenant"
	LayerNamespace  = "namespace"
	LayerRequest    = "request"
)

// Defaults are the built-in settings: the ones the Python service shipped with.
func Defaults() *settingsv1.Settings {
	return &settingsv1.Settings{
		Llm: &settingsv1.LLM{Off: proto.Bool(false)},
		Extraction: &settingsv1.Extraction{Backend: proto.String("heuristic"), Readings: proto.Int32(3),
			ReadValidTime: proto.Bool(true), TimeSource: proto.String("backend"), Gleanings: proto.Int32(1),
			DiscoveryOnUpload: proto.Bool(true), ReadNew: proto.String("uploads")},
		Knowledge: &settingsv1.Knowledge{Resolution: proto.String("auto"), Contradiction: proto.String("rules"),
			Summaries: proto.String("template")},
		Search: &settingsv1.Search{Recipe: proto.String("default"), Embedder: proto.String("hash"),
			VectorWeight: proto.Float64(0.5), Reranker: proto.String("words"), MaxHops: proto.Int32(2),
			FanOut: proto.Int32(50), Limit: proto.Int32(20), OpensearchFallback: proto.Bool(true)},
		Ask:     &settingsv1.Ask{Writer: proto.String("rules"), Recipe: proto.String("ask")},
		Review:  &settingsv1.Review{Mode: proto.String("incremental"), CommitThreshold: proto.Float64(0.75)},
		Uploads: &settingsv1.Uploads{MaxMb: proto.Int32(50)},
		Align:   &settingsv1.Align{Embedder: proto.String("none")},
	}
}

// str returns a set string setting, or nil.
func str(name string) *string {
	if v := config.Get(name, ""); v != "" {
		return &v
	}
	return nil
}

// flag returns a set boolean setting, or nil.
func flag(name string) *bool {
	if config.Get(name, "") == "" {
		return nil
	}
	return proto.Bool(config.Bool(name, false))
}

// whole returns a set whole-number setting, or nil.
func whole(name string) *int32 {
	if config.Get(name, "") == "" {
		return nil
	}
	return proto.Int32(int32(config.Int(name, 0)))
}

// real returns a set number setting, or nil.
func real(name string) *float64 {
	if config.Get(name, "") == "" {
		return nil
	}
	return proto.Float64(config.Float(name, 0))
}

// Deployment reads the deployment's ARGUS_* settings. Unset variables leave fields unset.
func Deployment() *settingsv1.Settings {
	return &settingsv1.Settings{
		Llm: &settingsv1.LLM{Off: flag("LLM_OFF")},
		Extraction: &settingsv1.Extraction{Backend: str("BACKEND"), ReadValidTime: flag("EXTRACT_VALID_TIME"),
			TimeSource: str("TIME_SOURCE"), Gleanings: whole("GLEANINGS"), DiscoveryOnUpload: flag("UPLOAD_DISCOVERY"),
			ReadNew: str("READ_NEW")},
		Knowledge: &settingsv1.Knowledge{Resolution: str("RESOLUTION"), Contradiction: str("CONTRADICTION"),
			Summaries: str("SUMMARIES")},
		Search: &settingsv1.Search{Recipe: str("SEARCH_RECIPE"), Embedder: str("EMBEDDER"),
			Reranker: str("RERANKER")},
		Review:  &settingsv1.Review{Mode: str("REVIEW_MODE"), CommitThreshold: real("COMMIT_THRESHOLD")},
		Uploads: &settingsv1.Uploads{MaxMb: whole("UPLOAD_MAX_MB")},
		Align:   &settingsv1.Align{Embedder: str("ALIGN_EMBEDDER")},

		Algorithms: deployed(),
	}
}

// Source reads the stored settings of one layer for a scope. It returns nil when there are none.
type Source func(ctx context.Context, s scope.Scope) (*settingsv1.Settings, error)

// Resolver layers settings for a scope, keeping each scope's stored layers for a short while.
type Resolver struct {
	Tenant    Source
	Namespace Source
	TTL       time.Duration
	mu        sync.Mutex
	cache     map[string]cached
	forgotten map[string]int
}

// cached is one scope's stored layers and when they were read.
type cached struct {
	tenant, namespace *settingsv1.Settings
	at                time.Time
}

var (
	currentMu sync.RWMutex
	current   = &Resolver{}
)

// Install makes r the resolver Effective uses.
func Install(r *Resolver) {
	currentMu.Lock()
	defer currentMu.Unlock()
	current = r
}

// Current returns the installed resolver.
func Current() *Resolver {
	currentMu.RLock()
	defer currentMu.RUnlock()
	return current
}

// overridesKey is the context key of a request's overrides.
type overridesKey struct{}

// WithOverrides returns a context that carries a request's overrides, layered on any it already carries.
func WithOverrides(ctx context.Context, o *settingsv1.Settings) context.Context {
	if o == nil {
		return ctx
	}
	merged := &settingsv1.Settings{}
	Merge(merged, OverridesOf(ctx), LayerRequest, nil)
	Merge(merged, o, LayerRequest, nil)
	return context.WithValue(ctx, overridesKey{}, merged)
}

// Harmless tells whether a request's overrides only choose how a search runs, how large a file may be, or to do without
// models. Whoever may make the request may choose these. A field added to the settings is not harmless until it is
// listed here.
func Harmless(o *settingsv1.Settings) bool {
	rest := proto.Clone(o).(*settingsv1.Settings)
	rest.Search, rest.Uploads = nil, nil
	if rest.GetAsk() != nil {
		rest.Ask.Recipe = nil
	}
	if l := rest.GetLlm(); l != nil {
		l.DisabledSteps = nil
		if l.GetOff() {
			l.Off = nil
		}
	}
	for _, part := range []proto.Message{rest.GetAsk(), rest.GetLlm()} {
		if part.ProtoReflect().IsValid() && proto.Size(part) > 0 {
			return false
		}
	}
	rest.Ask, rest.Llm = nil, nil
	return proto.Size(rest) == 0
}

// OverridesOf returns the request's overrides, or nil.
func OverridesOf(ctx context.Context) *settingsv1.Settings {
	o, _ := ctx.Value(overridesKey{}).(*settingsv1.Settings)
	return o
}

// ErrUnreadable marks settings that are not known because a stored layer cannot be read. Models are off in what is
// returned with it, which says nothing about what the namespace wants.
var ErrUnreadable = errors.New("the stored settings cannot be read")

// Known returns nil when the stored settings of the context's scope can be told, and an ErrUnreadable when they cannot.
// Effective and LLMOn have no error to return, so to their callers unreadable settings look like models that are off.
// Work whose result is kept, such as a job, asks here first and fails, to be tried again, instead of keeping what it
// did without models.
func Known(ctx context.Context) error {
	_, _, err := Current().Resolve(ctx, nil)
	return err
}

// Effective resolves the settings for the context's scope and overrides with the installed resolver. Models are off in
// them while the stored settings are not known, see Resolve and Known.
func Effective(ctx context.Context) *settingsv1.Settings {
	out, _, _ := Current().Resolve(ctx, nil)
	return out
}

// Resolve layers every source for the context's scope plus extra overrides and reports each field's layer.
// When a stored layer cannot be read, the last one read stands in for it. When there is none, the layer is skipped, its
// error, an ErrUnreadable, is returned with the rest of the result, and models are off in it, since the layer may turn
// them off.
func (r *Resolver) Resolve(ctx context.Context, extra *settingsv1.Settings) (*settingsv1.Settings,
	map[string]string, error) {
	sources := map[string]string{}
	out := &settingsv1.Settings{}
	Merge(out, Defaults(), LayerDefault, sources)
	Merge(out, Deployment(), LayerDeployment, sources)
	s, ok := scope.From(ctx)
	if !ok {
		s = scope.Default
	}
	tenant, namespace, err := r.stored(ctx, s)
	Merge(out, tenant, LayerTenant, sources)
	Merge(out, namespace, LayerNamespace, sources)
	Merge(out, OverridesOf(ctx), LayerRequest, sources)
	Merge(out, extra, LayerRequest, sources)
	if err != nil {
		out.Llm.Off = proto.Bool(true)
	}
	return out, sources, err
}

// stored returns the tenant's and namespace's stored layers: from the cache when fresh, and when they cannot be read,
// as they were last read. Without that it returns the layers it could read, and the error.
func (r *Resolver) stored(ctx context.Context, s scope.Scope) (*settingsv1.Settings, *settingsv1.Settings, error) {
	r.mu.Lock()
	c, ok := r.cache[s.Key()]
	before := r.forgotten[s.Key()]
	r.mu.Unlock()
	if ok && time.Since(c.at) < r.TTL {
		return c.tenant, c.namespace, nil
	}
	fresh, err := r.load(ctx, s)
	if err != nil && ok {
		slog.WarnContext(ctx, "stored settings cannot be read, the last ones are used", "scope", s.Key(), "error", err)
		return c.tenant, c.namespace, nil
	}
	if err != nil {
		slog.ErrorContext(ctx, "stored settings cannot be read, models are off", "scope", s.Key(), "error", err)
		return fresh.tenant, fresh.namespace, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil {
		r.cache = map[string]cached{}
	}
	if r.forgotten[s.Key()] == before {
		r.cache[s.Key()] = fresh
	}
	return fresh.tenant, fresh.namespace, nil
}

// load reads both stored layers of a scope.
func (r *Resolver) load(ctx context.Context, s scope.Scope) (cached, error) {
	var c cached
	var tenantErr, namespaceErr error
	if r.Tenant != nil {
		c.tenant, tenantErr = r.Tenant(ctx, s)
	}
	if r.Namespace != nil {
		c.namespace, namespaceErr = r.Namespace(ctx, s)
	}
	c.at = time.Now()
	return c, errors.Join(tenantErr, namespaceErr)
}

// Forget drops a scope's cached layers, after its settings change. Layers that are being read at that moment may be the
// old ones, so they are not kept either. Other processes see the change once their own copy is older than TTL.
func (r *Resolver) Forget(s scope.Scope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.cache, s.Key())
	if r.forgotten == nil {
		r.forgotten = map[string]int{}
	}
	r.forgotten[s.Key()]++
}

// LLMOn reports whether a model may take a step: the effective settings allow it for the namespace and the request
// (an enabled step wins over a disabled one only when models are on), and a model is set up that can. Everything that
// may ask a model asks here first and works by rules when the answer is no.
func LLMOn(ctx context.Context, step string) bool {
	return llmOn(Effective(ctx).GetLlm(), step) && served(ctx, step)
}

// llmOn applies the LLM settings to one step.
func llmOn(l *settingsv1.LLM, step string) bool {
	if l.GetOff() {
		return false
	}
	if slices.Contains(l.GetEnabledSteps(), step) {
		return true
	}
	return !slices.Contains(l.GetDisabledSteps(), step) && !slices.Contains(l.GetDisabledSteps(), "*")
}

// StepsOff lists the given steps that no model takes in the context's scope under the settings.
func StepsOff(ctx context.Context, st *settingsv1.Settings, steps []string) []string {
	var out []string
	for _, s := range steps {
		if !llmOn(st.GetLlm(), s) || !served(ctx, s) {
			out = append(out, s)
		}
	}
	return out
}
