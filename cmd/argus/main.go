// Command argus runs Argus core: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, migrate, reap and version. Settings come from ARGUS_* environment variables, listed in
// docs/configuration.md, with flags for the few that change per run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/llm"
	"github.com/gstamatakis95/argus-core/internal/review"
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

// migrate applies the queue's migrations; each domain adds its own here as it is ported.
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
	sd, err := settings.Open(ctx, u)
	if err != nil {
		return err
	}
	sd.Close()
	ing, err := db.Open(ctx, u, "ingest")
	if err != nil {
		return err
	}
	defer ing.Close()
	if err := ing.Migrate(ctx, store.Migrations(), ingest.Migrations()); err != nil {
		return err
	}
	ld, err := db.Open(ctx, u, llm.Schema)
	if err != nil {
		return err
	}
	defer ld.Close()
	if err := ld.Migrate(ctx, store.Migrations(), llm.Migrations()); err != nil {
		return err
	}
	rd, err := db.Open(ctx, u, review.DBSchema)
	if err != nil {
		return err
	}
	defer rd.Close()
	if err := rd.Migrate(ctx, store.Migrations(), review.Migrations()); err != nil {
		return err
	}
	slog.Info("migrations applied", "schemas", []string{jobs.Schema, settings.Schema, "ingest", llm.Schema,
		review.DBSchema})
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
