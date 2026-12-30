// Extraction is the agents: a backend reads chunks of a document into mentions, facts and type hints. The
// grounding filter keeps what the text supports. Discovery turns what was read into a change set for the registry, and
// population maps it to the ontology and writes facts to the knowledge domain.
//
// The pipeline is a deterministic workflow of narrow steps. A backend supplies the judgement in each step (read a
// chunk, define a term, compare two concepts, pick a parent, verify a fact, cluster entity records). Everything
// else is shared code, so the rule-based backend and the model backend are scored by the same harness.

package extraction

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Mention is one entity mention. Offsets are relative to the chunk until the document gathers them.
type Mention struct {
	Text      string `json:"text"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
	TypeLabel string `json:"type_label,omitempty"`
	Pronoun   bool   `json:"pronoun"`
	RefersTo  string `json:"refers_to,omitempty"`
	Speaker   bool   `json:"-"` // it is the label in front of a turn, which says who speaks and not what was said
}

// RawFact is one fact as a backend read it, before mapping to the ontology. Object is set for a relation and Value for
// an attribute. HasObject tells the two apart.
type RawFact struct {
	Subject      string  `json:"subject"`
	SubjectType  string  `json:"subject_type,omitempty"`
	Predicate    string  `json:"predicate"`
	Object       string  `json:"object,omitempty"`
	HasObject    bool    `json:"-"`
	ObjectType   string  `json:"object_type,omitempty"`
	Value        string  `json:"value,omitempty"`
	HasValue     bool    `json:"-"`
	Datatype     string  `json:"datatype,omitempty"`
	Status       string  `json:"status"`
	Quote        string  `json:"quote"`
	Sentence     string  `json:"sentence,omitempty"` // the fact as told to a reader who does not have the text
	Start        int     `json:"start"`
	End          int     `json:"end"`
	Speaker      string  `json:"speaker,omitempty"`
	Confidence   float64 `json:"confidence"`
	Context      string  `json:"context"`
	ValidFrom    string  `json:"valid_from,omitempty"`
	ValidTo      string  `json:"valid_to,omitempty"`
	TimePhrase   string  `json:"time_phrase,omitempty"`
	TimeRead     string  `json:"time_read,omitempty"`
	CitedContext string  `json:"cited_context"`
	Unnamed      string  `json:"-"` // the subject as it was read, when the document never names it
	ReadAs       string  `json:"-"` // the predicate as it was read, when a repair put another in its place
}

// target is the object, else the value: what the fact says about its subject.
func (f *RawFact) target() string {
	if f.HasObject {
		return f.Object
	}
	return f.Value
}

// asRead is the fact with the predicate that was read, which is what reviewers teach about.
func (f *RawFact) asRead() *RawFact {
	if f.ReadAs == "" {
		return f
	}
	g := *f
	g.Predicate = f.ReadAs
	return &g
}

// TypeHint is schema knowledge a text states: subclass, synonym, definition or genus.
type TypeHint struct {
	Kind  string `json:"kind"`
	A     string `json:"a"`
	B     string `json:"b"`
	Quote string `json:"quote"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// Extraction is what a backend read from one chunk. Failed says that it gave no usable answer, which is not the same
// as a chunk that says nothing. Dropped counts the facts left out because their quote is not in the chunk.
type Extraction struct {
	Failed   bool
	Dropped  int
	Mentions []Mention
	Facts    []*RawFact
	Hints    []TypeHint
}

// SchemaClass is a class as the extractor sees it.
type SchemaClass struct {
	Label      string
	Definition string
	Aliases    []string
	Parent     string
	Examples   []string
}

// SchemaProperty is a property as the extractor sees it.
type SchemaProperty struct {
	Label       string
	Kind        string
	Domain      string
	Range       string
	Definition  string
	Aliases     []string
	EnumValues  []string
	Cardinality string
}

// SchemaView is the slice of the ontology shown to the extractor.
type SchemaView struct {
	Classes             []SchemaClass
	Properties          []SchemaProperty
	Examples            []map[string]any
	Forbidden           []string // classes that people rejected
	ForbiddenProperties []string
	Closed              bool
	TypeLexicon         []string
	Solved              []Solved // texts whose facts people confirmed
	near                nearView
}

// ConceptCard describes a candidate class or property to a judgement step.
type ConceptCard struct {
	Label      string
	Definition string
	Examples   []string
	Kind       string
	Others     []string // other names it goes by, set only when two groups of names are compared
	Quotes     []string // lines that use the label, set with Others
}

// kind is the card's kind, class when unset.
func (c ConceptCard) kind() string {
	if c.Kind == "" {
		return "class"
	}
	return c.Kind
}

// Repeater is a backend that can be asked again: with a new salt its model answers afresh.
type Repeater interface {
	Again(salt string) Backend
}

// Judge is a backend that can grade facts against their evidence with a stronger model than the extractor.
type Judge interface {
	JudgeEntailment(ctx context.Context, f *RawFact, evidence string) (bool, string, error)
	JudgeModel() string
}

// Usage counts a backend's calls and spend.
type Usage struct {
	Calls        int     `json:"calls"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	CacheHits    int     `json:"cache_hits"`
}

// Chunk is one chunk of a document as a backend reads it. Segment offsets are relative to the chunk. TableHeader is the
// header row of the table that the chunk starts in the middle of, empty when it does not.
type Chunk struct {
	ID          string
	DocID       string
	Idx         int
	Start       int
	End         int
	Text        string
	TableHeader string
	SourceType  string
	Segments    []Segment
	DocMeta     map[string]any
}

// Segment is a turn, section or table inside a chunk.
type Segment struct {
	Start   int
	End     int
	Kind    string
	Speaker string
	Role    string
	Heading string
}

// Backend is the contract between the pipeline and a reader: the same narrow steps for rules or a model.
type Backend interface {
	Name() string
	Prepare(ctx context.Context, chunks []Chunk) map[string]any
	Extract(ctx context.Context, ch Chunk, schema *SchemaView, docCtx map[string]any) (*Extraction, error)
	Define(ctx context.Context, card ConceptCard, usages []string) (string, error)
	SameConcept(ctx context.Context, a, b ConceptCard) (string, float64, error)
	ChooseParent(ctx context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error)
	Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error)
	ClusterEntities(ctx context.Context, names []string) ([][]int, error)
	Usage() Usage
}

// TypeCanon is a consolidating backend's reading of one type word.
type TypeCanon struct {
	Canonical, Kind, Parent string
}

// PredCanon is a consolidating backend's reading of one predicate wording.
type PredCanon struct {
	Canonical    string
	Inverse      bool
	SingleValued bool
}

// TypeWord is one type word shown to a consolidating backend.
type TypeWord struct {
	Label    string
	Key      string
	N        int
	Examples []string
}

// PredWording is one predicate wording, by type signature, shown to a consolidating backend.
type PredWording struct {
	Key         string
	Label       string
	N           int
	Example     string
	SubjectType string
	ObjectType  string
}

// Consolidator is a backend that also consolidates the whole vocabulary in two global passes.
type Consolidator interface {
	CanonTypes(ctx context.Context, types []TypeWord, sample int) (map[string]TypeCanon, error)
	CanonPredicates(ctx context.Context, preds []PredWording, sample int) (map[string]PredCanon, error)
	ConsensusSamples() int
}

// Viewer is a backend that draws independent readings of the corpus for consensus.
type Viewer interface {
	DiscoveryViews() int
	ForView(i int) Backend
}

// traits are the optional behaviours a backend has.
type traits interface {
	NeedsLexiconPasses() bool
	IndependentVerifier() bool
	Workers() int
}

// needsLexicon tells whether a backend learns type words from the corpus.
func needsLexicon(b Backend) bool {
	t, ok := b.(traits)
	return ok && t.NeedsLexiconPasses()
}

// independent tells whether a backend's verify is a second reading of its own.
func independent(b Backend) bool {
	t, ok := b.(traits)
	return ok && t.IndependentVerifier()
}

// workers is how many requests a backend may run at once when prefetching.
func workers(b Backend) int {
	t, ok := b.(traits)
	if !ok {
		return 0
	}
	return t.Workers()
}

// The model backend (backends/claude.py): the same narrow steps as the heuristic backend, answered by a model
// through the LLM port. Every call resolves its model, effort and token limit for its step (extract, verify,
// cluster, define, same_concept, choose_parent, curate, canon_types, canon_preds, taxonomy, questions, repair) from
// the request's Models, and a step the settings turn off falls back to the rule-based answer. Spend caps, provider
// choice and the ledger live in the LLM domain. This backend keeps one answer per distinct prompt in memory, so
// threads that ask the same question at once make one request.

// promptVersion is part of every cache key.
const promptVersion = "ccl-prompts-3"

// Meaning gives the embedding model of the context's scope for a run and its budget, nil when texts are compared by
// words there.
type Meaning func(ctx context.Context, runID string, budgetUSD float64) (docs.Embedder, error)

// modelConfig configures the model backend.
type modelConfig struct {
	Models      *commonv1.Models
	Gleanings   int
	Views       int
	Workers     int
	ValidTime   bool
	Examples    int  // how many solved examples a prompt shows
	Relations   int  // how many properties a prompt describes in full, all when 0
	Questions   bool // whether the questions that a text answers are read before its facts
	TreeBlock   int  // how many classes are arranged at once, all when 0
	Meaning     Meaning
	BudgetUSD   float64
	RunID       string
	CacheSalt   string
	SampleSalts map[string]string
}

// defaultModelConfig is the configuration the backend was tuned with: one gleaning pass, three readings, eight workers
// and valid time read by the model.
func defaultModelConfig() modelConfig {
	return modelConfig{Gleanings: 1, Views: 3, Workers: 8, ValidTime: true}
}

// answerCache holds one answer per distinct prompt and the requests in flight. older are the answers from before the
// last call of forget.
type answerCache struct {
	mu       sync.Mutex
	done     map[string]map[string]any
	older    map[string]map[string]any
	inflight map[string]*flight
}

// flight is a request under way. When done is closed, out is its answer (nil when the model gave no usable one), and
// failed says that there is none because the request itself failed.
type flight struct {
	done   chan struct{}
	out    map[string]any
	failed bool
}

// modelState is what the readings of one model backend count together.
type modelState struct {
	mu        sync.Mutex
	usage     Usage
	failures  []map[string]any
	timeStats map[string]int
	byWords   int // texts whose closest examples or properties were found by words, because the model did not answer
}

// Model is the model backend.
type Model struct {
	gen  llmgateway.Generator
	cfg  modelConfig
	st   *modelState
	ans  *answerCache
	view int
	h    *Heuristic
	free chan struct{} // a place for each request that may be under way, whichever step or reading asks
}

// newModel makes a model backend over the LLM port.
func newModel(gen llmgateway.Generator, cfg modelConfig) *Model {
	return &Model{gen: gen, cfg: cfg, h: NewHeuristic(), st: &modelState{timeStats: map[string]int{}},
		ans:  &answerCache{done: map[string]map[string]any{}, inflight: map[string]*flight{}},
		free: make(chan struct{}, max(1, cfg.Workers))}
}

// Again is the same backend with counters of its own. It shares the answers, so a prompt asked before costs nothing,
// unless salt is new: then the model answers afresh. The evaluations use it to measure how much runs differ.
func (b *Model) Again(salt string) Backend {
	c := *b
	c.st = &modelState{timeStats: map[string]int{}}
	c.cfg.CacheSalt = b.cfg.CacheSalt + salt
	return &c
}

// forget lets go of the answers that were there at the last call, and keeps the newer ones until the next.
func (b *Model) forget() {
	b.ans.mu.Lock()
	defer b.ans.mu.Unlock()
	b.ans.older, b.ans.done = b.ans.done, map[string]map[string]any{}
}

// Name names the backend by its extraction and judgement models.
func (b *Model) Name() string {
	ctx := context.Background()
	return "model:" + llmgateway.Resolve(ctx, "extract", b.cfg.Models).GetModel() + "+" +
		llmgateway.Resolve(ctx, "same_concept", b.cfg.Models).GetModel()
}

// Usage is what the backend's requests used so far.
func (b *Model) Usage() Usage {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	return b.st.usage
}

// Failures lists the requests that gave no usable answer (refusal, cut off, no or invalid JSON).
func (b *Model) Failures() []map[string]any {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	return append([]map[string]any(nil), b.st.failures...)
}

// failed counts one answer that cannot be used.
func (b *Model) failed(step, why string) {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	b.st.failures = append(b.st.failures, map[string]any{"step": step, "stop_reason": why})
}

// TimeStats counts the valid times the model gave: kept, or dropped and why.
func (b *Model) TimeStats() map[string]int {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	out := map[string]int{}
	maps.Copy(out, b.st.timeStats)
	return out
}

// tell adds the answers that could not be used, what became of the valid times, and how
// often words had to stand in for the embedding model, to a run's statistics.
func (b *Model) tell(stats map[string]any) {
	bad := map[string]any{}
	for _, f := range b.Failures() {
		k := fmt.Sprint(f["step"], ": ", f["stop_reason"])
		bad[k] = int(basic.Number(bad, k, 0)) + 1
	}
	if len(bad) > 0 {
		stats["model_failures"] = bad
	}
	b.st.mu.Lock()
	words := b.st.byWords
	b.st.mu.Unlock()
	if words > 0 {
		stats["ranked_by_words"] = words
	}
	if t := b.TimeStats(); len(t) > 0 {
		stats["valid_times"] = basic.Object(t)
	}
}

// NeedsLexiconPasses is false: a model names types in its own words.
func (b *Model) NeedsLexiconPasses() bool { return false }

// IndependentVerifier is true: verify is a second model reading the span.
func (b *Model) IndependentVerifier() bool { return true }

// Workers is how many requests may run at once when the pipeline prefetches.
func (b *Model) Workers() int { return b.cfg.Workers }

// ConsensusSamples is the number of independent answers per consolidation pass.
func (b *Model) ConsensusSamples() int { return 3 }

// DiscoveryViews is the number of independent readings discovery merges.
func (b *Model) DiscoveryViews() int { return b.cfg.Views }

// ForView is the same backend (answers, counters) drawing a separate extraction sample for reading i.
func (b *Model) ForView(i int) Backend {
	c := *b
	c.view = i
	return &c
}

// key is the cache key of one request.
func (b *Model) key(step string, spec *commonv1.ModelSpec, system, user string, sample int) string {
	salt := promptVersion + b.cfg.CacheSalt + b.cfg.SampleSalts[step]
	if b.view > 0 && (step == "extract" || step == "questions") {
		salt += fmt.Sprintf("#v%d", b.view)
	}
	if sample > 0 {
		salt += fmt.Sprintf("#s%d", sample)
	}
	raw, _ := json.Marshal([]any{salt, step, spec.GetModel(), spec.GetEffort(), system, user})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// call asks one step, once per distinct prompt even when threads ask at the same time, nil when the model gave
// no usable answer.
func (b *Model) call(ctx context.Context, step, system, user string, sample int, schema map[string]any) (
	map[string]any, error) {
	spec := llmgateway.Resolve(ctx, step, b.cfg.Models)
	k := b.key(step, spec, system, user, sample)
	v, mine, err := b.await(ctx, k, step)
	if err != nil || mine == nil {
		return v, err
	}
	mine.failed = true
	defer func() {
		b.ans.mu.Lock()
		defer b.ans.mu.Unlock()
		if mine.out != nil {
			b.ans.done[k] = mine.out
		}
		delete(b.ans.inflight, k)
		close(mine.done)
	}()
	out, err := b.request(ctx, step, spec, system, user, schema)
	if err != nil {
		return nil, err
	}
	mine.out, mine.failed = out, false
	return out, nil
}

// await returns the answer to a prompt when there is one, or waits for the thread that asks it. When nobody asks it, or
// the request of the one who did failed, the caller gets the flight to fly and must close it.
func (b *Model) await(ctx context.Context, k, step string) (map[string]any, *flight, error) {
	for {
		b.ans.mu.Lock()
		v, ok := b.ans.done[k]
		if !ok {
			v, ok = b.ans.older[k]
		}
		f := b.ans.inflight[k]
		if !ok && f == nil {
			f = &flight{done: make(chan struct{})}
			b.ans.inflight[k] = f
			b.ans.mu.Unlock()
			return nil, f, nil
		}
		b.ans.mu.Unlock()
		if ok {
			b.hit(step)
			return v, nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-f.done:
		}
		if !f.failed {
			return f.out, nil, nil
		}
	}
}

// hit counts an answer that was there already.
func (b *Model) hit(step string) {
	b.st.mu.Lock()
	b.st.usage.CacheHits++
	b.st.mu.Unlock()
	telemetry.Count("argus.llm.cache_hits", 1, map[string]string{"step": step})
}

// mostTokens is the longest answer asked for after a shorter one was cut off.
const mostTokens = 64000

// request sends one structured request to the LLM port. An answer that was cut off is asked for once more with four
// times the room: how much a model thinks before it answers differs widely between models.
func (b *Model) request(ctx context.Context, step string, spec *commonv1.ModelSpec, system, user string,
	schema map[string]any) (map[string]any, error) {
	st, err := structpb.NewStruct(schema)
	if err != nil {
		return nil, err
	}
	cc := &gatewayv1.CallContext{Step: step, RunId: b.cfg.RunID, BudgetUsd: b.cfg.BudgetUSD}
	if s, ok := scope.From(ctx); ok {
		cc.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	req := &gatewayv1.GenerateRequest{Context: cc, Model: spec, System: system, MaxTokens: spec.GetMaxTokens(),
		OutputSchema: st, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: user}}}}}}
	resp, err := b.send(ctx, req)
	if err != nil {
		return nil, err
	}
	if n := req.GetMaxTokens(); resp.GetStopReason() == "max_tokens" && n > 0 && n < mostTokens {
		more := proto.CloneOf(req)
		more.MaxTokens = min(4*n, mostTokens)
		if resp, err = b.send(ctx, more); err != nil {
			return nil, err
		}
	}
	return b.structured(step, resp), nil
}

// send asks the model once and counts what it used. It waits until fewer requests than workers are under way.
func (b *Model) send(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	select {
	case b.free <- struct{}{}:
		defer func() { <-b.free }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	resp, err := b.gen.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	u := resp.GetUsage()
	b.st.usage.Calls++
	b.st.usage.InputTokens += int(u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens())
	b.st.usage.OutputTokens += int(u.GetOutputTokens())
	b.st.usage.CostUSD = basic.Round(b.st.usage.CostUSD+u.GetCostUsd(), 6)
	return resp, nil
}

// structured is the JSON of an answer, nil when it cannot be used, which is noted.
func (b *Model) structured(step string, resp *gatewayv1.GenerateResponse) map[string]any {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	if r := resp.GetStopReason(); r == "refusal" || r == "max_tokens" {
		b.st.failures = append(b.st.failures, map[string]any{"step": step, "stop_reason": r})
		return nil
	}
	if resp.GetStructured() != nil {
		return resp.GetStructured().AsMap()
	}
	for _, p := range resp.GetContent() {
		if t := p.GetText(); t != "" {
			var out map[string]any
			if json.Unmarshal([]byte(t), &out) != nil {
				b.st.failures = append(b.st.failures, map[string]any{"step": step, "stop_reason": "invalid_json"})
				return nil
			}
			return out
		}
	}
	b.st.failures = append(b.st.failures, map[string]any{"step": step, "stop_reason": "no_text"})
	return nil
}

// promptJSON writes a value as JSON for a prompt, with a space after each colon and comma. Kept answers of a model are
// found by their prompt, so the text must not change.
func promptJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	s := strings.TrimSuffix(buf.String(), "\n")
	if m, ok := v.(map[string]any); ok {
		parts := make([]string, 0, len(m))
		for _, k := range basic.SortedKeys(m) {
			parts = append(parts, promptJSON(k)+": "+promptJSON(m[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if xs, ok := v.([]any); ok {
		parts := make([]string, len(xs))
		for i, x := range xs {
			parts[i] = promptJSON(x)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return s
}

// gstr reads a string field of an answer.
func gstr(m map[string]any, k string) string {
	if s, ok := m[k].(string); ok {
		return s
	}
	if m[k] == nil {
		return ""
	}
	return fmt.Sprint(m[k])
}

// glist reads a list field of an answer.
func glist(m map[string]any, k string) []map[string]any {
	xs, _ := m[k].([]any)
	var out []map[string]any
	for _, x := range xs {
		if mm, ok := x.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// Define writes a one-sentence glossary definition.
func (b *Model) Define(ctx context.Context, card ConceptCard, usages []string) (string, error) {
	if card.Definition != "" {
		return card.Definition, nil
	}
	if !settings.LLMOn(ctx, "define") {
		return b.h.Define(ctx, card, usages)
	}
	var us []string
	for _, u := range usages[:min(5, len(usages))] {
		us = append(us, "- "+u)
	}
	user := prompts.Fill("extraction/define_message", "kind", card.kind(), "label", card.Label,
		"examples", basic.QuoteList(card.Examples[:min(5, len(card.Examples))]), "usages", strings.Join(us, "\n"))
	data, err := b.call(ctx, "define", stepPrompt(ctx, "define").System, user, 0,
		objSchema(map[string]any{"definition": tString}))
	if err != nil {
		return "", err
	}
	if d := gstr(data, "definition"); d != "" {
		return d, nil
	}
	return card.Label + " (definition pending review).", nil
}

// cardText renders a concept card for a prompt.
func cardText(c ConceptCard) string {
	def := cmp.Or(c.Definition, "n/a")
	ex := cmp.Or(strings.Join(c.Examples[:min(6, len(c.Examples))], ", "), "n/a")
	if len(c.Quotes) > 0 {
		return prompts.Fill("extraction/concept_group", "label", c.Label, "others",
			cmp.Or(strings.Join(c.Others, ", "), "n/a"), "definition", def, "examples", ex, "quotes",
			strings.Join(c.Quotes, " / "))
	}
	return prompts.Fill("extraction/concept", "label", c.Label, "definition", def, "examples", ex)
}

// SameConcept decides how A relates to B: same, narrower, broader or different.
func (b *Model) SameConcept(ctx context.Context, a, c ConceptCard) (string, float64, error) {
	if !settings.LLMOn(ctx, "same_concept") {
		return b.h.SameConcept(ctx, a, c)
	}
	data, err := b.call(ctx, "same_concept", stepPrompt(ctx, "same_concept").System,
		prompts.Fill("extraction/same_concept_message", "kind", a.kind(), "a", cardText(a), "b", cardText(c)),
		0, objSchema(map[string]any{
			"verdict": tEnum("same", "narrower", "broader", "different"), "confidence": tNumber}))
	if err != nil || data == nil {
		return "different", 0, err
	}
	return gstr(data, "verdict"), basic.Number(data, "confidence", 0), nil
}

// ChooseParent picks the direct parent among candidates, -1 when none qualifies.
func (b *Model) ChooseParent(ctx context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error) {
	if len(cands) == 0 {
		return -1, 0, nil
	}
	if !settings.LLMOn(ctx, "choose_parent") {
		return b.h.ChooseParent(ctx, child, cands)
	}
	opts := make([]string, len(cands))
	for i, c := range cands {
		def := c.Definition
		if def == "" {
			def = "n/a"
		}
		opts[i] = fmt.Sprintf("%d. %s: %s", i, c.Label, def)
	}
	data, err := b.call(ctx, "choose_parent", stepPrompt(ctx, "choose_parent").System,
		prompts.Fill("extraction/choose_parent_message", "class", cardText(child), "candidates",
			strings.Join(opts, "\n")), 0,
		objSchema(map[string]any{"index": tInteger, "confidence": tNumber}))
	if err != nil {
		return -1, 0, err
	}
	i := int(basic.Number(data, "index", -1))
	if data == nil || i < 0 || i >= len(cands) {
		return -1, basic.Number(data, "confidence", 0), nil
	}
	return i, basic.Number(data, "confidence", 0), nil
}

// factText renders a fact for a prompt.
func factText(f *RawFact) string {
	tail := f.Value
	if f.HasObject {
		tail = f.Object
	} else if !f.HasValue {
		tail = "None"
	}
	return "(" + f.Subject + ") -[" + f.Predicate + "]-> (" + tail + "), status: " + f.Status
}

// Verify checks one fact against its span with a second model reading.
func (b *Model) Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error) {
	if !settings.LLMOn(ctx, "verify") {
		return b.h.Verify(ctx, f, span)
	}
	c := ""
	if f.Context != "" {
		c = prompts.Fill("extraction/verify_context", "text", f.Context) + "\n\n"
	}
	data, err := b.call(ctx, "verify", prompts.Text("extraction/verify"),
		prompts.Fill("extraction/verify_message", "context", c, "span", span, "fact", factText(f)), 0,
		objSchema(map[string]any{"supported": tBool,
			"confidence": tNumber}))
	if err != nil || data == nil {
		return false, 0, err
	}
	ok, _ := data["supported"].(bool)
	return ok, basic.Number(data, "confidence", 0), nil
}

// JudgeModel is the model that grades extractions.
func (b *Model) JudgeModel() string {
	return llmgateway.Resolve(context.Background(), "judge", b.cfg.Models).GetModel()
}

// JudgeEntailment asks a stronger model than the extractor whether cited evidence entails a fact, and why. The
// evaluations use it on samples.
func (b *Model) JudgeEntailment(ctx context.Context, f *RawFact, evidence string) (bool, string, error) {
	data, err := b.call(ctx, "judge", prompts.Text("extraction/judge"),
		prompts.Fill("extraction/judge_message", "evidence", evidence, "fact", factText(f)), 0,
		objSchema(map[string]any{"entailed": tBool,
			"reason": tString}))
	if err != nil {
		return false, "", err
	}
	if data == nil {
		return false, "judge unavailable", nil
	}
	ok, _ := data["entailed"].(bool)
	return ok, gstr(data, "reason"), nil
}

// ClusterEntities groups records that name one real-world entity, every index lands in exactly one group.
func (b *Model) ClusterEntities(ctx context.Context, names []string) ([][]int, error) {
	if !settings.LLMOn(ctx, "cluster") {
		return b.h.ClusterEntities(ctx, names)
	}
	lines := make([]string, len(names))
	for i, n := range names {
		lines[i] = fmt.Sprintf("%d. %s", i, promptJSON(map[string]any{"name": n}))
	}
	data, err := b.call(ctx, "cluster", stepPrompt(ctx, "cluster").System,
		prompts.Fill("extraction/cluster_message", "names", strings.Join(lines, "\n")), 0,
		objSchema(map[string]any{
			"groups": tArray(tArray(tInteger))}))
	if err != nil {
		return nil, err
	}
	xs, _ := data["groups"].([]any)
	seen := map[int]bool{}
	var out [][]int
	for _, g := range xs {
		ys, _ := g.([]any)
		grp := []int{}
		for _, y := range ys {
			i := int(basic.Number(map[string]any{"i": y}, "i", -1))
			seen[i] = true
			if i >= 0 && i < len(names) {
				grp = append(grp, i)
			}
		}
		out = append(out, grp)
	}
	for i := range names {
		if !seen[i] {
			out = append(out, []int{i})
		}
	}
	return out, nil
}

var (
	_ Backend      = (*Model)(nil)
	_ Consolidator = (*Model)(nil)
	_ Viewer       = (*Model)(nil)
	_ traits       = (*Model)(nil)
	_ Repairer     = (*Model)(nil)
	_ treeProposer = (*Model)(nil)
)

// Extraction and consolidation by the model backend: the extraction prompt with the schema, optional valid time
// and targeted pairs or entities, gleaning passes that ask only for what the first answer missed, grounding of
// mentions and quotes in the chunk, and the global consolidation passes over the vocabulary.

var (
	tString  = map[string]any{"type": "string"}
	tNumber  = map[string]any{"type": "number"}
	tBool    = map[string]any{"type": "boolean"}
	tInteger = map[string]any{"type": "integer"}
)

// tEnum is a string schema with fixed values.
func tEnum(vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": basic.Anys(vals)}
}

// tArray is an array schema.
func tArray(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

// objSchema is a closed object schema whose properties are all required, in sorted order.
func objSchema(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": basic.Anys(basic.SortedKeys(props)),
		"additionalProperties": false}
}

// extractSchema is the answer schema of the extraction step, with the valid-time fields when asked.
func extractSchema(timed bool) map[string]any {
	fact := map[string]any{"subject": tString, "subject_type": tString, "predicate": tString, "object": tString,
		"object_type": tString, "value": tString,
		"datatype": tEnum("", "string", "integer", "number", "money", "date", "boolean"),
		"status":   tEnum(knowledge.Stances...), "quote": tString, "sentence": tString, "speaker": tString,
		"confidence": tNumber}
	if timed {
		fact["valid_from"], fact["valid_to"], fact["time_phrase"] = tString, tString, tString
	}
	return objSchema(map[string]any{
		"mentions": tArray(objSchema(map[string]any{"text": tString, "type": tString})),
		"facts":    tArray(objSchema(fact)),
		"hints": tArray(objSchema(map[string]any{"kind": tEnum("subclass", "synonym", "definition"), "a": tString,
			"b": tString, "quote": tString}))})
}

// Prepare reads the document's title, date, head and targets (with what the rules need, for a fallback).
func (b *Model) Prepare(ctx context.Context, chunks []Chunk) map[string]any {
	out := b.h.Prepare(ctx, chunks)
	out["title"], out["date"], out["head"] = "", "", ""
	if len(chunks) == 0 {
		return out
	}
	meta := chunks[0].DocMeta
	out["title"], out["date"] = gstr(meta, "title"), gstr(meta, "date")
	out["head"] = sl(chunks[0].Text, 0, 400)
	out["focus_entities"], out["focus_pairs"] = meta["focus_entities"], meta["focus_pairs"]
	return out
}

// renderSchema writes the slice of the ontology shown to the extractor. With brief the properties are only named.
func renderSchema(s *SchemaView, brief bool) []string {
	lines := []string{"", "Classes:"}
	for _, c := range s.Classes {
		var extra []string
		if len(c.Aliases) > 0 {
			extra = append(extra, "also: "+strings.Join(c.Aliases, ", "))
		}
		if c.Parent != "" {
			extra = append(extra, "kind of "+c.Parent)
		}
		if len(c.Examples) > 0 {
			extra = append(extra, "e.g. "+strings.Join(c.Examples[:min(3, len(c.Examples))], ", "))
		}
		line := "- " + c.Label + ": " + c.Definition
		if len(extra) > 0 {
			line += " (" + strings.Join(extra, "; ") + ")"
		}
		lines = append(lines, line)
	}
	lines = append(lines, "Properties:")
	line := propLine
	if brief {
		line = briefLine
	}
	for _, p := range s.Properties {
		lines = append(lines, line(p))
	}
	if len(s.Classes) == 0 && len(s.Properties) == 0 {
		lines = []string{"", "The ontology is empty so far."}
	}
	return lines
}

// propLine writes one property of the schema.
func propLine(p SchemaProperty) string {
	var al, inv []string
	for _, a := range p.Aliases {
		if strings.HasPrefix(a, "~") {
			inv = append(inv, a[1:])
		} else {
			al = append(al, a)
		}
	}
	enum := ""
	if len(p.EnumValues) > 0 {
		enum = "; one of " + basic.QuoteList(p.EnumValues)
	}
	line := "- " + p.Label + " (" + p.Domain + " -> " + p.Range + enum + "): " + p.Definition
	if len(al) > 0 {
		line += " Also worded: " + strings.Join(al, ", ") + "."
	}
	if len(inv) > 0 {
		line += " Inverse wordings (swap subject and object): " + strings.Join(inv, ", ") + "."
	}
	return line
}

// schemaText is the schema part of the extraction prompt.
func schemaText(s *SchemaView, brief bool) string {
	lines := renderSchema(s, brief)
	if len(s.TypeLexicon) > 0 {
		lex := s.TypeLexicon[:min(60, len(s.TypeLexicon))]
		lines = append(lines, "Type words seen so far: "+strings.Join(lex, ", "))
	}
	if len(s.Forbidden) > 0 {
		lines = append(lines, prompts.Fill("extraction/rejected_types", "names", strings.Join(s.Forbidden, ", ")))
	}
	if len(s.ForbiddenProperties) > 0 {
		lines = append(lines, prompts.Fill("extraction/rejected_predicates", "names",
			strings.Join(s.ForbiddenProperties, ", ")))
	}
	if len(s.Examples) > 0 {
		var es []string
		for _, e := range s.Examples[max(0, len(s.Examples)-12):] {
			es = append(es, "- "+promptJSON(e))
		}
		lines = append(lines, prompts.Fill("extraction/corrections", "corrections", strings.Join(es, "\n")))
	}
	return strings.Join(lines, "\n")
}

// extractPrompts are the system and user prompts of one chunk's extraction.
func (b *Model) extractPrompts(ctx context.Context, ch Chunk, s *SchemaView, docCtx map[string]any) (string, string) {
	date := gstr(docCtx, "date")
	if date == "" {
		date = "unknown"
	}
	focus := ""
	if pairs := anyPairs(docCtx["focus_pairs"]); len(pairs) > 0 {
		var ls []string
		for _, p := range pairs {
			ls = append(ls, "- "+promptJSON(p[0])+" -> "+promptJSON(p[1]))
		}
		focus = "\n" + prompts.Fill("extraction/pairs", "pairs", strings.Join(ls, "\n"))
	} else if es, _ := docCtx["focus_entities"].([]any); len(es) > 0 {
		focus = "\n" + prompts.Fill("extraction/entities", "entities", promptJSON(es))
	}
	if days := spokenDays(ch.Text, date); days != "" {
		focus = "\n" + prompts.Fill("extraction/days", "days", days) + focus
	}
	if ch.TableHeader != "" {
		focus = "\n" + prompts.Fill("extraction/table", "header", ch.TableHeader) + focus
	}
	focus += b.shortlistPart(ctx, ch, s)
	user := prompts.Fill("extraction/extract_message", "title", gstr(docCtx, "title"), "source", ch.SourceType,
		"date", date, "text", ch.Text, "focus", focus)
	return extractSystem(ctx, s, b.cfg.ValidTime, b.short(s)), b.solvedPart(ctx, ch, s) + user
}

// spokenDays are the times that a text counts from its date, each with its days, empty without any.
func spokenDays(text, date string) string {
	var out []string
	for _, x := range knowledge.SpokenDays(text, date) {
		out = append(out, fmt.Sprintf("%q is %s", x.Phrase, x.Days))
	}
	return strings.Join(out, ", ")
}

// anyPairs reads a list of name pairs.
func anyPairs(v any) [][2]any {
	var out [][2]any
	switch xs := v.(type) {
	case []any:
		for _, x := range xs {
			if p, ok := x.([]any); ok && len(p) >= 2 {
				out = append(out, [2]any{p[0], p[1]})
			}
		}
	case [][2]string:
		for _, p := range xs {
			out = append(out, [2]any{p[0], p[1]})
		}
	}
	return out
}

// tailOf is what a fact of an answer says about its subject: the object, else the value.
func tailOf(f map[string]any) string {
	if o := gstr(f, "object"); o != "" {
		return o
	}
	return gstr(f, "value")
}

// factKeyOf identifies a fact of an answer for gleaning.
func factKeyOf(f map[string]any) [3]string {
	return [3]string{strings.ToLower(gstr(f, "subject")), strings.ToLower(gstr(f, "predicate")),
		strings.ToLower(tailOf(f))}
}

// Extract reads one chunk. A gleaning pass shows the first answer and asks only for what it missed.
func (b *Model) Extract(ctx context.Context, ch Chunk, s *SchemaView, docCtx map[string]any) (*Extraction, error) {
	if !settings.LLMOn(ctx, "extract") {
		return b.h.Extract(ctx, ch, s, docCtx)
	}
	system, user := b.extractPrompts(ctx, ch, s, docCtx)
	asked, err := b.questionsPart(ctx, ch, docCtx)
	if err != nil {
		return nil, err
	}
	user += asked
	schema := extractSchema(b.cfg.ValidTime)
	data, err := b.call(ctx, "extract", system, user, 0, schema)
	if err != nil {
		return nil, err
	}
	for i := 0; data != nil && i < b.cfg.Gleanings; i++ {
		more, err := b.glean(ctx, system, user, schema, data)
		if err != nil {
			return nil, err
		}
		if more == nil {
			break
		}
		data = more
	}
	out := &Extraction{}
	if data == nil {
		out.Failed = true
		return out, nil
	}
	b.mentions(ch, data, out)
	b.facts(ch, data, out)
	for _, h := range glist(data, "hints") {
		q := strings.TrimSpace(gstr(h, "quote"))
		pos := 0
		if q != "" {
			pos = max(0, find(ch.Text, q, 0))
		}
		if gstr(h, "a") != "" && gstr(h, "b") != "" {
			out.Hints = append(out.Hints, TypeHint{Kind: gstr(h, "kind"), A: gstr(h, "a"), B: gstr(h, "b"), Quote: q,
				Start: pos, End: pos + utf8.RuneCountInString(q)})
		}
	}
	return out, nil
}

// glean asks for the facts the answer so far missed, nil when it found nothing new.
func (b *Model) glean(ctx context.Context, system, user string, schema, data map[string]any) (map[string]any,
	error) {
	var found []string
	have := map[[3]string]bool{}
	for _, f := range glist(data, "facts") {
		found = append(found, "- ("+gstr(f, "subject")+") -["+gstr(f, "predicate")+"]-> ("+tailOf(f)+")")
		have[factKeyOf(f)] = true
	}
	listing := strings.Join(found, "\n")
	if listing == "" {
		listing = "(none)"
	}
	more, err := b.call(ctx, "extract", system, user+"\n\n"+prompts.Fill("extraction/again", "found", listing), 0,
		schema)
	if err != nil {
		return nil, err
	}
	var fresh []any
	for _, f := range glist(more, "facts") {
		if !have[factKeyOf(f)] {
			fresh = append(fresh, f)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	join := func(k string, extra []any) []any {
		a, _ := data[k].([]any)
		return append(append([]any(nil), a...), extra...)
	}
	mm, _ := more["mentions"].([]any)
	hh, _ := more["hints"].([]any)
	return map[string]any{"mentions": join("mentions", mm), "facts": join("facts", fresh),
		"hints": join("hints", hh)}, nil
}

// mentions grounds every mention of the answer at each place the chunk names it.
func (b *Model) mentions(ch Chunk, data map[string]any, out *Extraction) {
	seen := map[[2]int]bool{}
	for _, m := range glist(data, "mentions") {
		name := strings.TrimSpace(gstr(m, "text"))
		if name == "" {
			continue
		}
		n := utf8.RuneCountInString(name)
		for at := find(ch.Text, name, 0); at >= 0; at = find(ch.Text, name, at+n) {
			if !seen[[2]int{at, at + n}] {
				seen[[2]int{at, at + n}] = true
				out.Mentions = append(out.Mentions, Mention{Text: name, Start: at, End: at + n,
					TypeLabel: strings.ToLower(gstr(m, "type"))})
			}
		}
	}
}

// facts reads the facts of the answer whose quote is in the chunk, and counts the others.
func (b *Model) facts(ch Chunk, data map[string]any, out *Extraction) {
	for _, f := range glist(data, "facts") {
		start, end, ok := findQuote(ch.Text, gstr(f, "quote"))
		if !ok {
			out.Dropped++
			continue
		}
		if rf := b.rawFact(ch, f, start, end); rf != nil {
			out.Facts = append(out.Facts, rf)
		}
	}
}

// rawFact reads one fact of the answer whose quote is at [start, end) of the chunk, nil when it says nothing or its
// status is none that exists.
func (b *Model) rawFact(ch Chunk, f map[string]any, start, end int) *RawFact {
	if gstr(f, "subject") == "" || gstr(f, "predicate") == "" {
		return nil
	}
	obj, val := strings.TrimSpace(gstr(f, "object")), strings.TrimSpace(gstr(f, "value"))
	if obj == "" && val == "" {
		return nil
	}
	status := cmp.Or(strings.ToLower(strings.TrimSpace(gstr(f, "status"))), "asserted")
	if !slices.Contains(knowledge.Stances, status) {
		b.failed("extract", "unknown_status")
		return nil
	}
	rf := &RawFact{Subject: strings.TrimSpace(gstr(f, "subject")),
		SubjectType: strings.ToLower(gstr(f, "subject_type")),
		Predicate:   strings.ToLower(strings.TrimSpace(gstr(f, "predicate"))),
		ObjectType:  strings.ToLower(gstr(f, "object_type")),
		Status:      status, Quote: sl(ch.Text, start, end), Start: start, End: end, Speaker: gstr(f, "speaker"),
		Sentence:   strings.TrimSpace(gstr(f, "sentence")),
		Confidence: max(0, min(1, basic.Number(f, "confidence", 0.8)))}
	if obj != "" {
		rf.Object, rf.HasObject = obj, true
	} else {
		rf.Value, rf.HasValue, rf.Datatype = val, true, gstr(f, "datatype")
	}
	if b.cfg.ValidTime {
		b.validTime(rf, f, ch.Text, val)
	}
	return rf
}

// validTime keeps the valid interval the model read only when it is well formed and grounded: both days parse,
// from is before to, the phrase it cites is in the text and is not the fact's own value. Anything else is
// dropped (and counted), and the rule-based reader gets its turn downstream.
func (b *Model) validTime(rf *RawFact, f map[string]any, text, value string) {
	vf, vt, phrase := strings.TrimSpace(gstr(f, "valid_from")), strings.TrimSpace(gstr(f, "valid_to")),
		strings.TrimSpace(gstr(f, "time_phrase"))
	if vf == "" && vt == "" {
		rf.TimeRead = "none"
		return
	}
	why := ""
	switch {
	case !isDay(vf) || !isDay(vt):
		why = "bad_date"
	case vf != "" && vt != "" && vf >= vt:
		why = "empty_interval"
	case phrase == "" || !strings.Contains(textutil.NormText(text), textutil.NormText(phrase)):
		why = "no_phrase"
	case value != "" && strings.Contains(textutil.NormText(value), textutil.NormText(phrase)):
		why = "phrase_is_value"
	}
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	if why != "" {
		b.st.timeStats[why]++
		rf.TimeRead = "dropped"
		return
	}
	b.st.timeStats["kept"]++
	rf.ValidFrom, rf.ValidTo, rf.TimePhrase, rf.TimeRead = vf, vt, phrase, "read"
}

// isDay tells whether a model gave a day of the calendar, or none.
func isDay(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return s == "" || err == nil
}

// CanonTypes is one global pass over every type word: label to canonical label, kind and parent.
func (b *Model) CanonTypes(ctx context.Context, types []TypeWord, sample int) (map[string]TypeCanon, error) {
	if !settings.LLMOn(ctx, "canon_types") {
		return nil, nil
	}
	lines := make([]string, len(types))
	for i, t := range types {
		lines[i] = fmt.Sprintf("T%d | %s | %d entities | e.g. %s", i, t.Label, t.N,
			strings.Join(t.Examples[:min(4, len(t.Examples))], ", "))
	}
	data, err := b.call(ctx, "canon_types", stepPrompt(ctx, "canon_types").System,
		prompts.Fill("extraction/canon_types_message", "words", strings.Join(lines, "\n")), sample,
		objSchema(map[string]any{"types": tArray(objSchema(map[string]any{"id": tInteger,
			"kind": tEnum("class", "value", "drop"), "canonical": tString, "parent": tString}))}))
	if err != nil {
		return nil, err
	}
	out := map[string]TypeCanon{}
	for _, t := range glist(data, "types") {
		id := int(basic.Number(t, "id", -1))
		if id < 0 || id >= len(types) {
			continue
		}
		lab := types[id].Label
		c := strings.ToLower(strings.TrimSpace(cmp.Or(gstr(t, "canonical"), lab)))
		out[lab] = TypeCanon{Canonical: c, Kind: gstr(t, "kind"),
			Parent: strings.ToLower(strings.TrimSpace(gstr(t, "parent")))}
	}
	return out, nil
}

// CanonPredicates is one global pass over every predicate wording per type signature: key to canonical wording,
// whether it reads backwards and whether it is single valued.
func (b *Model) CanonPredicates(ctx context.Context, preds []PredWording, sample int) (map[string]PredCanon, error) {
	if !settings.LLMOn(ctx, "canon_preds") {
		return nil, nil
	}
	lines := make([]string, len(preds))
	for i, p := range preds {
		st, ot := p.SubjectType, p.ObjectType
		if st == "" {
			st = "?"
		}
		if ot == "" {
			ot = "?"
		}
		lines[i] = fmt.Sprintf("P%d | %s | %s -> %s | %d facts | e.g. %s", i, p.Label, st, ot, p.N,
			sl(p.Example, 0, 160))
	}
	data, err := b.call(ctx, "canon_preds", stepPrompt(ctx, "canon_preds").System,
		prompts.Fill("extraction/canon_preds_message", "predicates", strings.Join(lines, "\n")), sample,
		objSchema(map[string]any{"predicates": tArray(objSchema(map[string]any{"id": tInteger, "canonical": tString,
			"inverse": tBool, "single_valued": tBool}))}))
	if err != nil {
		return nil, err
	}
	out := map[string]PredCanon{}
	for _, q := range glist(data, "predicates") {
		id := int(basic.Number(q, "id", -1))
		c := strings.ToLower(strings.TrimSpace(gstr(q, "canonical")))
		if id < 0 || id >= len(preds) || c == "" {
			continue
		}
		inv, _ := q["inverse"].(bool)
		one, _ := q["single_valued"].(bool)
		out[preds[id].Key] = PredCanon{Canonical: c, Inverse: inv, SingleValued: one}
	}
	return out, nil
}

// ProposeParents is the taxonomy step on a bare list of type names: each type's direct parents among the others. A list
// that is longer than a block is arranged block by block.
func (b *Model) ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	if !settings.LLMOn(ctx, "taxonomy") {
		return map[string][]string{}, nil
	}
	if b.cfg.TreeBlock > 0 && len(types) > b.cfg.TreeBlock {
		return b.inBlocks(ctx, types, sample)
	}
	return b.arrange(ctx, types, sample)
}

// arrange has the model arrange a list of types that it sees at once.
func (b *Model) arrange(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	lines := make([]string, len(types))
	for i, t := range types {
		lines[i] = fmt.Sprintf("T%d | %s", i, t)
	}
	data, err := b.call(ctx, "taxonomy", stepPrompt(ctx, "taxonomy").System,
		prompts.Fill("extraction/taxonomy_message", "types", strings.Join(lines, "\n")), sample,
		parentsSchema())
	if err != nil {
		return nil, err
	}
	return parentsIn(data, types), nil
}

// parentsSchema is the answer schema of the taxonomy step.
func parentsSchema() map[string]any {
	return objSchema(map[string]any{"types": tArray(objSchema(map[string]any{"id": tInteger,
		"parents": tArray(tInteger)}))})
}

// parentsIn reads the parents of an answer, whose ids are places in a list of types.
func parentsIn(data map[string]any, types []string) map[string][]string {
	out := map[string][]string{}
	for _, t := range glist(data, "types") {
		id := int(basic.Number(t, "id", -1))
		if id < 0 || id >= len(types) {
			continue
		}
		var ps []string
		xs, _ := t["parents"].([]any)
		for _, x := range xs {
			if p := int(basic.Number(map[string]any{"p": x}, "p", -1)); p >= 0 && p < len(types) && p != id {
				ps = append(ps, types[p])
			}
		}
		if len(ps) > 0 {
			out[types[id]] = ps
		}
	}
	return out
}

// Curate turns an ontology edit request into operations that refer to elements by label.
func (b *Model) Curate(ctx context.Context, message string, classes, props []map[string]any) ([]map[string]any,
	error) {
	if !settings.LLMOn(ctx, "curate") {
		return nil, nil
	}
	cl, pr := curateLists(classes, props)
	data, err := b.call(ctx, "curate", stepPrompt(ctx, "curate").System,
		prompts.Fill("extraction/curate_message", "classes", basic.QuoteList(cl), "properties", basic.QuoteList(pr),
			"request", message), 0, curateSchema())
	if err != nil {
		return nil, err
	}
	var ops []map[string]any
	for _, o := range glist(data, "ops") {
		ops = append(ops, curateOp(o))
	}
	return ops, nil
}

// curateLists describes the live classes (with their parents) and properties for the curate prompt.
func curateLists(classes, props []map[string]any) ([]string, []string) {
	ids := map[string]string{}
	for _, c := range classes {
		ids[gstr(c, "id")] = gstr(c, "label")
	}
	var cl, pr []string
	for _, c := range classes {
		if gstr(c, "status") != "deprecated" {
			par, ok := ids[gstr(c, "parent")]
			if !ok {
				par = "none"
			}
			cl = append(cl, gstr(c, "label")+" (parent: "+par+")")
		}
	}
	for _, p := range props {
		if gstr(p, "status") != "deprecated" {
			pr = append(pr, gstr(p, "label"))
		}
	}
	return cl, pr
}

// curateOp drops an answered op's empty fields and turns a split's labels into new classes.
func curateOp(o map[string]any) map[string]any {
	op := map[string]any{}
	for k, v := range o {
		if s, ok := v.(string); ok && s == "" {
			continue
		}
		if xs, ok := v.([]any); ok && len(xs) == 0 {
			continue
		}
		if v != nil {
			op[k] = v
		}
	}
	if op["op"] == "split" {
		var into []any
		xs, _ := o["into"].([]any)
		for _, x := range xs {
			into = append(into, map[string]any{"label": x})
		}
		op["into"] = into
	}
	return op
}

// curateSchema is the answer schema of the curate step.
func curateSchema() map[string]any {
	return objSchema(map[string]any{"ops": tArray(objSchema(map[string]any{
		"op": tEnum("rename", "merge", "split", "set_parent", "deprecate", "add_class", "lock", "set_definition",
			"add_alias"),
		"target": tString, "source": tString, "label": tString, "parent": tString, "definition": tString,
		"alias": tString, "into": tArray(tString)}))})
}

// The instructions of the steps that a model does here, with what people say put in. The calls and the preview for
// people use the same functions, so people see what a model is sent.

// stepPrompt is the prompt of a step that people guide, but for extract, which also shows the ontology.
func stepPrompt(ctx context.Context, step string) guidance.Prompt {
	var p guidance.Prompt
	part := guidance.Ontology
	switch step {
	case "canon_types":
		p.System = prompts.Fill("extraction/canon_types", "ontology", guidance.Standard(ctx, guidance.Ontology))
		p.Message = prompts.Form("extraction/canon_types_message")
	case "canon_preds":
		p.System, p.Message = prompts.Text("extraction/canon_preds"), prompts.Form("extraction/canon_preds_message")
	case "define":
		p.System, p.Message = prompts.Text("extraction/define"), prompts.Form("extraction/define_message")
	case "same_concept":
		p.System, p.Message = prompts.Text("extraction/same_concept"), prompts.Form("extraction/same_concept_message")
	case "choose_parent":
		p.System, p.Message = prompts.Text("extraction/choose_parent"), prompts.Form("extraction/choose_parent_message")
	case "taxonomy":
		p.System, p.Message = prompts.Text("extraction/taxonomy"), prompts.Form("extraction/taxonomy_message")
	case "graft":
		p.System, p.Message = prompts.Text("extraction/graft"), prompts.Form("extraction/graft_message")
	case "questions":
		p.System, p.Message = prompts.Text("extraction/questions"), prompts.Form("extraction/questions_message")
		part = guidance.Facts
	case "repair":
		p.System, p.Message = prompts.Text("extraction/repair"), prompts.Form("extraction/repair_message")
		part = guidance.Facts
	case "curate":
		p.System, p.Message = prompts.Text("extraction/curate"), prompts.Form("extraction/curate_message")
	case "cluster":
		p.System, p.Message = prompts.Text("extraction/cluster"), prompts.Form("extraction/cluster_message")
		part = guidance.Entities
	default:
		return p
	}
	p.System = guidance.Add(ctx, p.System, part)
	return p
}

// standardLines is the standard text of a part as lines of the extraction prompt, none where people replaced it.
func standardLines(ctx context.Context, p *guidance.Part) string {
	if t := guidance.Standard(ctx, p); t != "" {
		return t + "\n"
	}
	return ""
}

// extractSystem is the instructions for reading a text against an ontology. With timed it also reads when a fact held,
// and with brief the properties are only named.
func extractSystem(ctx context.Context, s *SchemaView, timed, brief bool) string {
	mode, tr := prompts.Text("extraction/open"), ""
	if s.Closed {
		mode = prompts.Text("extraction/closed")
	}
	if timed {
		tr = prompts.Text("extraction/time") + "\n"
	}
	system := prompts.Fill("extraction/extract", "facts", standardLines(ctx, guidance.Facts), "entities",
		standardLines(ctx, guidance.Entities), "time", tr, "mode", mode, "schema", schemaText(s, brief))
	return guidance.Add(ctx, system, guidance.Facts, guidance.Entities)
}

// Prompt shows the prompt of a step in the context's scope. That of extract holds the ontology as it is now, the way
// a text is read once there is one.
func (s *Service) Prompt(ctx context.Context, step string) (guidance.Prompt, error) {
	if step != "extract" {
		return stepPrompt(ctx, step), nil
	}
	b, err := s.bind(ctx, nil)
	if err != nil {
		return guidance.Prompt{}, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return guidance.Prompt{}, err
	}
	view, err := SchemaViewOf(ctx, o, b.k.Review(), len(o.ActiveClasses()) > 0, nil)
	if err != nil {
		return guidance.Prompt{}, err
	}
	timed := settings.Effective(ctx).GetExtraction().GetReadValidTime()
	be, err := s.Backend(ctx, nil, "")
	if err != nil {
		return guidance.Prompt{}, err
	}
	brief := false
	if m, ok := be.(*Model); ok {
		timed, brief = m.cfg.ValidTime, m.short(view)
	}
	return guidance.Prompt{System: extractSystem(ctx, view, timed, brief),
		Message: prompts.Form("extraction/extract_message")}, nil
}

// Questions before facts: a model first writes down the questions that a text answers, with the answers, and then reads
// the facts with that list in hand. What is said in passing gets a line of its own before anything is left out.

// oneLine is a text without line breaks, so that it cannot read like a part of the prompt.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// questionsPart is the part of the message with the questions that a chunk answers. It is empty when the step is off or
// the model gave none, and the facts are then read as ever.
func (b *Model) questionsPart(ctx context.Context, ch Chunk, docCtx map[string]any) (string, error) {
	if !b.cfg.Questions || !settings.LLMOn(ctx, "questions") {
		return "", nil
	}
	data, err := b.call(ctx, "questions", stepPrompt(ctx, "questions").System,
		prompts.Fill("extraction/questions_message", "title", gstr(docCtx, "title"), "source", ch.SourceType,
			"date", cmp.Or(gstr(docCtx, "date"), "unknown"), "text", ch.Text), 0, objSchema(map[string]any{
			"questions": tArray(objSchema(map[string]any{"question": tString, "answer": tString}))}))
	if err != nil {
		return "", err
	}
	var lines []string
	for _, q := range glist(data, "questions") {
		ask, answer := oneLine(gstr(q, "question")), oneLine(gstr(q, "answer"))
		if ask != "" && answer != "" {
			lines = append(lines, "- "+ask+" "+answer)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "\n" + prompts.Fill("extraction/answers", "answers", strings.Join(lines, "\n")), nil
}

// The shortlist of properties: an ontology with many properties is shown by name only, and each passage gets the full
// descriptions of the few that are closest to it. The model still picks, and may use any of the others.

// once holds a ranking that is made when it is first needed.
type once struct {
	mu   sync.Mutex
	near *Nearest
}

// get makes the ranking the first time.
func (o *once) get(mk func() *Nearest) *Nearest {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.near == nil {
		o.near = mk()
	}
	return o.near
}

// nearView holds the rankings that belong to a view of the ontology.
type nearView struct{ solved, properties once }

// short tells whether a view has more properties than are shown in full.
func (b *Model) short(s *SchemaView) bool {
	return b.cfg.Relations > 0 && len(s.Properties) > b.cfg.Relations
}

// nearest ranks texts with the embedding model of the scope. Without one, or when it is not there, words decide.
func (b *Model) nearest(ctx context.Context, texts []string) *Nearest {
	if b.cfg.Meaning == nil {
		return NewNearest(ctx, nil, texts)
	}
	emb, err := b.cfg.Meaning(ctx, b.cfg.RunID, b.cfg.BudgetUSD)
	if err != nil {
		emb = nil
	}
	near := NewNearest(ctx, emb, texts)
	if err != nil || emb != nil {
		near.missed = b.rankedByWords
	}
	return near
}

// rankedByWords counts a text for which words stood in for the embedding model.
func (b *Model) rankedByWords() {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	b.st.byWords++
}

// PropertyTexts are the properties of a view as they are compared with a passage: every name and what they mean.
func PropertyTexts(s *SchemaView) []string {
	out := make([]string, len(s.Properties))
	for i, p := range s.Properties {
		out[i] = strings.Join(append([]string{p.Label, p.Definition, p.Domain, p.Range}, p.Aliases...), " ")
	}
	return out
}

// shortlistPart is the part of the message with the properties closest to a chunk, empty when all are shown in full.
func (b *Model) shortlistPart(ctx context.Context, ch Chunk, s *SchemaView) string {
	if !b.short(s) {
		return ""
	}
	near := s.near.properties.get(func() *Nearest { return b.nearest(ctx, PropertyTexts(s)) })
	order := near.Order(ctx, ch.Text)
	var lines []string
	for _, i := range order[:min(b.cfg.Relations, len(order))] {
		lines = append(lines, propLine(s.Properties[i]))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n" + prompts.Fill("extraction/shortlist", "properties", strings.Join(lines, "\n"))
}

// briefLine is a property by its name and its ends.
func briefLine(p SchemaProperty) string {
	return "- " + p.Label + " (" + p.Domain + " -> " + p.Range + ")"
}

// Solved examples: sentences whose facts people confirmed, shown to a model next to a new text that is like them. Every
// decision a person takes in the review so also teaches how the next text is read.

const (
	// mostApproved is how many of the newest confirmed facts are looked at for examples.
	mostApproved = 2000
	// solvedChars is how much room the examples of one prompt take at most.
	solvedChars = 12000
)

// Solved is a text with every fact that is right to read from it. Doc is where it is from, so that a document is never
// shown its own facts.
type Solved struct {
	Doc   string
	Text  string
	Facts []SolvedFact
}

// SolvedFact is one fact of an example, in the words that a reader answers with.
type SolvedFact struct {
	Subject     string `json:"subject"`
	SubjectType string `json:"subject_type,omitempty"`
	Predicate   string `json:"predicate"`
	Object      string `json:"object,omitempty"`
	ObjectType  string `json:"object_type,omitempty"`
	Value       string `json:"value,omitempty"`
	Datatype    string `json:"datatype,omitempty"`
	Status      string `json:"status"`
}

// line writes the fact as the prompt shows it.
func (f SolvedFact) line() string {
	return "- " + promptJSON(f)
}

// place is where a quote stands.
type place struct {
	doc        string
	revision   int64
	start, end int64
}

// placeOf is the place of an evidence row.
func placeOf(ev store.Row) place {
	return place{store.Str(ev, "doc_id"), store.Int(ev, "revision"), store.Int(ev, "start"), store.Int(ev, "end")}
}

// approvedExamples are the sentences of the newest facts that people confirmed. A sentence counts only when a person
// looked at all of the facts that are read from it: one with a fact missing would teach a model to leave facts out.
func approvedExamples(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology) ([]Solved, error) {
	facts, err := approvedFacts(ctx, k)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	places, quotes, err := confirmedPlaces(ctx, k, facts)
	if err != nil {
		return nil, err
	}
	ents, err := entitiesOf(ctx, k, facts)
	if err != nil {
		return nil, err
	}
	var out []Solved
	for _, p := range places {
		ex := Solved{Doc: p.doc, Text: quotes[p].text}
		for _, id := range quotes[p].facts {
			f, ok := solvedFact(o, ents, facts[id], ex.Text)
			if !ok {
				ex.Facts = nil
				break
			}
			ex.Facts = append(ex.Facts, f)
		}
		if len(ex.Facts) > 0 {
			out = append(out, ex)
		}
	}
	return out, nil
}

// believed are the states of a fact that is, or was, taken for true.
var believed = []string{"committed", "superseded"}

// approvedFacts reads the newest facts that a person accepted or corrected, by id.
func approvedFacts(ctx context.Context, k *knowledge.Knowledge) (map[string]store.Row, error) {
	tags, err := k.Review().Tags(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for id, tag := range tags {
		if tag == "ACCEPTED" || tag == "REVIEWED" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var rows []store.Row
	for some := range slices.Chunk(ids, mostNamed) {
		got, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.In("id", some...),
			expr.In("status", believed...))})
		if err != nil {
			return nil, err
		}
		rows = append(rows, got...)
	}
	slices.SortStableFunc(rows, func(a, b store.Row) int {
		return strings.Compare(store.Str(b, "created_at"), store.Str(a, "created_at"))
	})
	out := map[string]store.Row{}
	for _, r := range rows[:min(mostApproved, len(rows))] {
		out[store.Str(r, "id")] = r
	}
	return out, nil
}

// quoted is a sentence with the ids of the facts read from it.
type quoted struct {
	text  string
	facts []string
}

// within tells whether a place lies in another one of the same text.
func (p place) within(q place) bool { return p.start >= q.start && p.end <= q.end }

// overlaps tells whether two places of one text share a part.
func (p place) overlaps(q place) bool { return p.start < q.end && q.start < p.end }

// shows tells whether a quote can be an example. A row of a table says little without its header, and one of several
// lines could read like a part of the prompt.
func shows(quote string) bool {
	return quote != "" && !strings.HasPrefix(quote, "|") && !strings.ContainsAny(quote, "\n\r")
}

// confirmedPlaces are the sentences of the facts whose every fact is among them, in a fixed order. Two facts of one
// sentence may quote more or less of it, so a fact counts for every sentence that its quote is a part of.
func confirmedPlaces(ctx context.Context, k *knowledge.Knowledge, facts map[string]store.Row) ([]place,
	map[place]*quoted, error) {
	evs, err := evidenceBy(ctx, k, "target_id", keysOf(facts))
	if err != nil {
		return nil, nil, err
	}
	quotes, docs := map[place]*quoted{}, strset{}
	for _, ev := range evs {
		if q := strings.TrimSpace(store.Str(ev, "quote")); shows(q) {
			quotes[placeOf(ev)] = &quoted{text: q}
			docs[store.Str(ev, "doc_id")] = true
		}
	}
	if evs, err = evidenceBy(ctx, k, "doc_id", docs.sorted()); err != nil {
		return nil, nil, err
	}
	open := sharing(quotes, facts, evs)
	live, err := stillLive(ctx, k, slices.Sorted(maps.Keys(open)))
	if err != nil {
		return nil, nil, err
	}
	for _, id := range live {
		for _, p := range open[id] {
			delete(quotes, p)
		}
	}
	return inOrder(quotes), quotes, nil
}

// sharing gives every sentence the confirmed facts that quote it or a part of it, and lists the sentences that each
// other fact shares words with.
func sharing(quotes map[place]*quoted, facts map[string]store.Row, evs []store.Row) map[string][]place {
	texts := map[place][]place{}
	for p := range quotes {
		text := place{doc: p.doc, revision: p.revision}
		texts[text] = append(texts[text], p)
	}
	open := map[string][]place{}
	for _, ev := range evs {
		at, id := placeOf(ev), store.Str(ev, "target_id")
		for _, p := range texts[place{doc: at.doc, revision: at.revision}] {
			switch {
			case facts[id] == nil && at.overlaps(p):
				open[id] = append(open[id], p)
			case facts[id] != nil && at.within(p) && !slices.Contains(quotes[p].facts, id):
				quotes[p].facts = append(quotes[p].facts, id)
			}
		}
	}
	return open
}

// inOrder lists places by document and position.
func inOrder(quotes map[place]*quoted) []place {
	out := make([]place, 0, len(quotes))
	for p := range quotes {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b place) int {
		if c := strings.Compare(a.doc, b.doc); c != 0 {
			return c
		}
		for _, d := range []int64{a.revision - b.revision, a.start - b.start, a.end - b.end} {
			if d != 0 {
				return int(d)
			}
		}
		return 0
	})
	return out
}

// keysOf lists the ids of rows in order.
func keysOf(rows map[string]store.Row) []string {
	ids := strset{}
	for id := range rows {
		ids[id] = true
	}
	return ids.sorted()
}

// evidenceBy reads the evidence of facts by one column.
func evidenceBy(ctx context.Context, k *knowledge.Knowledge, col string, vals []string) ([]store.Row, error) {
	var out []store.Row
	for some := range slices.Chunk(vals, mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.And(
			expr.Eq("target_kind", "assertion"), expr.In(col, some...)), Order: []expr.Order{expr.Asc("id")}})
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// stillLive are the facts of a list that nobody rejected or took back.
func stillLive(ctx context.Context, k *knowledge.Knowledge, ids []string) ([]string, error) {
	var out []string
	for some := range slices.Chunk(ids, mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.In("id", some...),
			expr.In("status", append([]string{"pending"}, believed...)...))})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, store.Str(r, "id"))
		}
	}
	return out, nil
}

// entitiesOf reads the entities that facts name, by id.
func entitiesOf(ctx context.Context, k *knowledge.Knowledge, facts map[string]store.Row) (map[string]store.Row,
	error) {
	ids := strset{}
	for _, f := range facts {
		for _, col := range []string{"subject_id", "object_id"} {
			if id := store.Str(f, col); id != "" {
				ids[id] = true
			}
		}
	}
	out := map[string]store.Row{}
	for some := range slices.Chunk(ids.sorted(), mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.In("id", some...)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "id")] = r
		}
	}
	return out, nil
}

// solvedFact writes a stored fact in the words of the ontology and of its sentence, false when its property or one of
// its ends is gone.
func solvedFact(o *registry.Ontology, ents map[string]store.Row, a store.Row, text string) (SolvedFact, bool) {
	p, ok := o.Properties[o.Resolve(store.Str(a, "property_id"))]
	s := ents[store.Str(a, "subject_id")]
	if !ok || p.Status != "accepted" || s == nil {
		return SolvedFact{}, false
	}
	class := func(e store.Row) string {
		if c, ok := o.Classes[o.Resolve(store.Str(e, "class_id"))]; ok {
			return c.Label
		}
		return ""
	}
	out := SolvedFact{Subject: calledIn(s, text), SubjectType: class(s), Predicate: p.Label,
		Status: store.Str(a, "assertion_status")}
	if p.Kind == "object" {
		e := ents[store.Str(a, "object_id")]
		if e == nil {
			return SolvedFact{}, false
		}
		out.Object, out.ObjectType = calledIn(e, text), class(e)
		return out, true
	}
	v := a["value"]
	if m, ok := v.(map[string]any); ok {
		v = m["raw"]
	}
	if v == nil {
		return SolvedFact{}, false
	}
	out.Value = basic.Show(v)
	if p.Range != "enum" {
		out.Datatype = p.Range
	}
	return out, true
}

// calledIn is the longest name of an entity that a text has, its main name when it has none.
func calledIn(e store.Row, text string) string {
	best := ""
	for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
		if utf8.RuneCountInString(n) > utf8.RuneCountInString(best) && strings.Contains(text, n) {
			best = n
		}
	}
	if best == "" {
		return store.Str(e, "name")
	}
	return best
}

// Similar are at most n of the examples that are closest to a passage, the closest last, where a model heeds it most.
// Examples from the same document are left out.
func Similar(ctx context.Context, near *Nearest, all []Solved, doc, text string, n int) []Solved {
	var out []Solved
	room := solvedChars
	for _, i := range near.Order(ctx, text) {
		if len(out) == n {
			break
		}
		ex := all[i]
		size, same := utf8.RuneCountInString(ex.show()), strings.TrimSpace(ex.Text) == strings.TrimSpace(text)
		if same || (doc != "" && ex.Doc == doc) || size > room {
			continue
		}
		room -= size
		out = append(out, ex)
	}
	slices.Reverse(out)
	return out
}

// show writes the example for a prompt.
func (s Solved) show() string {
	lines := []string{"Text: " + s.Text, "Facts:"}
	for _, f := range s.Facts {
		lines = append(lines, f.line())
	}
	return strings.Join(lines, "\n")
}

// textsOf are the texts of examples.
func textsOf(all []Solved) []string {
	out := make([]string, len(all))
	for i, s := range all {
		out[i] = s.Text
	}
	return out
}

// solvedPart is what the message starts with: the examples closest to a chunk, empty without any.
func (b *Model) solvedPart(ctx context.Context, ch Chunk, s *SchemaView) string {
	if b.cfg.Examples <= 0 || len(s.Solved) == 0 {
		return ""
	}
	near := s.near.solved.get(func() *Nearest { return b.nearest(ctx, textsOf(s.Solved)) })
	var shown []string
	for _, ex := range Similar(ctx, near, s.Solved, ch.DocID, ch.Text, b.cfg.Examples) {
		shown = append(shown, ex.show())
	}
	if len(shown) == 0 {
		return ""
	}
	return prompts.Fill("extraction/solved", "examples", strings.Join(shown, "\n\n")) + "\n\n"
}

// showsExamples tells whether a backend puts solved examples into its prompts, so that they are only read when used.
func showsExamples(be Backend) bool {
	x, ok := be.(interface{ examples() int })
	return ok && x.examples() > 0
}

// examples is how many solved examples a prompt shows.
func (b *Model) examples() int { return b.cfg.Examples }

// A reader for texts that were read before: it hands out the facts somebody wrote down for a document, each with the
// sentence that says it. The samples use it, because their documents are written for people and the rules find little
// in them. Everything after the reading is the same as for any other source, the check of the quotes included.

// Kept is what was written down about one text: its facts, and the names of the ontology's things in it, each with
// the label of its class.
type Kept struct {
	Facts []RawFact
	Names map[string]string
}

// keptReader is a backend that reads nothing. It does the other steps by rules.
type keptReader struct {
	*Heuristic
	kept Kept
}

// Name is the name of the backend.
func (r *keptReader) Name() string { return "kept" }

// Extract hands out the facts whose quote is in the chunk, and marks every place where it says a known name.
func (r *keptReader) Extract(_ context.Context, ch Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	out := &Extraction{Mentions: r.mentions(ch.Text)}
	for _, f := range r.kept.Facts {
		at := find(ch.Text, f.Quote, 0)
		if at < 0 {
			continue
		}
		f.Start, f.End = at, at+utf8.RuneCountInString(f.Quote)
		out.Facts = append(out.Facts, &f)
	}
	return out, nil
}

// mentions are the places of the known names in a text. The longest name wins, so that Artemis II is not read as
// Artemis I.
func (r *keptReader) mentions(text string) []Mention {
	names := make([]string, 0, len(r.kept.Names))
	for n := range r.kept.Names {
		names = append(names, n)
	}
	if len(names) == 0 {
		return nil
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(utf8.RuneCountInString(b)-utf8.RuneCountInString(a), strings.Compare(a, b))
	})
	for i, n := range names {
		names[i] = escape(n)
	}
	var out []Mention
	for _, m := range compile(`(?<!\w)(?:`+strings.Join(names, "|")+`)(?!\w)`, 0).finditer(text) {
		out = append(out, Mention{Text: m.group(0), Start: m.start(), End: m.end(),
			TypeLabel: r.kept.Names[m.group(0)]})
	}
	return out
}

// Repair: a text is read freely, and a fact that then fits no property, or one made for other kinds of things, gets a
// second look. A model picks among the properties that do fit, one way or the other, or says that none means the same,
// and the fact stays as it was read. No rule turns a relation around by the kinds of its two ends alone, because
// "Acme sued Alice" may just be something that the ontology has no property for.

// mostRepairs is how many properties a model picks from.
const mostRepairs = 12

// Repairer is a backend that can say which of several properties states what a sentence says.
type Repairer interface {
	// Repair returns the place of the option that says the same as the fact's quote, -1 when none does.
	Repair(ctx context.Context, f *RawFact, options []string) (int, error)
}

// Repair has the model pick among the options.
func (b *Model) Repair(ctx context.Context, f *RawFact, options []string) (int, error) {
	if len(options) == 0 || !settings.LLMOn(ctx, "repair") {
		return -1, nil
	}
	lines := make([]string, len(options))
	for i, o := range options {
		lines[i] = fmt.Sprintf("%d. %s", i, o)
	}
	data, err := b.call(ctx, "repair", stepPrompt(ctx, "repair").System, prompts.Fill("extraction/repair_message",
		"quote", f.Quote, "context", cmp.Or(f.Context, "n/a"), "fact", factText(f), "options",
		strings.Join(lines, "\n")), 0, objSchema(map[string]any{"index": tInteger}))
	if err != nil || data == nil {
		return -1, err
	}
	i := int(basic.Number(data, "index", -1))
	if i < 0 || i >= len(options) {
		return -1, nil
	}
	return i, nil
}

// mended is a fact as it is after its repair, with the property it goes to.
type mended struct {
	f   *RawFact
	ref propRef
	how string
}

// turned is a fact with its two ends in each other's place.
func turned(f *RawFact) *RawFact {
	g := *f
	g.Subject, g.SubjectType, g.Object, g.ObjectType = f.Object, f.ObjectType, f.Subject, f.SubjectType
	return &g
}

// reworded is a fact that says a property's name in place of the words that were read, which it remembers.
func reworded(f *RawFact, label string) *RawFact {
	g := *f
	g.Predicate, g.ReadAs = label, cmp.Or(f.ReadAs, f.Predicate)
	return &g
}

// repairRelation looks at a relation again that has no property, or one whose ends do not fit both of the classes. It
// returns nil when nothing better is found.
func (pp *population) repairRelation(ctx context.Context, f *RawFact, ref propRef, found bool, s, o string) *mended {
	if !pp.p.Repair || s == "" || o == "" {
		return nil
	}
	if found {
		if a, b := pp.sides(ref, s, o); a && b {
			return nil
		}
	}
	refs, options := pp.fitting(f, s, o)
	i := pp.pick(ctx, f, options)
	if i < 0 {
		return nil
	}
	g := reworded(f, pp.o.Properties[refs[i].id].Label)
	if refs[i].inv {
		g = turned(g)
	}
	return &mended{g, propRef{id: refs[i].id}, "repaired"}
}

// fitting are the object properties that fit the classes of a fact's two ends, one way or the other, each with what the
// fact would say.
func (pp *population) fitting(f *RawFact, s, o string) ([]propRef, []string) {
	var refs []propRef
	var options []string
	for _, p := range pp.closestTo(f.Predicate, "object") {
		for _, r := range []propRef{{id: p.ID}, {id: p.ID, inv: true}} {
			if a, b := pp.sides(r, s, o); !a || !b || len(refs) == mostRepairs {
				continue
			}
			from, to := f.Subject, f.Object
			if r.inv {
				from, to = to, from
			}
			refs = append(refs, r)
			options = append(options, optionLine(p, from, to))
		}
	}
	return refs, options
}

// repairAttribute looks at an attribute again that has no property, or one made for another kind of thing. It returns
// nil when nothing better is found.
func (pp *population) repairAttribute(ctx context.Context, f *RawFact, pid, s, dtype string) *mended {
	if !pp.p.Repair || s == "" || (pid != "" && pp.compatible(s, pp.o.Properties[pid].Domain)) {
		return nil
	}
	var ids, options []string
	for _, p := range pp.closestTo(f.Predicate, "data") {
		if pp.compatible(s, p.Domain) && knowledge.Compatible(p.Range, dtype) && len(ids) < mostRepairs {
			ids = append(ids, p.ID)
			options = append(options, optionLine(p, f.Subject, f.Value))
		}
	}
	i := pp.pick(ctx, f, options)
	if i < 0 {
		return nil
	}
	return &mended{reworded(f, pp.o.Properties[ids[i]].Label), propRef{id: ids[i]}, "repaired"}
}

// closestTo are the active properties of a kind, those whose names are spelled most like a predicate first.
func (pp *population) closestTo(predicate, kind string) []*registry.PropertyDef {
	ps := slices.Clone(pp.o.ActiveProperties(kind))
	v, score := pp.emb.Embed(predicate), map[string]float64{}
	for _, p := range ps {
		for _, l := range append([]string{p.Label}, p.Aliases...) {
			score[p.ID] = max(score[p.ID], textutil.Cosine(v, pp.emb.Embed(trimTilde(l))))
		}
	}
	slices.SortStableFunc(ps, func(a, b *registry.PropertyDef) int { return cmp.Compare(score[b.ID], score[a.ID]) })
	return ps
}

// optionLine shows what a fact would say with a property.
func optionLine(p *registry.PropertyDef, from, to string) string {
	line := "(" + from + ") -[" + p.Label + "]-> (" + to + ")"
	if p.Definition != "" {
		line += ": " + p.Definition
	}
	return line
}

// pick asks the backend which option says the same as the fact, -1 when none does or it cannot tell.
func (pp *population) pick(ctx context.Context, f *RawFact, options []string) int {
	r, ok := pp.be.(Repairer)
	if !ok || len(options) == 0 {
		return -1
	}
	i, err := r.Repair(ctx, f, options)
	if err != nil {
		pp.failure = cmp.Or(pp.failure, err)
		return -1
	}
	if i >= 0 {
		pp.inc("facts_repaired", 1)
	}
	return i
}
