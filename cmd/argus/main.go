// Command argus runs Argus core: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, demo, mcp, migrate, reap, version and the evaluations. Settings come from ARGUS_*
// environment variables, listed in docs/configuration.md, with flags for the few that change per run.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-core/benchmarks/evals"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
	"github.com/gstamatakis95/argus-core/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// usage is printed for -h and unknown subcommands.
const usage = `usage: argus <command> [flags]

commands:
  serve     run every domain, the REST gateway and the workbench on one address
  demo      fill a fresh database with the sample corpus, then serve it
  mcp       serve the agent tools over MCP on standard input and output
  migrate   apply every pending Postgres migration and exit
  reap      return expired job leases, end stale uploads and drop old finished jobs
  version   print the version

evaluations (they need ARGUS_DATABASE_URL, and call a model only with --backend model):
  eval            run the gold-set evaluation and the release gates
  eval-knowledge  score entity resolution, contradictions and summaries on the planted scenario
  eval-temporal   temporal correctness gates on both time axes
  eval-active     active review order against the fixed queue
  eval-valid-time valid time read by a model against the rules (--backend heuristic calls no model)
  eval-align      score the alignment matcher on the labelled set
  bench           public benchmarks: list, run, audit
`

// main runs a subcommand until it returns or the process is told to stop.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		slog.Error("argus failed", "err", err)
		stop()
		os.Exit(1)
	}
}

// run dispatches a subcommand.
func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(out, usage)
		return errors.New("no command")
	}
	telemetry.Configure(config.Get("TELEMETRY", "none"))
	defer telemetry.Current().Close()
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:])
	case "demo":
		return demo(ctx, args[1:], out)
	case "mcp":
		return stdio(ctx)
	case "migrate":
		return migrate(ctx)
	case "reap":
		return reap(ctx)
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	case "eval", "eval-knowledge", "eval-temporal", "eval-active", "eval-valid-time",
		"eval-align", "bench":
		return evals.Run(ctx, args[0], args[1:], evals.Env{DatabaseURL: config.Get("DATABASE_URL", ""), Out: out,
			Err: os.Stderr})
	case "-h", "--help", "help":
		_, err := fmt.Fprint(out, usage)
		return err
	}
	_, _ = fmt.Fprint(out, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// databaseURL returns ARGUS_DATABASE_URL or ErrNoURL.
func databaseURL() (string, error) {
	u := config.Get("DATABASE_URL", "")
	if u == "" {
		return "", db.ErrNoURL
	}
	return u, nil
}

// migrate applies the queue's migrations and every domain's, each in its own schema.
func migrate(ctx context.Context) error {
	u, err := databaseURL()
	if err != nil {
		return err
	}
	if err := server.Migrate(ctx, u); err != nil {
		return err
	}
	slog.Info("migrations applied", "schemas", server.Schemas())
	return nil
}

// reap runs one pass of the job reaper.
func reap(ctx context.Context) error {
	u, err := databaseURL()
	if err != nil {
		return err
	}
	d, err := jobs.Open(ctx, u)
	if err != nil {
		return err
	}
	defer d.Close()
	ttl := config.Duration("JOBS_WAITING_TTL", time.Hour)
	keep := time.Duration(config.Int("JOBS_KEEP_DONE_DAYS", 7)) * 24 * time.Hour
	n, err := jobs.Reap(ctx, d, ttl, keep)
	if err == nil {
		slog.Info("reaped jobs", "touched", n)
	}
	return err
}
