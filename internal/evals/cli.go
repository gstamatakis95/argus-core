// The eval subcommands of the argus command line (the ontosvc eval commands): each prints its report, writes its
// results file and fails when a gate the command enforces fails.

package evals

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
)

// ErrGates is returned when a gate the command enforces failed; the command exits non-zero.
var ErrGates = errors.New("evaluation gates failed")

// ErrNoDatabase is returned when an evaluation needs Postgres and no URL was given.
var ErrNoDatabase = errors.New("this evaluation needs ARGUS_DATABASE_URL")

// Env is what the commands need from the process.
type Env struct {
	DatabaseURL string
	Out, Err    io.Writer
}

// Commands lists the eval subcommands with one line each.
var Commands = map[string]string{
	"eval":           "run the gold-set evaluation and the release gates",
	"eval-knowledge": "score entity resolution, contradictions and summaries on the planted scenario",
	"eval-temporal":  "temporal correctness gates on both time axes",
	"eval-active":    "active review order against the fixed queue",
	"eval-align":     "score the alignment matcher on the labelled set",
	"bench":          "public benchmarks: list, run, report",
}

// Run runs one eval subcommand.
func Run(ctx context.Context, name string, args []string, env Env) error {
	switch name {
	case "eval":
		return evalCmd(ctx, args, env)
	case "eval-knowledge":
		return knowledgeCmd(ctx, args, env)
	case "eval-temporal":
		return temporalCmd(ctx, args, env)
	case "eval-active":
		return activeCmd(ctx, args, env)
	case "eval-align":
		return alignCmd(ctx, args, env)
	case "bench":
		return benchCmd(ctx, args, env)
	}
	return fmt.Errorf("unknown command %q", name)
}

// heuristic makes the heuristic backend; no other backend is offered by the eval commands, so no model is called.
func heuristic(name string) (pipeline.BackendFactory, error) {
	if name != "heuristic" {
		return nil, fmt.Errorf("backend %q: only the heuristic backend is available to the eval commands", name)
	}
	return func() extraction.Backend { return extraction.NewHeuristic() }, nil
}

// evalCmd is argus eval.
func evalCmd(ctx context.Context, args []string, env Env) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	domain := fs.String("domain", "saas_support", "saas_support | insurance_claims")
	split := fs.String("split", "test", "test | holdout")
	backend := fs.String("backend", "heuristic", "extraction backend")
	out := fs.String("out", "eval_results", "directory for the results file")
	runs := fs.Int("runs", 1, "runs; gates take the worst")
	baseline := fs.String("baseline", "", "previous results file for the regression test")
	goldFile := fs.String("gold-file", "", "gold JSON; default regenerates the synthetic set from its seed")
	abl := fs.Bool("ablations", true, "run the ablations")
	sub := fs.Bool("subsample", true, "also measure stability on 85% subsamples")
	strict := fs.Bool("strict", false, "fail unless every gate passes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	be, err := heuristic(*backend)
	if err != nil {
		return err
	}
	g, err := LoadGold(*domain, *goldFile)
	if err != nil {
		return err
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	cfg := pipeline.DefaultConfig()
	cfg.Split, cfg.Subsample = *split, *sub
	h := &pipeline.Harness{Env: pe, Ctx: ctx, Backend: be, Cfg: cfg}
	logf := func(s string) { _, _ = fmt.Fprintln(env.Err, s) }
	res, err := RunAll(h, g, Options{Runs: *runs, Ablations: *abl, Log: logf})
	if err != nil {
		return err
	}
	file := filepath.Join(*out, fmt.Sprintf("%s-%s-%s.json", g.Data.Domain, *split, *backend))
	if err := Save(res, file); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s\n\nresults: %s\n", SummaryMarkdown(res), file)
	s := res["summary"].(M)
	bad := s["hard_gates_passed"] != true || (*strict && len(s["failed"].([]any)) > 0)
	if *baseline != "" {
		reg, err := regressionAgainst(res, *baseline)
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(reg, "", " ")
		_, _ = fmt.Fprintln(env.Out, string(b))
		bad = bad || reg["regressed"] == true
	}
	if bad {
		return ErrGates
	}
	return nil
}

// regressionAgainst runs the regression test of a fresh result against a baseline file.
func regressionAgainst(res M, file string) (M, error) {
	base, err := Load(file)
	if err != nil {
		return nil, err
	}
	fresh, err := roundTrip(res)
	if err != nil {
		return nil, err
	}
	return Regression(fresh, base, 1000), nil
}

// roundTrip re-reads a result through JSON so it has the shapes of a decoded file.
func roundTrip(res M) (M, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var out M
	return out, json.Unmarshal(b, &out)
}

// knownFails parses a comma-separated list of gates known to fail.
func knownFails(s string) map[string]bool {
	out := map[string]bool{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out[x] = true
		}
	}
	return out
}
