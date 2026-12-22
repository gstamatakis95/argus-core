// Evaluations with a model, with a stand-in for it: which backend a command gets, fresh answers per stability run, the
// stability read from resampled readings, and the judge's sample.

package evals

import (
	"context"
	"flag"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// silentGen is a generator that answers nothing and remembers the budgets it was given.
type silentGen struct{ budgets []float64 }

// Generate records the call.
func (g *silentGen) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.budgets = append(g.budgets, r.GetContext().GetBudgetUsd())
	return &gatewayv1.GenerateResponse{StopReason: "end_turn", Usage: &gatewayv1.Usage{CostUsd: 0.5}}, nil
}

// pick makes the backend factory of a command line.
func pick(t *testing.T, gen *silentGen, args ...string) (pipeline.BackendFactory, error) {
	t.Helper()
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	bf := addBackendFlags(fs, "heuristic")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return bf.factory(context.Background(), Env{Gen: gen})
}

// TestBackendFlag gives the rules by default, a model under each of its names with its budget and a usage count per
// run, and refuses other names.
func TestBackendFlag(t *testing.T) {
	gen := &silentGen{}
	be, err := pick(t, gen)
	if err != nil || !strings.HasPrefix(be().Name(), "heuristic") {
		t.Fatalf("default: %v", err)
	}
	for _, name := range []string{"model", "llm", "claude"} {
		if be, err = pick(t, gen, "--backend", name, "--budget-usd", "1.5"); err != nil {
			t.Fatal(err)
		}
		if _, ok := be().(*extraction.Model); !ok {
			t.Fatalf("%s gave %s", name, be().Name())
		}
	}
	first := be()
	_, _, err = first.(extraction.Judge).JudgeEntailment(context.Background(), &extraction.RawFact{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if first.Usage().CostUSD != 0.5 || be().Usage().Calls != 0 || gen.budgets[0] != 1.5 {
		t.Errorf("usage %+v, next run %+v, budgets %v", first.Usage(), be().Usage(), gen.budgets)
	}
	if _, err := pick(t, gen, "--backend", "nope"); err == nil {
		t.Error("an unknown backend was accepted")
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
