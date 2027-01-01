// Package settings resolves the settings every feature reads, per namespace, in layers: built-in defaults, the
// operator's settings (argus.yaml), the tenant's, the namespace's stored settings and the request's overrides. Each
// set field of a layer overrides the layers below it. Unset fields never do. The request's overrides travel in
// the context (the RPC interceptor reads them from the Argus-Settings header).
package settings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Merge copies every set field of src onto dst, descending into messages and maps, and records in sources (when
// not nil) the layer each scalar or list field came from, keyed by its dotted path.
func Merge(dst, src proto.Message, layer string, sources map[string]string) {
	if src == nil || dst == nil {
		return
	}
	mergeMsg(dst.ProtoReflect(), src.ProtoReflect(), "", layer, sources)
}

// mergeMsg merges one message level.
func mergeMsg(dst, src protoreflect.Message, prefix, layer string, sources map[string]string) {
	if !src.IsValid() {
		return
	}
	src.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		path := prefix + string(fd.Name())
		switch {
		case fd.IsMap():
			mergeMap(dst, fd, v.Map(), path, layer, sources)
		case fd.IsList():
			dst.Set(fd, v)
			note(sources, path, layer)
		case isGuide(v, fd):
			mergeGuide(dst.Mutable(fd).Message().Interface().(*settingsv1.Guide),
				v.Message().Interface().(*settingsv1.Guide), path, layer, sources)
		case fd.Kind() == protoreflect.MessageKind:
			mergeMsg(dst.Mutable(fd).Message(), v.Message(), path+".", layer, sources)
		default:
			dst.Set(fd, v)
			note(sources, path, layer)
		}
		return true
	})
}

// mergeMap merges map entries key by key, message values merge field by field.
func mergeMap(dst protoreflect.Message, fd protoreflect.FieldDescriptor, src protoreflect.Map, path, layer string,
	sources map[string]string) {
	out := dst.Mutable(fd).Map()
	src.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		key := path + "." + k.String()
		if fd.MapValue().Kind() != protoreflect.MessageKind {
			out.Set(k, v)
			note(sources, key, layer)
			return true
		}
		if a, ok := v.Message().Interface().(*settingsv1.Algorithm); ok {
			mergeAlgorithm(out.Mutable(k).Message().Interface().(*settingsv1.Algorithm), a, key, layer, sources)
			return true
		}
		mergeMsg(out.Mutable(k).Message(), v.Message(), key+".", layer, sources)
		return true
	})
}

// note records where a field came from.
func note(sources map[string]string, path, layer string) {
	if sources != nil {
		sources[path] = layer
	}
}

// The algorithms of the settings: which one each stage of the work runs in a namespace or for a request, and how the
// layers combine.

// Algorithm is the algorithm the effective settings choose for a stage. It is empty when they choose none.
func Algorithm(ctx context.Context, stage string) algo.Spec {
	a, ok := Effective(ctx).GetAlgorithms()[stage]
	if !ok {
		return algo.Spec{}
	}
	return specOf(a)
}

// WithAlgorithms returns a context whose work runs the chosen algorithms, as a request's settings do.
func WithAlgorithms(ctx context.Context, c algo.Choices) (context.Context, error) {
	if len(c) == 0 {
		return ctx, nil
	}
	m, err := messagesOf(c)
	if err != nil {
		return ctx, err
	}
	return WithOverrides(ctx, &settingsv1.Settings{Algorithms: m}), nil
}

// Chosen lists every algorithm the effective settings choose.
func Chosen(ctx context.Context) algo.Choices {
	return choicesOf(Effective(ctx).GetAlgorithms())
}

// CheckDeployment reports what is wrong with the operator's settings, so that a typo stops the start and not the first
// run. Parameters without a name must fit the algorithm that the other settings pick, or else the standard one.
func CheckDeployment(st *settingsv1.Settings) error {
	if err := Validate(st); err != nil {
		return err
	}
	reader := st.GetExtraction().GetBackend()
	if reader == "llm" || reader == "claude" {
		reader = "model"
	}
	err := choicesOf(st.GetAlgorithms()).CheckAlone(map[string]string{"reader": reader,
		"contradiction": st.GetKnowledge().GetContradiction(), "summaries": st.GetKnowledge().GetSummaries(),
		"reranker": st.GetSearch().GetReranker()})
	if err != nil {
		return fmt.Errorf("algorithms: %w", err)
	}
	return nil
}

// specOf turns a stored choice into the registry's form.
func specOf(a *settingsv1.Algorithm) algo.Spec {
	return algo.Spec{Name: a.GetName(), Params: a.GetParams().AsMap()}
}

// choicesOf turns stored choices into the registry's form.
func choicesOf(m map[string]*settingsv1.Algorithm) algo.Choices {
	out := algo.Choices{}
	for stage, a := range m {
		out[stage] = specOf(a)
	}
	return out
}

// messagesOf turns choices into the form the settings store.
func messagesOf(c algo.Choices) (map[string]*settingsv1.Algorithm, error) {
	if len(c) == 0 {
		return nil, nil
	}
	out := map[string]*settingsv1.Algorithm{}
	for stage, spec := range c {
		a := &settingsv1.Algorithm{}
		if spec.Name != "" {
			a.Name = new(spec.Name)
		}
		if len(spec.Params) > 0 {
			p, err := structpb.NewStruct(spec.Params)
			if err != nil {
				return nil, fmt.Errorf("algorithm %s: %w", stage, err)
			}
			a.Params = p
		}
		out[stage] = a
	}
	return out, nil
}

// mergeAlgorithm puts one layer's choice for a stage on the choice below it. Parameters merge by name. A layer that
// names the algorithm starts afresh, since the parameters below it may belong to another one.
func mergeAlgorithm(dst, src *settingsv1.Algorithm, path, layer string, sources map[string]string) {
	if src.Name != nil {
		dst.Name, dst.Params = new(src.GetName()), nil
		for k := range sources {
			if strings.HasPrefix(k, path+".params.") {
				delete(sources, k)
			}
		}
		note(sources, path+".name", layer)
	}
	for k, v := range src.GetParams().GetFields() {
		if dst.Params == nil {
			dst.Params = &structpb.Struct{}
		}
		if dst.Params.Fields == nil {
			dst.Params.Fields = map[string]*structpb.Value{}
		}
		dst.Params.Fields[k] = proto.CloneOf(v)
		note(sources, path+".params."+k, layer)
	}
}

// Guidance in the settings: what people tell the models about each part of the work, and how the layers combine. A
// layer adds to what the layers below it say, or takes its place.

// LongestGuide is how many characters one layer may say about one part. The text goes into every call of its steps.
const LongestGuide = 4000

// GuidanceLayers is the guidance of a scope, apart and together.
type GuidanceLayers struct {
	Above *settingsv1.Guidance // of the deployment and the tenant
	Own   *settingsv1.Guidance // of the namespace
	All   *settingsv1.Guidance // what counts, with the overrides of the request
}

// Guidance reads the guidance that counts in the context's scope and where it comes from.
func (r *Resolver) Guidance(ctx context.Context) (GuidanceLayers, error) {
	tenant, namespace, err := r.stored(ctx, scope.Of(ctx))
	if err != nil {
		return GuidanceLayers{}, err
	}
	above := &settingsv1.Settings{}
	Merge(above, r.Deployment, LayerDeployment, nil)
	Merge(above, tenant, LayerTenant, nil)
	all, _, err := r.Resolve(ctx, nil)
	return GuidanceLayers{Above: above.GetGuidance(), Own: namespace.GetGuidance(), All: all.GetGuidance()}, err
}

// isGuide tells whether a field holds a guide, which merges in its own way.
func isGuide(v protoreflect.Value, fd protoreflect.FieldDescriptor) bool {
	if fd.Kind() != protoreflect.MessageKind {
		return false
	}
	_, ok := v.Message().Interface().(*settingsv1.Guide)
	return ok
}

// mergeGuide puts one layer's words about a part below or in the place of those that are there. Settings that are
// saved have no layer: the new words are the ones to keep. The same words are not added twice, since a request may
// carry its overrides through more than one call.
func mergeGuide(dst, src *settingsv1.Guide, path, layer string, sources map[string]string) {
	text := strings.TrimSpace(src.GetText())
	if layer == "" {
		dst.Text, dst.Replace = src.Text, src.Replace
		return
	}
	was := dst.GetText()
	switch {
	case src.GetReplace():
		dst.Text, dst.Replace = new(text), new(true)
	case text == "" || was == text || strings.HasSuffix(was, "\n\n"+text):
		return
	case was == "":
		dst.Text = new(text)
	default:
		dst.Text = new(was + "\n\n" + text)
	}
	note(sources, path+".text", layer)
}

// validateGuidance checks the length of every text.
func validateGuidance(g *settingsv1.Guidance) []error {
	var errs []error
	g.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		guide, ok := v.Message().Interface().(*settingsv1.Guide)
		if n := utf8.RuneCountInString(guide.GetText()); ok && n > LongestGuide {
			errs = append(errs, fmt.Errorf("guidance.%s has %d characters, at most %d are allowed", fd.Name(), n,
				LongestGuide))
		}
		return true
	})
	return errs
}

// The settings' hold on model calls: they feed each step's model choice into ports/llmgateway, they know whether any
// model is set up for a step, and a hook refuses any call to a step the effective settings turn off, so an LLM-free
// namespace never reaches a provider.

// ErrLLMOff is returned for a model call the effective settings turn off. Callers fall back to rules.
var ErrLLMOff = errors.New("model calls are off for this namespace or request")

// gateway is what knows which models are registered, nil while nobody installed one.
var gateway atomic.Pointer[llmgateway.Gateway]

// served tells whether a model is set up for a step. Without InstallLLM nothing is known against it.
func served(ctx context.Context, step string) bool {
	g := gateway.Load()
	return g == nil || g.Serves(ctx, step)
}

// Choices are the models that a request may name for a step in the context's scope, the standard one first. There are
// none when no model may take the step. What the request itself overrides does not count.
func Choices(ctx context.Context, step string) []*gatewayv1.ModelChoice {
	g := gateway.Load()
	if g == nil || !LLMOn(ctx, step) {
		return nil
	}
	return g.Choices(withoutOverrides(ctx), step)
}

// OnOffer tells whether everything that models names is there to choose from in the context's scope, so that whoever
// may ask may also choose it. Only the provider and the model count. A model for every step has to be on offer for the
// steps that nothing else is said about.
func OnOffer(ctx context.Context, models *commonv1.Models) bool {
	g := gateway.Load()
	ok := func(step string, spec *commonv1.ModelSpec) bool {
		return spec.GetProvider() == "" && spec.GetModel() == "" ||
			g != nil && g.Offers(withoutOverrides(ctx), step, spec)
	}
	for step, spec := range models.GetSteps() {
		if !ok(step, spec) {
			return false
		}
	}
	return ok("default", models.GetAll())
}

// InstallLLM makes ports/llmgateway read each step's model choice from the effective settings, and everything here ask
// from which models are set up for a step (nil: nothing is known, and LLMOn takes it that they are).
func InstallLLM(g *llmgateway.Gateway) {
	gateway.Store(g)
	var settle llmgateway.Settler
	if g != nil {
		settle = g.Settle
	}
	llmgateway.SetScopeModels(func(ctx context.Context, _ scope.Scope, step string) *commonv1.ModelSpec {
		m := Effective(ctx).GetLlm().GetModels()
		if m == nil {
			return nil
		}
		out := &commonv1.ModelSpec{}
		if step != llmgateway.EmbedStep {
			Merge(out, m.GetAll(), "", nil)
		}
		Merge(out, m.GetSteps()[step], "", nil)
		return out
	}, settle)
}

// Guard is the hook that refuses model calls the settings turn off.
type Guard struct{}

// Name names the hook.
func (Guard) Name() string { return "settings" }

// BeforeRequest refuses a call to a step that is off, and gives a call without its own budget the namespace's
// llm.budget_usd, which the budget hook after it enforces. It refuses every call while the stored settings are not
// known, since they may turn models off.
func (Guard) BeforeRequest(ctx context.Context, call *llmgateway.Call) error {
	step := call.Context.GetStep()
	st, _, err := Current().Resolve(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w (step %q): the settings cannot be read: %w", ErrLLMOff, step, err)
	}
	if !llmOn(st.GetLlm(), step) {
		return fmt.Errorf("%w (step %q)", ErrLLMOff, step)
	}
	if b := st.GetLlm().GetBudgetUsd(); b > 0 && call.Context.GetBudgetUsd() <= 0 {
		if call.Context == nil {
			call.Context = &gatewayv1.CallContext{}
		}
		call.Context.BudgetUsd = b
	}
	return nil
}

// Defaults, the deployment layer and the resolver that layers them with the tenant's and namespace's settings and
// the request's overrides.

// Layer names, lowest first.
const (
	LayerDefault    = "default"
	LayerDeployment = "deployment"
	LayerTenant     = "tenant"
	LayerNamespace  = "namespace"
	LayerRequest    = "request"
)

// Defaults are the built-in settings.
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
			FanOut: proto.Int32(50), Limit: proto.Int32(20), TimeoutMs: proto.Int32(10_000)},
		Ask: &settingsv1.Ask{Writer: proto.String("rules"), Recipe: proto.String("ask"),
			Passages: proto.Int32(10), TimeoutMs: proto.Int32(120_000)},
		Review:  &settingsv1.Review{Mode: proto.String("incremental"), CommitThreshold: proto.Float64(0.75)},
		Uploads: &settingsv1.Uploads{MaxMb: proto.Int32(50)},
		Evidence: &settingsv1.Evidence{Examples: proto.Int32(2), Documents: proto.Int32(2), Pairs: proto.Int32(3),
			LinkPairs: proto.Int32(2), DocumentShare: proto.Float64(0)},
	}
}

// Source reads the stored settings of one layer for a scope. It returns nil when there are none.
type Source func(ctx context.Context, s scope.Scope) (*settingsv1.Settings, error)

// Resolver layers settings for a scope, keeping each scope's stored layers for a short while.
type Resolver struct {
	// Deployment is the operator's layer. Unset fields leave the defaults.
	Deployment *settingsv1.Settings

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

// Picked are the models that a request chose, nil when it chose none. WithPicked has work that outlives the request go
// on with them.
func Picked(ctx context.Context) *commonv1.Models { return OverridesOf(ctx).GetLlm().GetModels() }

// WithPicked returns a context whose work runs with the models that somebody chose for it.
func WithPicked(ctx context.Context, models *commonv1.Models) context.Context {
	if models == nil {
		return ctx
	}
	return WithOverrides(ctx, &settingsv1.Settings{Llm: &settingsv1.LLM{Models: models}})
}

// withoutOverrides returns a context in which the settings are as they are without what the request overrides.
func withoutOverrides(ctx context.Context) context.Context {
	return context.WithValue(ctx, overridesKey{}, (*settingsv1.Settings)(nil))
}

// draftKey is the context key of a change to the namespace's settings that is not saved.
type draftKey struct{}

// WithDraft returns a context in which the namespace's settings are as change leaves them, to show what a change would
// do before it is saved.
func WithDraft(ctx context.Context, change func(*settingsv1.Settings)) context.Context {
	return context.WithValue(ctx, draftKey{}, change)
}

// drafted is the namespace's layer with the change of the context, if it carries one.
func drafted(ctx context.Context, namespace *settingsv1.Settings) *settingsv1.Settings {
	change, ok := ctx.Value(draftKey{}).(func(*settingsv1.Settings))
	if !ok {
		return namespace
	}
	out := &settingsv1.Settings{}
	if namespace != nil {
		out = proto.Clone(namespace).(*settingsv1.Settings)
	}
	change(out)
	return out
}

// Harmless tells whether a request's overrides only choose how a search runs, how an answer reads, how large a file may
// be, to do without models, or one of the models on offer. Whoever may make the request may choose these. A field added
// to the settings is not harmless until it is listed here.
func Harmless(ctx context.Context, o *settingsv1.Settings) bool {
	rest := proto.Clone(o).(*settingsv1.Settings)
	rest.Search, rest.Uploads = nil, nil
	if g := rest.GetGuidance(); g != nil {
		g.Answers = nil
		if proto.Size(g) == 0 {
			rest.Guidance = nil
		}
	}
	if rest.GetAsk() != nil {
		rest.Ask.Recipe, rest.Ask.TimeoutMs = nil, nil
	}
	if l := rest.GetLlm(); l != nil {
		l.DisabledSteps = nil
		if l.GetOff() {
			l.Off = nil
		}
		if picksOnly(l.GetModels()) && OnOffer(ctx, l.GetModels()) {
			l.Models = nil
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

// picksOnly tells whether models name a provider and a model at most, and nothing about how it runs.
func picksOnly(models *commonv1.Models) bool {
	for _, spec := range append(slices.Collect(maps.Values(models.GetSteps())), models.GetAll()) {
		rest := &commonv1.ModelSpec{Provider: spec.GetProvider(), Model: spec.GetModel()}
		if spec != nil && !proto.Equal(rest, spec) {
			return false
		}
	}
	return true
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
	Merge(out, r.Deployment, LayerDeployment, sources)
	tenant, namespace, err := r.stored(ctx, scope.Of(ctx))
	Merge(out, tenant, LayerTenant, sources)
	Merge(out, drafted(ctx, namespace), LayerNamespace, sources)
	Merge(out, OverridesOf(ctx), LayerRequest, sources)
	Merge(out, extra, LayerRequest, sources)
	if err != nil {
		out.Llm.Off = proto.Bool(true)
	}
	return out, sources, err
}

// Layers returns what each layer of the context's scope says by itself. Below the request's own there are four.
func (r *Resolver) Layers(ctx context.Context) (map[string]*settingsv1.Settings, error) {
	tenant, namespace, err := r.stored(ctx, scope.Of(ctx))
	out := map[string]*settingsv1.Settings{LayerDefault: Defaults(), LayerDeployment: r.Deployment,
		LayerTenant: tenant, LayerNamespace: drafted(ctx, namespace)}
	for name, st := range out {
		if st == nil {
			out[name] = &settingsv1.Settings{}
		}
	}
	return out, err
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

// WhyOff says in a sentence why no model may take a step: none is set up, or the settings say no. It is empty when one
// may.
func WhyOff(ctx context.Context, step string) string {
	switch {
	case !served(ctx, step):
		return "No model is configured."
	case !llmOn(Effective(ctx).GetLlm(), step):
		return "Models are turned off in the settings of this namespace."
	}
	return ""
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

// Checks on settings before they are saved or used as overrides: numbers in range, names from known sets and
// model steps that exist. Fields left unset are never checked.

// Steps lists every model step the settings can turn off, in order.
func Steps() []string {
	out := slices.Sorted(maps.Keys(llmgateway.Defaults))
	return slices.DeleteFunc(out, func(s string) bool { return s == "default" })
}

// Known values of the fields that take a name.
var (
	ReviewModes = []string{"incremental", "gated"}
	Backends    = []string{"heuristic", "model", "llm", "claude"}
	Resolutions = []string{"auto", "suggest", "off"}
	Contradicts = []string{"rules", "model", "off"}
	Summaries   = []string{"template", "model", "off"}
	ReadNew     = []string{"uploads", "all", "none"}
	KeepNear    = []string{"none", "entities", "all"}
)

// Validate reports every problem with the set fields of st, joined, nil settings are valid.
func Validate(st *settingsv1.Settings) error {
	if st == nil {
		return nil
	}
	var errs []error
	errs = append(errs, validateLLM(st.GetLlm())...)
	errs = append(errs, validateSearch(st.GetSearch())...)
	errs = append(errs, validateRest(st)...)
	errs = append(errs, validateKnowledge(st.GetKnowledge())...)
	errs = append(errs, validateGuidance(st.GetGuidance())...)
	errs = append(errs, validateEvidence(st.GetEvidence())...)
	if err := choicesOf(st.GetAlgorithms()).Check(); err != nil {
		errs = append(errs, fmt.Errorf("algorithms: %w", err))
	}
	return errors.Join(errs...)
}

// validateKnowledge checks the modes of the knowledge passes.
func validateKnowledge(k *settingsv1.Knowledge) []error {
	if k == nil {
		return nil
	}
	var errs []error
	errs = append(errs, oneOf("knowledge.resolution", k.Resolution, Resolutions)...)
	errs = append(errs, oneOf("knowledge.contradiction", k.Contradiction, Contradicts)...)
	errs = append(errs, oneOf("knowledge.summaries", k.Summaries, Summaries)...)
	return errs
}

// oneOf checks a set name against its known values.
func oneOf(name string, v *string, known []string) []error {
	if v == nil || slices.Contains(known, *v) {
		return nil
	}
	return []error{fmt.Errorf("%s must be one of %v", name, known)}
}

// validateEvidence checks how much has to speak for a class or property.
func validateEvidence(e *settingsv1.Evidence) []error {
	if e == nil {
		return nil
	}
	var errs []error
	errs = append(errs, inRange("evidence.examples", e.Examples, 1, 1000)...)
	errs = append(errs, inRange("evidence.documents", e.Documents, 1, 1000)...)
	errs = append(errs, inRange("evidence.pairs", e.Pairs, 1, 1000)...)
	errs = append(errs, inRange("evidence.link_pairs", e.LinkPairs, 1, 1000)...)
	if s := e.GetDocumentShare(); !(s >= 0 && s <= 0.5) {
		errs = append(errs, errors.New("evidence.document_share must be between 0 and 0.5"))
	}
	return errs
}

// validateLLM checks the step names and the budget.
func validateLLM(l *settingsv1.LLM) []error {
	if l == nil {
		return nil
	}
	var errs []error
	known := Steps()
	for _, s := range append(slices.Clone(l.GetDisabledSteps()), l.GetEnabledSteps()...) {
		if s != "*" && !slices.Contains(known, s) {
			errs = append(errs, fmt.Errorf("llm: unknown step %q (known: %v)", s, known))
		}
	}
	for s := range l.GetModels().GetSteps() {
		if !slices.Contains(known, s) {
			errs = append(errs, fmt.Errorf("llm.models: unknown step %q", s))
		}
	}
	if b := l.GetBudgetUsd(); b < 0 || math.IsNaN(b) {
		errs = append(errs, errors.New("llm.budget_usd must not be negative"))
	}
	return errs
}

// MostTimeoutMS is the longest time that a search or a question may be given, in milliseconds: ten minutes.
const MostTimeoutMS = 600_000

// SearchTimeout is the time that a search gets that somebody waits for: what its request says in milliseconds, else the
// standard of the namespace.
func SearchTimeout(ctx context.Context, asked int32) (time.Duration, error) {
	return timeout(asked, Effective(ctx).GetSearch().GetTimeoutMs())
}

// AskTimeout is the same for the answer to a question.
func AskTimeout(ctx context.Context, asked int32) (time.Duration, error) {
	return timeout(asked, Effective(ctx).GetAsk().GetTimeoutMs())
}

// timeout is what a request asks for, and standard when it says nothing.
func timeout(asked, standard int32) (time.Duration, error) {
	if asked < 0 || asked > MostTimeoutMS {
		return 0, fault.Invalid("timeout_ms is between 1 and %d, or 0 for the standard", MostTimeoutMS)
	}
	return time.Duration(cmp.Or(asked, standard)) * time.Millisecond, nil
}

// validateSearch checks the search knobs.
func validateSearch(s *settingsv1.Search) []error {
	if s == nil {
		return nil
	}
	var errs []error
	errs = append(errs, share("search.vector_weight", s.VectorWeight)...)
	if s.Reranker != nil {
		if err := (algo.Choices{"reranker": {Name: s.GetReranker()}}).Check(); err != nil {
			errs = append(errs, fmt.Errorf("search.reranker: %w", err))
		}
	}
	errs = append(errs, inRange("search.max_hops", s.MaxHops, 0, 6)...)
	errs = append(errs, inRange("search.fan_out", s.FanOut, 1, 1000)...)
	errs = append(errs, inRange("search.anchors", s.Anchors, 0, 20)...)
	errs = append(errs, inRange("search.candidates", s.Candidates, 1, 200)...)
	errs = append(errs, oneOf("search.keep_near", s.KeepNear, KeepNear)...)
	if w := s.GetGraphWeight(); !(w >= 0 && w <= 2) {
		errs = append(errs, errors.New("search.graph_weight must be between 0 and 2"))
	}
	errs = append(errs, inRange("search.limit", s.Limit, 1, 500)...)
	errs = append(errs, inRange("search.timeout_ms", s.TimeoutMs, 1, MostTimeoutMS)...)
	return errs
}

// validateRest checks extraction, review and uploads.
func validateRest(st *settingsv1.Settings) []error {
	var errs []error
	ex := st.GetExtraction()
	if ex == nil {
		ex = &settingsv1.Extraction{}
	}
	if ex.Backend != nil && !slices.Contains(Backends, ex.GetBackend()) {
		errs = append(errs, fmt.Errorf("extraction.backend must be one of %v", Backends))
	}
	if ask := st.GetAsk(); ask != nil {
		errs = append(errs, inRange("ask.passages", ask.Passages, 0, 100)...)
		errs = append(errs, inRange("ask.timeout_ms", ask.TimeoutMs, 1, MostTimeoutMS)...)
	}
	errs = append(errs, oneOf("extraction.read_new", ex.ReadNew, ReadNew)...)
	errs = append(errs, inRange("extraction.readings", ex.Readings, 1, 9)...)
	errs = append(errs, inRange("extraction.gleanings", ex.Gleanings, 0, 5)...)
	rv := st.GetReview()
	if rv == nil {
		rv = &settingsv1.Review{}
	}
	if rv.Mode != nil && !slices.Contains(ReviewModes, rv.GetMode()) {
		errs = append(errs, fmt.Errorf("review.mode must be one of %v", ReviewModes))
	}
	errs = append(errs, share("review.commit_threshold", rv.CommitThreshold)...)
	if up := st.GetUploads(); up != nil {
		errs = append(errs, inRange("uploads.max_mb", up.MaxMb, 1, 2048)...)
	}
	return errs
}

// inRange checks a set whole number against bounds.
func inRange(name string, v *int32, lo, hi int32) []error {
	if v == nil || (*v >= lo && *v <= hi) {
		return nil
	}
	return []error{fmt.Errorf("%s must be between %d and %d", name, lo, hi)}
}

// share checks a set number between 0 and 1. NaN is not one.
func share(name string, v *float64) []error {
	if v == nil || (*v >= 0 && *v <= 1) {
		return nil
	}
	return []error{fmt.Errorf("%s must be between 0 and 1", name)}
}
