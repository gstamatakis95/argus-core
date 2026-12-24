// Command argus runs Argus core: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, demo, load, quiz, mcp, access, migrate, reap, and version. Settings come from
// argus.yaml and secrets from the environment, see docs/configuration.md, with flags for the few that change per run.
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

	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
	"github.com/gstamatakis95/argus-core/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// usage is printed for -h and unknown subcommands.
const usage = `usage: argus <command> [flags]

settings: --config <file> reads another file than argus.yaml, --set path=value sets one value, for example
  --set settings.extraction.backend=model. Both go after the command and work with every command but version.

commands:
  serve     run every domain, the REST gateway and the workbench on one address
  demo      fill a fresh database with the sample corpus, then serve it
  load      store a large body of dated entries and read their facts: argus load entries.jsonl
  quiz      ask questions with known answers and score them: argus quiz questions.jsonl --model --judge
  mcp       serve the agent tools over MCP on standard input and output
  access    make an access token for the owner: argus access init [name]
  migrate   apply every pending Postgres migration and exit
  reap      return expired job leases, end stale uploads and drop old finished jobs
  version   print the version

The benchmarks are apart: make bench, or go run ./benchmarks -h.
`

// main runs a subcommand until it returns or the process is told to stop. Told twice, the process ends at once.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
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
	defer telemetry.Current().Close()
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:])
	case "demo":
		return demo(ctx, args[1:], out)
	case "load":
		return loadEntries(ctx, args[1:], os.Stdin, out)
	case "quiz":
		return askAll(ctx, args[1:], out)
	case "mcp":
		return stdio(ctx, args[1:])
	case "access":
		return accessInit(ctx, args[1:], out)
	case "migrate":
		return migrate(ctx, args[1:])
	case "reap":
		return reap(ctx, args[1:])
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	case "-h", "--help", "help":
		_, err := fmt.Fprint(out, usage)
		return err
	}
	_, _ = fmt.Fprint(out, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// migrate applies the queue's migrations and every domain's, each in its own schema.
func migrate(ctx context.Context, args []string) error {
	s, err := parse("migrate", args, nil)
	if err != nil {
		return err
	}
	if err := server.Migrate(ctx, s.DatabaseURL); err != nil {
		return err
	}
	slog.Info("migrations applied", "schemas", server.Schemas())
	return nil
}

// How long the queue keeps what is over: an upload that never came, and a finished job.
const (
	keepWaiting = time.Hour
	keepDone    = 7 * 24 * time.Hour
)

// reap runs one pass of the job reaper.
func reap(ctx context.Context, args []string) error {
	s, err := parse("reap", args, nil)
	if err != nil {
		return err
	}
	q, err := jobs.Open(ctx, s.DatabaseURL)
	if err != nil {
		return err
	}
	defer q.Close()
	n, err := q.Reap(ctx, keepWaiting, keepDone)
	if err == nil {
		slog.Info("reaped jobs", "touched", n)
	}
	return err
}
