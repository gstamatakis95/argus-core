// Command argus runs Argus: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, demo, load, mcp, access, migrate, and version. Settings come from
// argus.yaml and secrets from the environment, see docs/pages/configuration.html, with flags for the few that change
// per run.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// version is set at build time with -ldflags "-X main.version=...". Else it is what Go knows of the build.
var version = "dev"

// init asks Go for the version when none was set: after `go install ...@v0.3.0` it is that one, and in a checkout one
// made of the commit.
func init() {
	if info, ok := debug.ReadBuildInfo(); ok && version == "dev" {
		version = versionOf(info.Main.Version)
	}
}

// versionOf is the version to show for one that Go recorded. It records none, or (devel), for `go run` and tests.
func versionOf(recorded string) string {
	if recorded == "" || recorded == "(devel)" {
		return "dev"
	}
	return recorded
}

// usage is printed for -h and unknown subcommands.
const usage = `usage: argus <command> [flags]

settings: --config <file> reads another file than argus.yaml, --set path=value sets one value, for example
  --set settings.extraction.backend=model. Both go after the command and work with every command but version.

commands:
  serve     run every domain, the REST gateway and the workbench on one address
  demo      fill a fresh database with the sample corpus, then serve it
  load      store a large body of dated entries and read their facts: argus load entries.jsonl
  mcp       serve the agent tools over MCP on standard input and output
  access    set a password, by default that of admin to admin: argus access password [username password]
            or make an access token for the owner: argus access init [name]
  migrate   bring the database up to date and exit. With --check only say what that would do, and fail when this
            version cannot use the database
  version   print the version

The benchmarks are apart: make bench, or go run ./benchmarks -h.
`

// logToSink gives what the program logs to the telemetry too, when that takes the log. Lines look as before: Go sends
// the log package through a new default logger, which would write to itself here, so that is put back.
func logToSink() {
	out, flags := log.Writer(), log.Flags()
	slog.SetDefault(slog.New(telemetry.Logs(slog.Default().Handler())))
	log.SetOutput(out)
	log.SetFlags(flags)
}

// main runs a subcommand until it returns or the process is told to stop. Told twice, the process ends at once.
// The flags of a command, asked for with -h, are no failure.
func main() {
	logToSink()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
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
	defer func() { telemetry.Current().Close() }()
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:])
	case "demo":
		return demo(ctx, args[1:], out)
	case "load":
		return loadEntries(ctx, args[1:], os.Stdin, out)
	case "mcp":
		return stdio(ctx, args[1:])
	case "access":
		return accessFor(ctx, args[1:], out)
	case "migrate":
		return migrate(ctx, args[1:], out)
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

// migrate brings the database up to date, or says what that would change.
func migrate(ctx context.Context, args []string, out io.Writer) error {
	only := false
	s, err := parse("migrate", args, func(fs *flag.FlagSet, _ *setup) {
		fs.BoolVar(&only, "check", false, "change nothing and say what would be changed")
	})
	if err != nil {
		return err
	}
	if only {
		st, err := server.Look(ctx, s.DatabaseURL)
		return errors.Join(err, describe(out, st))
	}
	if err := server.Migrate(ctx, s.DatabaseURL, version); err != nil {
		return err
	}
	slog.InfoContext(ctx, "the database is up to date", "version", version)
	return nil
}

// describe prints how a database compares with this program.
func describe(out io.Writer, st server.Database) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(struct {
		Program string `json:"program"`
		server.Database
	}{version, st})
}
