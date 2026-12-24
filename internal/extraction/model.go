// The model backend (backends/claude.py): the same narrow steps as the heuristic backend, answered by a model
// through the LLM port. Every call resolves its model, effort and token limit for its step (extract, verify,
// cluster, define, same_concept, choose_parent, curate, canon_types, canon_preds, taxonomy) from the request's
// Models, and a step the settings turn off falls back to the rule-based answer. Spend caps, provider choice and
// the ledger live in the LLM domain. This backend keeps one answer per distinct prompt in memory, so threads that
// ask the same question at once make one request.

package extraction

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

//go:embed prompts/*.txt
var promptFiles embed.FS

// prompt reads one of the system prompts.
func prompt(name string) string {
	b, err := promptFiles.ReadFile("prompts/" + name + ".txt")
	if err != nil {
		panic(err)
	}
	return string(b)
}

var (
	extractSystem    = prompt("extract")
	timeRule         = prompt("time")
	openMode         = prompt("open")
	closedMode       = prompt("closed")
	canonTypesSystem = prompt("canon_types")
	canonPredsSystem = prompt("canon_preds")
	taxonomySystem   = prompt("taxonomy")
)

// promptVersion is part of every cache key.
const promptVersion = "ccl-prompts-3"

// modelConfig configures the model backend.
type modelConfig struct {
	Models      *commonv1.Models
	Gleanings   int
	Views       int
	Workers     int
	ValidTime   bool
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
}

// Model is the model backend.
type Model struct {
	gen  llmgateway.Generator
	cfg  modelConfig
	st   *modelState
	ans  *answerCache
	view int
	h    *Heuristic
}

// newModel makes a model backend over the LLM port.
func newModel(gen llmgateway.Generator, cfg modelConfig) *Model {
	return &Model{gen: gen, cfg: cfg, h: NewHeuristic(), st: &modelState{timeStats: map[string]int{}},
		ans: &answerCache{done: map[string]map[string]any{}, inflight: map[string]*flight{}}}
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

// tell adds the answers that could not be used, and what became of the valid times, to a run's statistics.
func (b *Model) tell(stats map[string]any) {
	bad := map[string]any{}
	for _, f := range b.Failures() {
		k := fmt.Sprint(f["step"], ": ", f["stop_reason"])
		bad[k] = int(fnum(bad, k, 0)) + 1
	}
	if len(bad) > 0 {
		stats["model_failures"] = bad
	}
	if t := b.TimeStats(); len(t) > 0 {
		stats["valid_times"] = toMap(t)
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

// on tells whether a step may call a model under the effective settings.
func on(ctx context.Context, step string) bool {
	return kset.LLMOn(ctx, step)
}

// key is the cache key of one request.
func (b *Model) key(step string, spec *commonv1.ModelSpec, system, user string, sample int) string {
	salt := promptVersion + b.cfg.CacheSalt + b.cfg.SampleSalts[step]
	if b.view > 0 && step == "extract" {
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

// send asks the model once and counts what it used.
func (b *Model) send(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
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

// gnum reads a number field of an answer, def when missing.
func gnum(m map[string]any, k string, def float64) float64 {
	return fnum(m, k, def)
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
	if !on(ctx, "define") {
		return b.h.Define(ctx, card, usages)
	}
	var us []string
	for _, u := range usages[:min(5, len(usages))] {
		us = append(us, "- "+u)
	}
	user := fmt.Sprintf("Term (%s): %s\nExamples: %s\nUsages:\n", card.kind(), card.Label,
		loose.QuoteList(card.Examples[:min(5, len(card.Examples))])) + strings.Join(us, "\n")
	data, err := b.call(ctx, "define", "Write a one-sentence glossary definition for a term in a business ontology. "+
		"Say what it is, not how often it appears. No examples, no hedging.", user, 0,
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
	def := c.Definition
	if def == "" {
		def = "n/a"
	}
	ex := strings.Join(c.Examples[:min(6, len(c.Examples))], ", ")
	if ex == "" {
		ex = "n/a"
	}
	return "label: " + c.Label + "\ndefinition: " + def + "\nexamples: " + ex
}

// SameConcept decides how A relates to B: same, narrower, broader or different.
func (b *Model) SameConcept(ctx context.Context, a, c ConceptCard) (string, float64, error) {
	if !on(ctx, "same_concept") {
		return b.h.SameConcept(ctx, a, c)
	}
	data, err := b.call(ctx, "same_concept", "Two candidate ontology elements were found in business documents. "+
		"Decide how A relates to B: same (one concept, two wordings; for properties, the same relation, or its "+
		"inverse with the arguments swapped), narrower (every A is a B), broader (every B is an A), or different. "+
		"Opposites (includes vs excludes) are different. Give your confidence from 0 to 1.",
		"Kind: "+a.kind()+"\nA\n"+cardText(a)+"\n\nB\n"+cardText(c), 0, objSchema(map[string]any{
			"verdict": tEnum("same", "narrower", "broader", "different"), "confidence": tNumber}))
	if err != nil || data == nil {
		return "different", 0, err
	}
	return gstr(data, "verdict"), gnum(data, "confidence", 0), nil
}

// ChooseParent picks the direct parent among candidates, -1 when none qualifies.
func (b *Model) ChooseParent(ctx context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error) {
	if len(cands) == 0 {
		return -1, 0, nil
	}
	if !on(ctx, "choose_parent") {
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
	data, err := b.call(ctx, "choose_parent", "Pick the direct parent class (is-a) for a class in a business "+
		"ontology. Answer with the index of the most specific candidate such that every instance of the class is "+
		"an instance of it, or -1 when none qualifies. Part-of and related-to are not is-a.",
		"Class\n"+cardText(child)+"\n\nCandidates\n"+strings.Join(opts, "\n"), 0,
		objSchema(map[string]any{"index": tInteger, "confidence": tNumber}))
	if err != nil {
		return -1, 0, err
	}
	i := int(gnum(data, "index", -1))
	if data == nil || i < 0 || i >= len(cands) {
		return -1, gnum(data, "confidence", 0), nil
	}
	return i, gnum(data, "confidence", 0), nil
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
	if !on(ctx, "verify") {
		return b.h.Verify(ctx, f, span)
	}
	c := ""
	if f.Context != "" {
		c = "Text before the span (use it only to resolve pronouns, speakers and table column headers):\n" +
			f.Context + "\n\n"
	}
	data, err := b.call(ctx, "verify", "Check one extracted fact against its source span. supported is true only "+
		"when the span states the fact with that status, once pronouns and column headers are resolved from the "+
		"text before it. The fact's predicate may be a paraphrase of the span's wording.",
		c+"Span: "+span+"\nFact: "+factText(f), 0, objSchema(map[string]any{"supported": tBool,
			"confidence": tNumber}))
	if err != nil || data == nil {
		return false, 0, err
	}
	ok, _ := data["supported"].(bool)
	return ok, gnum(data, "confidence", 0), nil
}

// JudgeModel is the model that grades extractions.
func (b *Model) JudgeModel() string {
	return llmgateway.Resolve(context.Background(), "judge", b.cfg.Models).GetModel()
}

// JudgeEntailment asks a stronger model than the extractor whether cited evidence entails a fact, and why. The
// evaluations use it on samples.
func (b *Model) JudgeEntailment(ctx context.Context, f *RawFact, evidence string) (bool, string, error) {
	data, err := b.call(ctx, "judge", "You are grading a knowledge extraction system. Decide whether the cited "+
		"evidence entails the fact, including its status (asserted, negated, hypothetical, requested). The evidence "+
		"is a quote and, when the system cited them, verbatim source lines that go with it (the header of the quote's "+
		"table, the speaker of the turn, an earlier sentence that names who a pronoun refers to). Be strict: world "+
		"knowledge does not count, only what the evidence says.",
		"Evidence:\n"+evidence+"\nFact: "+factText(f), 0, objSchema(map[string]any{"entailed": tBool,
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
	if !on(ctx, "cluster") {
		return b.h.ClusterEntities(ctx, names)
	}
	lines := make([]string, len(names))
	for i, n := range names {
		lines[i] = fmt.Sprintf("%d. %s", i, promptJSON(map[string]any{"name": n}))
	}
	data, err := b.call(ctx, "cluster", "Group records that refer to the same real-world entity (spelling and "+
		"transcription variants of one name). Different people or companies with similar names stay apart. "+
		"Every index appears in exactly one group.", strings.Join(lines, "\n"), 0, objSchema(map[string]any{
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
			i := int(fnum(map[string]any{"i": y}, "i", -1))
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
)
