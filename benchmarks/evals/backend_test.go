// Evaluations with a model, with a stand-in for it: which backend a command gets, fresh answers per stability run, the
// stability read from resampled readings, and the judge's sample.

package evals

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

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
