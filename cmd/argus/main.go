// Command argus runs Argus core: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, migrate, reap, version and the evaluations. Settings come from ARGUS_* environment
// variables, listed in
// docs/configuration.md, with flags for the few that change per run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/evals"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/llm"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/internal/settings"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// usage is printed for -h and unknown subcommands.
const usage = `usage: argus <command> [flags]

commands:
  serve     run the domains and the health check on one address
  migrate   apply every pending Postgres migration and exit
  reap      return expired job leases, end stale uploads and drop old finished jobs
  version   print the version

evaluations (no model is called; they need ARGUS_DATABASE_URL):
  eval            run the gold-set evaluation and the release gates
  eval-knowledge  score entity resolution, contradictions and summaries on the planted scenario
  eval-temporal   temporal correctness gates on both time axes
  eval-active     active review order against the fixed queue
  eval-align      score the alignment matcher on the labelled set
  bench           public benchmarks: list, run, report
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
	case "migrate":
		return migrate(ctx)
	case "reap":
		return reap(ctx)
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	case "eval", "eval-knowledge", "eval-temporal", "eval-active", "eval-align", "bench":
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

// serve runs the mounted domains on one address until ctx ends.
func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", config.Get("ADDR", "127.0.0.1:8080"), "address to listen on (ARGUS_ADDR)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	srv := rpc.NewServer(nil)
	kset.InstallLLM()
	if u, err := databaseURL(); err == nil {
		sd, err := settings.Open(ctx, u)
		if err != nil {
			return err
		}
		defer sd.Close()
		svc := settings.NewService(&settings.Store{DB: sd}, config.Duration("SETTINGS_TTL", 5*time.Second))
		kset.Install(svc.Resolver)
		srv.Mount(svc.Mount())
	}
	o := llm.Options{}
	if u := config.Get("DATABASE_URL", ""); u != "" {
		d, err := db.Open(ctx, u, llm.Schema)
		if err != nil {
			return err
		}
		defer d.Close()
		o.DB = d
	}
	l, err := llm.Build(ctx, o)
	if err != nil {
		return err
	}
	srv.Mount(l.Mount)
	slog.Info("argus serving", "addr", *addr, "version", version)
	return srv.Serve(ctx, *addr)
}

// domainSchemas lists each domain's Postgres schema and its own migrations (the store base comes first).
func domainSchemas() []struct {
	name string
	fs   []fs.FS
} {
	base := store.Migrations()
	return []struct {
		name string
		fs   []fs.FS
	}{
		{settings.Schema, settings.Migrations()},
		{registry.Schema, []fs.FS{base, registry.Migrations()}},
		{"ingest", []fs.FS{base, ingest.Migrations()}},
		{"knowledge", []fs.FS{base, knowledge.Migrations()}},
		{"extraction", []fs.FS{base, extraction.Migrations()}},
		{llm.Schema, []fs.FS{base, llm.Migrations()}},
		{review.DBSchema, []fs.FS{base, review.Migrations()}},
		{search.DBSchema, []fs.FS{base, search.Migrations()}},
		{alerts.Schema, []fs.FS{base, alerts.Migrations()}},
		{align.Schema, []fs.FS{base, align.Migrations()}},
	}
}

// migrate applies the queue's migrations and then every domain's, each in its own schema.
func migrate(ctx context.Context) error {
	u, err := databaseURL()
	if err != nil {
		return err
	}
	d, err := jobs.Open(ctx, u)
	if err != nil {
		return err
	}
	d.Close()
	names := []string{jobs.Schema}
	for _, sch := range domainSchemas() {
		if err := migrateSchema(ctx, u, sch.name, sch.fs); err != nil {
			return fmt.Errorf("migrate %s: %w", sch.name, err)
		}
		names = append(names, sch.name)
	}
	slog.Info("migrations applied", "schemas", names)
	return nil
}

// migrateSchema opens one schema and applies its migrations.
func migrateSchema(ctx context.Context, url, schema string, fsys []fs.FS) error {
	d, err := db.Open(ctx, url, schema)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Migrate(ctx, fsys...)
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
