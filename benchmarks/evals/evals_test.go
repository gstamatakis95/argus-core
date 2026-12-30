// eval-active against the first version. The first version's worlds are not reproducible from run to run (the fact
// names that give the ids include the random property ids), so the test pins what is: given one world, the first
// version's own extraction of insurance_claims seed 14 with noise, every strategy's session, curve and score match
// run_world exactly.

package evals

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
)

// TestActiveWorldMatchesTheRecording runs every strategy on a world the first version extracted and compares with
// run_world.
func TestActiveWorldMatchesTheRecording(t *testing.T) {
	b, err := os.ReadFile("testdata/active-world.json")
	if err != nil {
		t.Fatal(err)
	}
	var w AWorld
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	world := runWorld(&w, Strategies, review.DefaultWeights(), 5)
	got, err := Plain(world)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("testdata/active-world-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "world", got, want)
	checkSame(t, "world", want, got)
	sum, err := Plain(summarise([]M{world, world}, Strategies))
	if err != nil {
		t.Fatal(err)
	}
	wantSum, err := Load("testdata/active-summary-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "summary", sum, wantSum)
	checkSame(t, "summary", wantSum, sum)
}

// TestActiveGates checks the gate arithmetic on the committed summary: the same values and verdicts.
func TestActiveGates(t *testing.T) {
	want, err := Load("../results/active-test.json")
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := want["summary"].(M)
	got, err := Plain(M{"gates": activeGates(summary)})
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "gates", got["gates"], want["gates"])
}

// A test that a benchmark world runs the algorithms its environment chooses, and that the worlds of another
// environment do not.

// propertiesFound is how many properties discovery finds in a gold set with some algorithms.
func propertiesFound(t *testing.T, choices algo.Choices) int {
	t.Helper()
	e, err := pipeline.OpenEnv(context.Background(), dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.Algorithms = choices
	w, err := e.NewWorld(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	g, err := LoadGold("saas_support", "")
	if err != nil {
		t.Fatal(err)
	}
	loc, err := pipeline.IngestGold(w, g, g.Docs("train"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range loc.All() {
		ids = append(ids, v.DocID)
	}
	if _, err := w.Discover(extraction.NewHeuristic(), extraction.DefaultParams(), ids); err != nil {
		t.Fatal(err)
	}
	o, err := w.Ontology()
	if err != nil {
		t.Fatal(err)
	}
	return len(o.ActiveProperties(""))
}

// TestWorldRunsTheChosenAlgorithms compares the standard discovery with a much stricter one.
func TestWorldRunsTheChosenAlgorithms(t *testing.T) {
	c, err := algo.Parse("discovery=:min_docs=15,min_pairs=40")
	if err != nil {
		t.Fatal(err)
	}
	strict, standard := propertiesFound(t, c), propertiesFound(t, nil)
	if strict >= standard {
		t.Fatalf("the strict discovery found %d properties and the standard one %d", strict, standard)
	}
}

// eval-align on the demo ontologies the pipeline learns, against the first version's numbers kept by the align
// domain.

// TestAlignMatchesTheRecording learns both demo ontologies and compares every metric and the gates.
func TestAlignMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	r, err := RunAlign(ctx, pe, "none")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../internal/ontology/align/testdata/eval.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(r)
	_ = json.Unmarshal(gb, &got)
	for _, k := range []string{"domains", "all"} {
		if !reflect.DeepEqual(got[k], want[k]) {
			t.Errorf("%s:\n got %v\nwant %v", k, got[k], want[k])
		}
	}
	if len(r.MissingTerms) > 0 {
		t.Errorf("missing terms: %v", r.MissingTerms)
	}
	for _, g := range r.Gates {
		if !g.Pass && g.Metric != "ece" {
			t.Errorf("gate %s failed: %v", g.Metric, *g.Value)
		}
	}
}

// Evaluations with a model, with a stand-in for it: which backend a command gets, fresh answers per stability run, the
// stability read from resampled readings, and the judge's sample.

// silentGen is a generator that answers nothing and remembers the budgets it was given.
type silentGen struct{ budgets []float64 }

// Generate records the call.
func (g *silentGen) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.budgets = append(g.budgets, r.GetContext().GetBudgetUsd())
	return &gatewayv1.GenerateResponse{StopReason: "end_turn", Usage: &gatewayv1.Usage{CostUsd: 0.5}}, nil
}

// TestModelBackend gives each run a usage count of its own, and passes the budget on.
func TestModelBackend(t *testing.T) {
	gen := &silentGen{}
	m, err := ModelBackend(context.Background(), gen, 1.5)
	if err != nil {
		t.Fatal(err)
	}
	first := m.Again("")
	_, _, err = first.(extraction.Judge).JudgeEntailment(context.Background(), &extraction.RawFact{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if first.Usage().CostUSD != 0.5 || m.Again("").Usage().Calls != 0 || gen.budgets[0] != 1.5 {
		t.Errorf("usage %+v, next run %+v, budgets %v", first.Usage(), m.Again("").Usage(), gen.budgets)
	}
}

// sampler answers every request with an empty object and remembers for which step and sample each was.
type sampler struct {
	mu    sync.Mutex
	asked []string
}

// Generate records the call, and refuses the judge.
func (g *sampler) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	step := r.GetContext().GetStep()
	g.asked = append(g.asked, step+":"+replay.Sample(ctx))
	if step == "judge" {
		return &gatewayv1.GenerateResponse{StopReason: "refusal"}, nil
	}
	return &gatewayv1.GenerateResponse{StopReason: "end_turn", Content: []*gatewayv1.ContentPart{{
		Part: &gatewayv1.ContentPart_Text{Text: "{}"}}}}, nil
}

// TestSamplesAreNamed asks for a second reading and a second vote of a salted run. Each request says which it is, only
// the reading of chunks depends on the reading, and what is asked of the first run has no name.
func TestSamplesAreNamed(t *testing.T) {
	ctx, gen := context.Background(), &sampler{}
	m, err := ModelBackend(ctx, gen, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, be := range []extraction.Backend{m, m.Again("seed1").(extraction.Viewer).ForView(2)} {
		if _, err := be.Extract(ctx, extraction.Chunk{Text: "Acme uses Exports."}, &extraction.SchemaView{},
			nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := be.Verify(ctx, &extraction.RawFact{}, "x"); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			if _, err := be.(extraction.Consolidator).CanonTypes(ctx, []extraction.TypeWord{{Label: "a", Key: "a"}},
				i); err != nil {
				t.Fatal(err)
			}
		}
	}
	slices.Sort(gen.asked)
	want := []string{"canon_types:", "canon_types:#s1", "canon_types:seed1", "canon_types:seed1#s1", "extract:",
		"extract:seed1#v2", "verify:", "verify:seed1"}
	if got := slices.Compact(gen.asked); !slices.Equal(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
}

// TestUnusableAnswersOfAHarness counts the refusals of every backend a harness made, and none for the rules.
func TestUnusableAnswersOfAHarness(t *testing.T) {
	ctx := context.Background()
	m, err := ModelBackend(ctx, &sampler{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	h, unusable := (&pipeline.Harness{Backend: func() extraction.Backend { return m.Again("") }}).Watched()
	for range 2 {
		if _, _, err := h.Backend().(extraction.Judge).JudgeEntailment(ctx, &extraction.RawFact{}, "x"); err != nil {
			t.Fatal(err)
		}
	}
	res := M{}
	if unusable.Into(res); res["failure_count"] != 2 {
		t.Errorf("refusals %v", res)
	}
	h, unusable = (&pipeline.Harness{Backend: Rules}).Watched()
	h.Backend()
	res = M{}
	if unusable.Into(res); len(res) != 0 {
		t.Errorf("the rules told %v", res)
	}
}

// standIn reads as the rules do and answers for a model: three readings per run, fresh ones for a new salt, and a
// judge that rejects every other fact.
type standIn struct {
	*extraction.Heuristic
	log  *standInLog
	salt string
}

// standInLog is what the stand-ins of one evaluation were asked.
type standInLog struct {
	mu     sync.Mutex
	salts  []string
	judged int
}

// DiscoveryViews is how many readings a run merges.
func (s *standIn) DiscoveryViews() int { return 3 }

// ForView is the backend for one reading.
func (s *standIn) ForView(int) extraction.Backend {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	s.log.salts = append(s.log.salts, s.salt)
	return extraction.NewHeuristic()
}

// Again is the backend with fresh answers.
func (s *standIn) Again(salt string) extraction.Backend {
	return &standIn{Heuristic: extraction.NewHeuristic(), log: s.log, salt: salt}
}

// JudgeModel names the judge.
func (s *standIn) JudgeModel() string { return "stand-in" }

// JudgeEntailment rejects every other fact.
func (s *standIn) JudgeEntailment(_ context.Context, _ *extraction.RawFact, evidence string) (bool, string, error) {
	s.log.judged++
	return s.log.judged%2 == 1 && evidence != "", "every other one", nil
}

// TestModelEvaluation runs the stability and end-to-end settings with the stand-in.
func TestModelEvaluation(t *testing.T) {
	if testing.Short() {
		t.Skip("discovers the training corpus several times")
	}
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	g, err := LoadGold("saas_support", "")
	if err != nil {
		t.Fatal(err)
	}
	log := &standInLog{}
	cfg := pipeline.DefaultConfig()
	cfg.StabilityRuns, cfg.Subsample, cfg.JudgeN, cfg.Bootstrap = 2, false, 10, 50
	h := &pipeline.Harness{Env: pe, Ctx: ctx, Cfg: cfg, Backend: func() extraction.Backend {
		return &standIn{Heuristic: extraction.NewHeuristic(), log: log}
	}}
	checkStability(t, h, g, log)
	e, err := h.EndToEnd(g, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if j := e["t4_judge"].(M); j["n"] != 10 || j["provenance_precision_judged"] != 0.5 ||
		j["judge_model"] != "stand-in" || len(j["not_entailed"].([]any)) != 5 {
		t.Errorf("judge %v", j)
	}
}

// checkStability runs two stability runs of three readings: fresh answers for the second, and every pair of disjoint
// subsets compared.
func checkStability(t *testing.T, h *pipeline.Harness, g *pipeline.Gold, log *standInLog) {
	t.Helper()
	st, err := h.Stability(g, h.Cfg)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(log.salts)
	if got := strings.Join(log.salts, ","); got != ",,,seed1,seed1,seed1" {
		t.Errorf("salts %q", got)
	}
	re := st["resampled"].(M)
	if re["readings"] != 6 || re["k"] != 3 || re["pairs"] != 10 || re["edge_jaccard"].(float64) < 0.9 {
		t.Errorf("resampled %v", re)
	}
	if by := re["by_k"].(M); len(by) != 1 || by["2"].(M)["pairs"] != 45 {
		t.Errorf("other sizes %v", by)
	}
}

// How the tests of this package compare a result with a committed one. The gold sets and the temporal world are scored
// against their committed results by the benchmarks themselves (`make bench-full`), so no test here repeats them.

// checkSame compares two decoded JSON values, numbers within float tolerance.
func checkSame(t *testing.T, where string, got, want any) {
	t.Helper()
	switch w := want.(type) {
	case M:
		g, ok := got.(M)
		if !ok {
			t.Errorf("%s: got %T, want an object", where, got)
			return
		}
		for k, v := range w {
			checkSame(t, where+"."+k, g[k], v)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: got %v, want %v", where, got, want)
			return
		}
		for i := range w {
			checkSame(t, where, g[i], w[i])
		}
	case float64:
		if g, ok := got.(float64); !ok || math.Abs(g-w) > 1e-9 {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	default:
		if got != want && !strings.HasSuffix(where, "_id") {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	}
}

// Tests of reading the gate shapes of every suite.

// TestGates reads one gate of each shape, and one that was not measured.
func TestGates(t *testing.T) {
	got := Gates(M{"gates": []any{
		M{"id": "A4", "gate": "ece", "value": 0.06, "threshold": "<= 0.05", "passed": false},
		M{"gate": "T3 violations", "kind": "hard", "metric": "violations_e2e", "value": 0.0, "op": "<=",
			"threshold": 0.0, "passed": true},
		M{"metric": "ece", "op": "<=", "threshold": 0.05, "value": 0.07, "pass": false},
		M{"id": "A9", "gate": "speed", "value": nil, "passed": true, "left_out": true},
	}})
	want := []Gate{
		{ID: "A4", Metric: "ece", Value: 0.06, Threshold: 0.05, Op: "<="},
		{ID: "T3 violations", Metric: "violations_e2e", Op: "<=", Hard: true, Passed: true},
		{ID: "ece", Metric: "ece", Value: 0.07, Threshold: 0.05, Op: "<="},
		{ID: "A9", Metric: "speed", NoValue: true, LeftOut: true},
	}
	if len(got) != len(want) {
		t.Fatalf("%d gates, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("gate %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// eval-knowledge against the committed result (benchmarks/results/knowledge-scenario.json).

// TestKnowledgeScenarioMatchesTheRecording runs the scenario and compares every metric, gate and pass count.
func TestKnowledgeScenarioMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	res, err := RunKnowledge(ctx, pe)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Plain(res)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load("../results/knowledge-scenario.json")
	if err != nil {
		t.Fatal(err)
	}
	checkSame(t, "knowledge", got, want)
	checkSame(t, "knowledge", want, got)
}

// The size of the temporal world. `make bench-full` scores it against benchmarks/results/temporal-heuristic.json.

// TestTemporalWorldMatchesTheRecording checks the calls and the knowable timeline against the recorded world's sizes.
func TestTemporalWorldMatchesTheRecording(t *testing.T) {
	calls, accs, err := BuildTemporalWorld(11, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 80 || len(accs) != 8 || calls[0].Text == "" {
		t.Fatalf("%d calls, %d accounts", len(calls), len(accs))
	}
	n := 0
	for _, xs := range Knowable(calls) {
		n += len(xs)
	}
	if n != 54 {
		t.Errorf("%d gold intervals, want 54", n)
	}
}

// The valid-time evaluation against the recorded result of the first version, with the rules reading the snippets.

// TestValidTimeMatchesTheRecording scores both sets and compares every count and row.
func TestValidTimeMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	raw, err := os.ReadFile("testdata/valid-time-heuristic-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []M
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for i, set := range []string{"natural", "plain"} {
		res, err := RunValidTime(ctx, pe, Rules(), set, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		got, err := Plain(res)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"set", "cases", "statements", "scored", "missing", "readers"} {
			if !reflect.DeepEqual(got[k], want[i][k]) {
				t.Errorf("%s %s: %v, recorded %v", set, k, got[k], want[i][k])
			}
		}
		rows, wantRows := got["rows"].([]any), want[i]["rows"].([]any)
		for j := range min(len(rows), len(wantRows)) {
			if !reflect.DeepEqual(rows[j], wantRows[j]) {
				t.Errorf("%s row %d:\n%v, recorded\n%v", set, j, rows[j], wantRows[j])
			}
		}
	}
	if _, err := RunValidTime(ctx, pe, Rules(), "nope", func(string) {}); err == nil {
		t.Error("an unknown set ran")
	}
}
