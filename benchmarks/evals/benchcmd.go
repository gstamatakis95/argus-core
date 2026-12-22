// argus bench: the public benchmarks through the pipeline, and a second opinion on their results.

package evals

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/benchmarks/public"
	"github.com/gstamatakis95/argus-core/internal/extraction"
)

// errBenchUsage is a bench command line without a known subcommand.
var errBenchUsage = errors.New("usage: argus bench list | run <name> [--split dev|test] [--setting s] [--n N]" +
	" | audit <results file with predictions> [--n N]")

// benchCmd is argus bench list and argus bench run.
func benchCmd(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 {
		return errBenchUsage
	}
	switch args[0] {
	case "list":
		for _, b := range public.Benchmarks {
			_, _ = fmt.Fprintf(env.Out, "%s: settings %s; licence %s\n", b.Name, strings.Join(b.Settings, ", "),
				b.License)
		}
		return nil
	case "run":
		return benchRun(ctx, args[1:], env)
	case "audit":
		return benchAudit(ctx, args[1:], env)
	}
	return errBenchUsage
}

// benchRun is argus bench run <name>.
func benchRun(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errBenchUsage
	}
	name := args[0]
	spec := public.Find(name)
	if spec == nil {
		return fmt.Errorf("unknown benchmark %q", name)
	}
	fs := flag.NewFlagSet("bench run", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	split := fs.String("split", "dev", "dev (tuning) | test (reported; run once per frozen configuration)")
	setting := fs.String("setting", "", "benchmark setting; default the first")
	n := fs.Int("n", -2, "documents (per ontology or service where that applies); default per benchmark")
	bf := addBackendFlags(fs, "heuristic")
	out := fs.String("out", "benchmarks/results/bench", "directory for the scores")
	full := fs.String("full", "runs/bench-full", "directory for the full record with predictions (not committed)")
	tag := fs.String("tag", "", "tag in the file name")
	seed := fs.Int("seed", 13, "sample seed")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	factory, err := bf.factory(ctx, env)
	if err != nil {
		return err
	}
	be := factory()
	if *n == -2 {
		*n = spec.DefaultN[*split]
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	logf := func(s string) { _, _ = fmt.Fprintln(env.Err, s) }
	res, path, err := public.Run(ctx, pe, name, func() extraction.Backend { return be }, *bf.name,
		public.Options{Split: *split, N: *n, Seed: *seed, Setting: *setting, Log: logf}, *out, *full, *tag)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s/%s/%s: %v -> %s\n", name, res["setting"], *split, res["headline"], path)
	return nil
}

// benchAudit is argus bench audit <file>: the judge model reads a sample of a run's false positives against their
// sources, and a sample of its facts against the evidence it cited.
func benchAudit(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errBenchUsage
	}
	fs := flag.NewFlagSet("bench audit", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	n := fs.Int("n", 25, "facts judged per question")
	out := fs.String("out", "benchmarks/results/bench", "directory for the verdicts")
	full := fs.String("full", "runs/bench-full", "directory for the record with the cited text (not committed)")
	budget := fs.Float64("budget-usd", 0, "stop once this much is spent; 0 takes ARGUS_BUDGET_USD")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	judge, err := modelBackend(ctx, env.Gen, *budget)
	if err != nil {
		return err
	}
	res, path, err := public.Audit(ctx, args[0], judge, *n, 13, *out, *full)
	if err != nil {
		return err
	}
	fp, ev := res["false_positives"].(M), res["evidence"].(M)
	_, _ = fmt.Fprintf(env.Out, "false positives the source supports: %v/%v; facts entailed by their cited evidence: "+
		"%v/%v -> %s\n", fp["supported_by_source"], fp["judged"], ev["entailed_by_cited_evidence"], ev["judged"], path)
	return nil
}
