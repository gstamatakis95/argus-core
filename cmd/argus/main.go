// Command argus runs Argus: every domain in one process by default, or one domain per process when deployed
// apart. Subcommands: serve, demo, load, mcp, access, migrate, and version. Settings come from
// argus.yaml and secrets from the environment, see docs/pages/configuration.html, with flags for the few that change
// per run.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	demos "github.com/gstamatakis95/argus-knowledge-base/internal/demo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry/otlp"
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
  serve     run every domain, the workbench and the agent tools on one address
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

// The access subcommand: a way back in for whoever can open the database. It sets a password that was lost, or makes an
// access token for the owner of an installation where people sign in with a provider.

// errAccess is how the subcommand is used.
var errAccess = errors.New("usage: argus access [flags] password [username password] | init [name]")

// accessFor runs the verb of the subcommand.
func accessFor(ctx context.Context, args []string, out io.Writer) error {
	s, err := parse("access", args, nil)
	if err != nil {
		return err
	}
	if len(s.words) == 0 {
		return errAccess
	}
	verb, rest := s.words[0], s.words[1:]
	do := map[string]func(context.Context, *core.Domains, []string, io.Writer) error{
		"init": accessInit, "password": accessPassword}[verb]
	if do == nil {
		return errAccess
	}
	s.SearchURL = config.MemorySearch
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return do(ctx, d, rest, out)
}

// accessInit prints a new access token for the owner of the default workspace, who gets a name the first time.
func accessInit(ctx context.Context, d *core.Domains, words []string, out io.Writer) error {
	token, err := d.Access.FirstOwner(ctx, strings.Join(words, " "))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n\nThis is shown once. Send it as \"Authorization: Bearer <token>\".\n", token)
	return err
}

// accessPassword sets the password of a username, and signs them out everywhere.
func accessPassword(ctx context.Context, d *core.Domains, words []string, out io.Writer) error {
	if len(words) == 0 {
		words = []string{people.StandardName, people.StandardPassword}
	}
	if len(words) != 2 {
		return errAccess
	}
	if err := d.Access.ResetPassword(ctx, words[0], words[1]); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "%s signs in with the new password from now on.\n", words[0])
	return err
}

// The demo subcommand: fill a fresh database with the sample corpus through the Go domains, then serve it.

// demo seeds the demo data and serves the result unless --serve=false. The sample goes first, since the demo data makes
// the installation one that is used.
func demo(ctx context.Context, args []string, out io.Writer) error {
	var domain string
	var serveAfter, backdate, withAlerts, team bool
	s, err := parse("demo", args, func(fs *flag.FlagSet, s *setup) {
		serving(fs, s)
		fs.StringVar(&domain, "domain", "saas_support", "saas_support | insurance_claims | knowledge | temporal")
		fs.BoolVar(&backdate, "backdate", false,
			"temporal only: learn each call the day after it took place, so questions about past belief have an answer")
		fs.BoolVar(&withAlerts, "alerts", true, "add watches and a few calls that raise alerts")
		fs.BoolVar(&team, "team", false,
			"make the invented people of the demo members, to try how several people work together")
		fs.BoolVar(&serveAfter, "serve", true, "serve the workbench after seeding")
	})
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := s.greet(ctx, d); err != nil {
		return err
	}
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	if err := demos.Seed(ctx, d, demos.Options{Domain: domain, Alerts: withAlerts,
		Backdate: backdate, Team: team, Log: logf}); err != nil {
		return err
	}
	if !serveAfter {
		return nil
	}
	return runServer(ctx, d, s)
}

// The load subcommand: bring a large body of entries in from lines of JSON.

// loading are the flags of argus load.
type loading struct {
	core.LoadOptions
	source, mapping, tenant, namespace string
}

// typed is standard input that is read until ctx ends. A read of it cannot be broken off, so it goes on alone, and the
// program does not wait for it.
type typed struct {
	ctx  context.Context
	in   io.Reader
	got  chan []byte
	fail error
	left []byte
}

// readUntil hands on what comes from in until ctx ends.
func readUntil(ctx context.Context, in io.Reader) *typed {
	t := &typed{ctx: ctx, in: in, got: make(chan []byte)}
	go t.pump()
	return t
}

// pump reads for as long as somebody wants it.
func (t *typed) pump() {
	defer close(t.got)
	for {
		b := make([]byte, 64<<10)
		n, err := t.in.Read(b)
		if n > 0 {
			select {
			case t.got <- b[:n]:
			case <-t.ctx.Done():
				return
			}
		}
		if err != nil {
			t.fail = err
			return
		}
	}
}

// Read hands on what was read.
func (t *typed) Read(p []byte) (int, error) {
	if len(t.left) == 0 {
		select {
		case b, ok := <-t.got:
			if !ok {
				return 0, cmp.Or(t.ctx.Err(), t.fail)
			}
			t.left = b
		case <-t.ctx.Done():
			return 0, t.ctx.Err()
		}
	}
	n := copy(p, t.left)
	t.left = t.left[n:]
	return n, nil
}

// loadEntries reads entries from a file, or from standard input when it is "-" or left out, and prints what it did.
func loadEntries(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	var l loading
	s, err := parse("load", args, func(fs *flag.FlagSet, _ *setup) {
		fs.StringVar(&l.source, "source", "entries", "name of the source, part of every document's reference")
		fs.StringVar(&l.mapping, "map", "", "a jq expression that makes an entry of a line, or @file with one in it")
		fs.StringVar(&l.tenant, "tenant", scope.Default.Tenant, "tenant to load into")
		fs.StringVar(&l.namespace, "namespace", scope.Default.Namespace, "namespace to load into")
		fs.IntVar(&l.Workers, "workers", 8, "entries stored at once")
		fs.BoolVar(&l.StoreOnly, "store-only", false, "store the entries and read no facts")
		fs.IntVar(&l.Sample, "sample", 0, "read this many entries only and tell what the rest would cost")
		fs.IntVar(&l.Discover, "discover", 40, "entries to propose classes and properties from when there are none")
		fs.Float64Var(&l.BudgetUSD, "budget", 0, "the most that reading may cost, in dollars (models.budget_usd)")
	})
	if err != nil {
		return err
	}
	if len(s.words) > 1 {
		return errors.New("load takes one file")
	}
	if len(s.words) == 1 && s.words[0] != "-" {
		f, err := os.Open(s.words[0])
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		in = f
	} else {
		in = readUntil(ctx, in)
	}
	if len(s.words) == 0 {
		_, _ = fmt.Fprintln(os.Stderr, "no file is named, so the entries are read from standard input, one a line, "+
			"until it ends")
	}
	if name, ok := strings.CutPrefix(l.mapping, "@"); ok {
		raw, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		l.mapping = string(raw)
	}
	src, err := documents.NewLines(l.source, in, l.mapping)
	if err != nil {
		return err
	}
	sc, err := scope.New(l.tenant, l.namespace)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Search.Touch(ctx, sc); err != nil {
		return err
	}
	l.Log = func(format string, a ...any) { _, _ = fmt.Fprintf(os.Stderr, format+"\n", a...) }
	got, err := core.LoadEntries(scope.With(ctx, sc), d, src, l.LoadOptions)
	if got != nil {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = errors.Join(err, enc.Encode(got))
	}
	return err
}

// What every command starts from: its flags, argus.yaml and the secrets of the environment, read once.

// setup is what one run works with.
type setup struct {
	config.Config
	config.Secrets
	words  []string
	static string
}

// parse reads the flags of a command, then the file and the environment, and switches telemetry on.
func parse(name string, args []string, extra func(*flag.FlagSet, *setup)) (*setup, error) {
	fs, s := flag.NewFlagSet(name, flag.ContinueOnError), &setup{}
	file := fs.String("config", "", "read this file instead of "+config.File)
	var set []string
	fs.Func("set", "set one value of the file, as path=value (repeatable)", func(v string) error {
		set = append(set, v)
		return nil
	})
	if extra != nil {
		extra(fs, s)
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	s.words = fs.Args()
	addr := s.Addr
	var err error
	if s.Config, s.Secrets, err = config.Load(*file, set); err != nil {
		return nil, err
	}
	if s.DatabaseURL == "" {
		return nil, db.ErrNoURL
	}
	s.Addr = cmp.Or(addr, s.Addr, "127.0.0.1:8080")
	otlp.Register(otlp.Options{Version: version, URL: s.OTLP.URL, Headers: s.OTLP.Headers,
		SkipLog: s.OTLP.SkipLog})
	return s, telemetry.Configure(s.Telemetry)
}

// serving declares the flags of the commands that serve.
func serving(fs *flag.FlagSet, s *setup) {
	fs.StringVar(&s.Addr, "addr", "", "address to listen on (127.0.0.1:8080)")
	fs.StringVar(&s.static, "static", "", "serve the workbench files from this folder instead of the embedded copy")
}

// open opens every domain.
func (s *setup) open(ctx context.Context) (*core.Domains, error) {
	return core.Open(ctx, core.Options{URL: s.DatabaseURL, Version: version, Config: s.Config})
}

// options are the server options.
func (s *setup) options() server.Options {
	o := server.Options{DatabaseURL: s.DatabaseURL, Config: s.Config, Version: version, Token: s.APIToken,
		AccessLog: s.Telemetry == otlp.Name && !s.OTLP.SkipLog,
		Guides:    []server.Guides{{Repository: "argus-knowledge-base", Files: docs.Files}}}
	if s.static != "" {
		o.Static = os.DirFS(s.static)
	}
	return o
}

// The serve subcommand: every domain over one database, wired to each other, their Connect handlers, the
// calls and files with the workbench UI, and the worker that reads dropped files, all in one process.

// serve runs every domain, the workbench and the worker on one address until ctx ends.
func serve(ctx context.Context, args []string) error {
	s, err := parse("serve", args, serving)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return runServer(ctx, d, s)
}

// drain is how long the process waits for running jobs once it serves no more. With rpc.Drain before it, which open
// requests get, a stop takes at most 23 seconds. That leaves a margin in the 30 that Kubernetes gives a process.
const drain = 15 * time.Second

// beside runs serve with work next to it until ctx ends or one of them fails, and stops both. It returns once work has
// ended, or after wait, so that what they share can be closed.
func beside(ctx context.Context, wait time.Duration, serve, work func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := work(ctx)
		if err != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
			err = nil
		}
		done <- err
		if err != nil {
			cancel()
		}
	}()
	err := serve(ctx)
	cancel()
	late := time.NewTimer(wait)
	defer late.Stop()
	select {
	case failed := <-done:
		return errors.Join(err, failed)
	case <-late.C:
		slog.WarnContext(ctx, "stopping while jobs still run, they are tried again later", "waited", wait.String())
	}
	return err
}

// runServer serves the domains and runs their worker beside them. It returns when both have stopped.
func runServer(ctx context.Context, d *core.Domains, s *setup) error {
	o, err := s.options(), error(nil)
	if o.Providers, err = server.Plugins(ctx, nil, s.SignIn.Plugins); err != nil {
		return err
	}
	o.Passwords = !s.SignIn.Open && len(o.Providers) == 0
	srv := server.Of(d, o)
	if err := welcome(ctx, srv, o, s.Addr); err != nil {
		return err
	}
	if err := s.greet(ctx, d); err != nil {
		return err
	}
	telemetry.AddGaugeSource(func() { count(ctx, srv) })
	return beside(ctx, drain, func(ctx context.Context) error {
		if err := srv.Serve(ctx, s.Addr); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}, func(ctx context.Context) error {
		if err := srv.Work(ctx); err != nil {
			return fmt.Errorf("the worker stopped: %w", err)
		}
		return nil
	})
}

// count reports what the knowledge base holds while the program runs.
func count(ctx context.Context, srv *server.Server) {
	if ctx.Err() != nil {
		return
	}
	if err := srv.Gauges(ctx); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "could not count the knowledge base", "err", err)
	}
}

// welcome says in the log where Argus is and how to get in, and warns when that is too easy for an address that other
// machines reach.
func welcome(ctx context.Context, srv *server.Server, o server.Options, addr string) error {
	ui := "http://" + strings.TrimPrefix(addr, "http://")
	slog.InfoContext(ctx, "argus serving", "addr", addr, "version", version, "ui", ui)
	if names := config.Unread(); len(names) > 0 {
		slog.WarnContext(ctx, "a key in the environment is not read any more: enter it on the screen Models",
			"variables", strings.Join(names, ", "), "models", ui+"/#models")
	}
	if !o.Passwords {
		if len(o.Providers) == 0 && o.Token == "" && !local(addr) {
			slog.WarnContext(ctx,
				"nobody signs in here (sign_in.open): whoever reaches this address may do everything", "ui", ui)
		}
		return nil
	}
	standard, err := srv.FirstAdmin(ctx)
	if err != nil || !standard {
		return err
	}
	slog.InfoContext(ctx, "sign in as admin with the password admin", "ui", ui)
	if !local(addr) {
		slog.WarnContext(ctx,
			"the password of admin is still admin: change it before anybody else can reach this address", "ui", ui)
	}
	return nil
}

// greet loads the sample beside an installation that nobody used yet, for whoever comes first. Someone who signs in
// with a provider gets it then, by their own name.
func (s *setup) greet(ctx context.Context, d *core.Domains) error {
	if s.NoSample || len(s.SignIn.Plugins) > 0 {
		return nil
	}
	first := "reviewer"
	if !s.SignIn.Open {
		first = people.StandardName
	}
	_, err := d.Welcome(ctx, scope.DefaultTenant, first)
	return err
}

// local tells whether only this machine reaches an address.
func local(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// stdio serves the agent tools over MCP on standard input and output, in the scope that its flags name.
func stdio(ctx context.Context, args []string) error {
	var tenant, namespace string
	s, err := parse("mcp", args, func(fs *flag.FlagSet, _ *setup) {
		fs.StringVar(&tenant, "tenant", "", "the tenant to work in (default)")
		fs.StringVar(&namespace, "namespace", "", "the namespace to work in (default)")
	})
	if err != nil {
		return err
	}
	sc, err := scope.New(tenant, namespace)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	return server.Of(d, s.options()).Stdio(ctx, sc)
}
