// argus bench: the public benchmarks through the pipeline, with the heuristic backend.

package evals

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/bench"
	"github.com/gstamatakis95/argus-core/internal/evals/pipeline"
)

// errBenchUsage is a bench command line without a known subcommand.
var errBenchUsage = errors.New("usage: argus bench list | run <name> [--split dev|test] [--setting s] [--n N]")

// benchCmd is argus bench list and argus bench run.
func benchCmd(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 {
		return errBenchUsage
	}
	switch args[0] {
	case "list":
		for _, b := range bench.Benchmarks {
			_, _ = fmt.Fprintf(env.Out, "%s: settings %s; licence %s\n", b.Name, strings.Join(b.Settings, ", "),
				b.License)
		}
		return nil
	case "run":
		return benchRun(ctx, args[1:], env)
	}
	return errBenchUsage
}

// benchRun is argus bench run <name>.
func benchRun(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errBenchUsage
	}
	name := args[0]
	spec := bench.Find(name)
	if spec == nil {
		return fmt.Errorf("unknown benchmark %q", name)
	}
	fs := flag.NewFlagSet("bench run", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	split := fs.String("split", "dev", "dev (tuning) | test (reported; run once per frozen configuration)")
	setting := fs.String("setting", "", "benchmark setting; default the first")
	n := fs.Int("n", -2, "documents (per ontology or service where that applies); default per benchmark")
	backend := fs.String("backend", "heuristic", "extraction backend")
	out := fs.String("out", "eval_results/bench", "directory for the scores")
	full := fs.String("full", "runs/bench-full", "directory for the full record with predictions (not committed)")
	tag := fs.String("tag", "", "tag in the file name")
	seed := fs.Int("seed", 13, "sample seed")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if _, err := heuristic(*backend); err != nil {
		return err
	}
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
	res, path, err := bench.Run(ctx, pe, name, bench.HeuristicFactory, *backend, bench.Options{Split: *split, N: *n,
		Seed: *seed, Setting: *setting, Log: logf}, *out, *full, *tag)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s/%s/%s: %v -> %s\n", name, res["setting"], *split, res["headline"], path)
	return nil
}
