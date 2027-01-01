// Package server is Argus as a library: it opens every domain over one Postgres database and serves them as one
// HTTP handler (gRPC, gRPC-Web, Connect JSON, files, the workbench and MCP), with the work that goes on
// beside it. cmd/argus is this package with core's defaults. A platform embeds it and plugs in where search
// documents and files live (ports/search, ports/blob), model providers (ports/llmgateway) and what it sends to its
// telemetry (ports/telemetry). Everything else is core's.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/demo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	ports "github.com/gstamatakis95/argus-knowledge-base/ports/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/kafka"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/workbench"
)

// Options are the choices of one process. The zero value of each is core's default.
type Options struct {
	// DatabaseURL is the Postgres database every domain has a schema in (required).
	DatabaseURL string
	// Version is reported by /health, /readyz and MCP, and noted in the database when it changes the tables.
	Version string
	// Config is what the operator decided (the standard setup without a model).
	Config Config
	// SettingsTTL is how long a namespace's settings are cached (5 seconds).
	SettingsTTL time.Duration
	// Index holds the search documents (the Postgres that Config.SearchURL names, or the memory of the process).
	Index search.Index
	// Documents is the store that facts are read from (core's own, where files dropped on the workbench go).
	Documents documents.Store
	// Secrets keeps the secrets of the places rules reach (sealed in the database, with Config.SecretsKeyFile).
	Secrets secrets.Store
	// Reranker is what the reranker "service" asks to put search results in order (the one of Config).
	Reranker rerank.Reranker
	// Models are model providers of the host's own, next to those of Config. Their names can stand in its routes.
	Models []llmgateway.Provider
	// Blobs holds dropped files until they are read (the folder of Config).
	Blobs blob.Store
	// Static is the workbench (the copy built into the binary).
	Static fs.FS
	// Head is HTML that the host adds to the head of the workbench page, such as the script of its own monitoring. It
	// goes in as it is (nothing).
	Head string
	// Guides are the docs folders shown at /docs, each with its menu in site.json (none: /docs leads to GitHub). The
	// first is core's own, docs.Files.
	Guides []Guides
	// Token, when set, is the bearer token of whoever runs the program. Its holder may do everything, and everybody
	// else needs a token of their own. Without it, whoever reaches the program runs it, unless there are Providers or
	// Passwords.
	Token string
	// Passwords lets people sign in with a username and password. Whoever sets it calls FirstAdmin before Serve, or
	// nobody has one. With it, nobody runs the program just by reaching it.
	Passwords bool
	// Wrap goes around every route, inside the request log and metrics (nothing).
	Wrap func(http.Handler) http.Handler
	// Operations are what agents can do over MCP with the host's own routes and services, besides core's own.
	Operations []*ports.Catalogue
	// Providers say who makes a request (ports/identity). With one, nobody runs the program just by reaching it.
	Providers []identity.Provider
	// Engine decides about rights instead of core's own.
	Engine access.Engine
	// Follower keeps a copy of the grants. Every process of a host sets it, and at least one calls FollowGrants.
	Follower access.Follower
	// Streams are queues of the host's own whose messages come in as entries (ports/stream), next to those of Config.
	Streams []stream.Subscription
	// AccessLog writes one log line per request (off).
	AccessLog bool
}

// Guides is one docs folder: where it is under /docs, its repository on GitHub, and its files.
type Guides = operations.GuideSet

// Server is core, open and ready to serve.
type Server struct {
	d   *core.Domains
	o   Options
	api *rest.API
	who *people.Guard
}

// Open brings the database up to date and opens every domain.
func Open(ctx context.Context, o Options) (*Server, error) {
	d, err := core.Open(ctx, core.Options{URL: o.DatabaseURL, Version: o.Version, Config: o.Config,
		SettingsTTL: o.SettingsTTL, Blobs: o.Blobs, Documents: o.Documents, Index: o.Index, Secrets: o.Secrets,
		Reranker: o.Reranker, Models: o.Models})
	if err != nil {
		return nil, err
	}
	return Of(d, o), nil
}

// Plugins adds the identity providers that other processes serve at some addresses to a host's own, for
// Options.Providers. Each has to answer now. The operator names them in Config.SignIn.Plugins.
func Plugins(ctx context.Context, own []identity.Provider, addresses []string) ([]identity.Provider, error) {
	return people.Dial(ctx, own, addresses)
}

// Of serves domains that are open already.
func Of(d *core.Domains, o Options) *Server {
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Static == nil {
		o.Static = workbench.App()
	}
	d.Access.Operator, d.Access.Providers = operator(o.Token, o.Passwords || len(o.Providers) > 0),
		o.Providers
	d.Access.Passwords = o.Passwords
	who := o.Config.SignIn
	d.Access.Cfg = people.Config{BootstrapOwners: who.Owners, Creators: who.Creators, TrustEmail: who.TrustEmail}
	if o.Engine != nil {
		d.Access.Engine = o.Engine
	}
	if o.Follower != nil {
		d.Access.DB.Follow()
	}
	gate := &people.Guard{Access: d.Access}
	api := rest.New(d, rest.Options{Static: o.Static, Version: o.Version, Guard: gate, Guides: guidesOf(o.Guides),
		Head: o.Head})
	d.Views = api.Tools()
	return &Server{d: d, o: o, api: api, who: gate}
}

// operator tells which requests come from whoever runs the program: those with their token where one is set, else all
// of them, as on a laptop where nobody signs in, unless people can sign in.
func operator(token string, signin bool) func(http.Header) bool {
	if token != "" {
		return func(h http.Header) bool {
			return subtle.ConstantTimeCompare([]byte(h.Get("Authorization")), []byte("Bearer "+token)) == 1
		}
	}
	return func(http.Header) bool { return !signin }
}

// FirstAdmin makes the first account, admin, when there is none. Its password is Options.Token, or admin without one.
// It tells whether admin still opens it.
func (s *Server) FirstAdmin(ctx context.Context) (bool, error) {
	return s.d.Access.FirstAdmin(ctx, s.o.Token)
}

// guidesOf serves the guides. A folder with a broken menu is no reason not to start.
func guidesOf(sets []Guides) http.Handler {
	if len(sets) == 0 {
		return nil
	}
	h, err := operations.NewGuides(sets)
	if err != nil {
		slog.Error("the guides are not shown", "err", err)
		return nil
	}
	return h
}

// Close closes every connection.
func (s *Server) Close() {
	s.d.Close()
}

// Guard lets a request through to a route of the host once whoever makes it has a right (ports/access) in the namespace
// they chose. The host puts the routes in Wrap, and the handler finds who asks with access.PrincipalOf.
func (s *Server) Guard(action string, next http.Handler) http.Handler {
	return s.who.Wrap(s.api.Guarded(action, next))
}

// SignedIn tells whether a request carries a sign-in of its own: a session or a bearer token. Whether it is worth
// anything is found out later. A host asks before it lets a request act for whoever runs the program.
func SignedIn(h http.Header) bool {
	return people.HasSession(h) || h.Get("Authorization") != ""
}

// Handler serves everything.
func (s *Server) Handler() http.Handler {
	ops := s.operations()
	h := s.routes(ops)
	if s.o.Wrap != nil {
		h = s.o.Wrap(h)
	}
	ops.Serve = traced(h)
	return traced(observe(hardened(operations.Arriving(h)), s.o.AccessLog))
}

// routes serves everything without what a host puts around it. One guard answers for all of it.
func (s *Server) routes(ops *operations.Set) http.Handler {
	srv := rpc.NewServer(s.who)
	s.api.Mount(srv)
	srv.Mux.Handle("/", s.api)
	tools := http.MaxBytesHandler(operations.Checked(operations.MCPHandler(s.mcp(ops))), maxTool)
	guarded := s.api.Guarded(access.WorkspaceRead, tools)
	srv.Mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		rpc.SetRoute(r.Context(), "/mcp")
		guarded.ServeHTTP(w, r)
	})
	srv.Mux.HandleFunc("GET /readyz", s.ready)
	pages := people.Pages{Access: s.d.Access, Public: s.o.Config.SignIn.PublicURL, Lasts: sessionFor}
	pages.Register(srv.Mux)
	return people.Protect(s.who.Wrap(srv.Mux), s.o.Config.SignIn.PublicURL)
}

// sessionFor is how long somebody who signed in with a browser stays so.
const sessionFor = 12 * time.Hour

// maxTool is the most a request to the agent tools may send, 4 MB.
const maxTool = 4 << 20

// operations are core's operations and the host's.
func (s *Server) operations() *operations.Set {
	out := operations.New(append([]*ports.Catalogue{operations.Core()}, s.o.Operations...)...)
	out.Changes, out.Names = agentChanges{s.d}, unnamed(s.d)
	return out
}

// mcp makes the MCP server of the agent tools and the operations.
func (s *Server) mcp(ops *operations.Set) *mcp.Server {
	return operations.NewMCP(s.o.Version, append(ops.Tools(), s.d.Tools()...),
		func(ctx context.Context, name string, args []byte) (any, error) {
			out, err := ops.Call(ctx, name, args)
			if !errors.Is(err, tool.ErrNoTool) {
				return out, err
			}
			out, err = s.d.Tool(core.WithAgent(ctx, operations.CallerName(ctx)), name, args)
			if errors.Is(err, tool.ErrRefused) {
				return map[string]any{"error": err.Error(), "status": http.StatusForbidden}, nil
			}
			return out, err
		}, ops.Operation)
}

// Stdio serves MCP on standard input and output, in one scope, for an agent on the same machine. Its operations go
// around what a host puts in front of requests from the network, and carry the API token when there is one.
func (s *Server) Stdio(ctx context.Context, sc search.Scope) error {
	ops := s.operations()
	ops.Serve = s.routes(ops)
	return operations.MCPStdio(operations.WithToken(scope.With(ctx, sc), s.o.Token), s.mcp(ops))
}

// Serve listens on addr until ctx ends, then waits up to 8 seconds for open requests (rpc.Drain).
func (s *Server) Serve(ctx context.Context, addr string) error {
	return rpc.ListenAndServe(ctx, addr, s.Handler())
}

// Queue is the work queue of the database.
func (s *Server) Queue() *jobs.Queue {
	return jobs.Of(s.d.Jobs)
}

// ReadJob is the kind of the jobs that read a file dropped on the workbench. Of core's own jobs (JobHandlers) only
// these need the files, so a process that does not share Blobs leaves them out.
const ReadJob = ingest.JobKind

// Relay keeps the search documents of every scope behind the rows by at most about every, until ctx ends.
func (s *Server) Relay(ctx context.Context, every time.Duration) error {
	return s.d.Search.Relay(ctx, every)
}

// RelayOnce refreshes every scope once. It returns how many documents were rewritten and the longest lag left.
func (s *Server) RelayOnce(ctx context.Context) (int, float64, error) {
	return s.d.Search.RelayOnce(ctx)
}

// Reindex rebuilds every search document of a scope from the rows and says how many there are per kind.
func (s *Server) Reindex(ctx context.Context, sc search.Scope) (map[string]int, error) {
	if err := s.d.Search.Touch(ctx, sc); err != nil {
		return nil, err
	}
	b, err := s.d.Search.For(scope.With(ctx, sc))
	if err != nil {
		return nil, err
	}
	return b.Reindex(ctx, nil)
}

// Scopes lists the scopes the database has served.
func (s *Server) Scopes(ctx context.Context) ([]search.Scope, error) {
	return s.d.Search.Scopes(ctx)
}

// Readable tells whether core reads files of this name's kind.
func Readable(name string) bool {
	return ingest.KindOf(name) != ""
}

// Supported are the file name endings core reads.
func Supported() []string {
	return ingest.Supported()
}

// File is a file handed to core as a source.
type File struct {
	Name     string
	Data     []byte
	By       string
	Modified string
}

// ErrRefused marks a file core does not take: an unknown kind, an empty file or one over the limit.
var ErrRefused = errors.New("file refused")

// The changes of agents, as the operations need them.

// agentChanges lets the operations try and keep changes in the domains.
type agentChanges struct {
	*core.Domains
}

// TryChange runs a change, says what it would touch and takes it back.
func (a agentChanges) TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (any, error) {
	return a.Domains.TryChange(ctx, sc, run)
}

// unnamed tells the operations which id of a refused call is none. The refusal itself says enough when that fails.
func unnamed(d *core.Domains) operations.Names {
	return func(ctx context.Context, sc scope.Scope, args []byte) string {
		why, err := d.Unnamed(scope.With(ctx, sc), args)
		if err != nil {
			slog.WarnContext(ctx, "operations: no hint for a refused call", "err", err)
		}
		return why
	}
}

// What an operator decides, for a host that reads it together with settings of its own.

// Config is core's part of argus.yaml. The zero value is the standard setup without a model. A host can have it as a
// field of its own file, read that with ReadFile and then call Complete.
type Config = config.Config

// SignIn says how people come in, for a host that decides it in code.
type SignIn = config.SignIn

// Secrets are the address of the database and the token of programs, which Complete reads.
type Secrets = config.Secrets

// ReadFile reads a YAML file into v, argus.yaml when name is empty, and puts the path=value pairs of set on top. A
// name that v does not have is an error.
func ReadFile(name string, set []string, v any) error {
	return config.Decode(name, set, v)
}

// Credential reads the file that holds a credential of the host, which the setting of names. No file is no credential.
func Credential(file, of string) (string, error) { return config.Credential(file, of) }

// Moved refuses a variable of an earlier version of the host that is still set, and says which setting took its place.
func Moved(variable, setting string) error { return config.Moved(variable, setting) }

// The demo: sample data to look around in, and what the browser suites run against.

// Demo says what to seed.
type Demo struct {
	// Domain is saas_support, insurance_claims, knowledge or temporal.
	Domain string
	// Backdate learns each call the day after it took place (temporal only).
	Backdate bool
	// NoAlerts leaves out the watches and the calls that raise alerts.
	NoAlerts bool
	// Team makes the invented people of the demo members like any other. Without it they are only names on what they
	// did.
	Team bool
	// Log gets a line per step (nothing).
	Log func(format string, args ...any)
}

// Seed fills the context's scope, the default one when it has none, with the demo. A scope that has documents is
// left as it is.
func (s *Server) Seed(ctx context.Context, d Demo) error {
	if err := s.d.Search.Touch(ctx, scope.Of(ctx)); err != nil {
		return err
	}
	return demo.Seed(ctx, s.d, demo.Options{Domain: d.Domain, Backdate: d.Backdate,
		Alerts: !d.NoAlerts, Team: d.Team, Log: d.Log})
}

// Welcome loads the sample for whoever comes first, by the name of by, beside the empty default namespace. It does so
// once, and only where nobody did anything yet, so call it before Seed. A new workspace gets its sample by itself.
func (s *Server) Welcome(ctx context.Context, by string) error {
	_, err := s.d.Welcome(ctx, scope.Of(ctx).Tenant, by)
	return err
}

// Upgrades of the database from outside a running server: what one would do, and doing it before the processes start.

// Database is how a database compares with this version of core.
type Database = db.State

// ErrNewer is wrapped when a newer argus changed the database in a way that this version cannot work with.
var ErrNewer = db.ErrNewer

// Schemas names every Postgres schema core works in, for whoever grants a role its rights.
func Schemas() []string {
	all := core.Parts()
	out := make([]string, len(all))
	for i, p := range all {
		out[i] = p.Schema
	}
	return out
}

// Look compares a database with this version and changes nothing. The error says why this version cannot use the
// database, and the comparison is there all the same.
func Look(ctx context.Context, url string) (Database, error) {
	return db.Look(ctx, url, core.Parts())
}

// Migrate brings a database up to date in one transaction. The version of the program is noted beside what it changed.
func Migrate(ctx context.Context, url, version string) error {
	return db.Upgrade(ctx, url, version, core.Parts())
}

// The outermost layer: a request id, the argus.http.* metrics and, when asked for, one log line per request. The
// line holds the matched route, never the path, a header, a body or an address.

// RequestID is the header that carries a request's id, taken from the caller when it is well formed.
const RequestID = "X-Request-Id"

// idRe is a request id worth repeating.
var idRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)

// recorder remembers the status of an answer and lets streams through.
type recorder struct {
	http.ResponseWriter
	code int
}

// WriteHeader records the status.
func (r *recorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush sends what is buffered.
func (r *recorder) Flush() {
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController the writer underneath.
func (r *recorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// newID makes a request id.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// observe measures and logs every request of next.
func observe(next http.Handler, accessLog bool) http.Handler {
	var inFlight atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestID)
		if !idRe.MatchString(id) {
			id = newID()
		}
		w.Header().Set(RequestID, id)
		ctx, route := rpc.WithRoute(r.Context())
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		start := time.Now()
		telemetry.Gauge("argus.http.in_flight", float64(inFlight.Add(1)), nil)
		defer func() {
			telemetry.Gauge("argus.http.in_flight", float64(inFlight.Add(-1)), nil)
			finish(ctx, r.Method, routeName(*route), id, outcome(r.Context(), rec.code), start, accessLog)
		}()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// hardened tells browsers what no page of Argus needs: to guess the type of an answer, to be shown inside a page of
// another site, to load a plug-in, or to have its links start elsewhere. A handler that is stricter says so itself.
func hardened(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", rest.PagePolicy)
		next.ServeHTTP(w, r)
	})
}

// traced hands every request but the probes to a sink that traces requests. An operation of an agent is a request too.
func traced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if probes[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		ctx, end := telemetry.Request(r)
		ctx, route := rpc.WithRoute(ctx)
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		defer func() { end(methodName(r.Method), routeName(*route), outcome(r.Context(), rec.code)) }()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// routeName is the pattern without its method, or unmatched.
func routeName(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		pattern = path
	}
	if pattern == "" {
		return "unmatched"
	}
	return pattern
}

// clientClosed is the status of a request whose caller left before the answer, the number nginx and Connect use for it.
const clientClosed = 499

// outcome is the status to report: a caller who hangs up makes the work under way fail, which is no fault of the
// server and must not count as one.
func outcome(ctx context.Context, code int) int {
	if code >= http.StatusInternalServerError && errors.Is(ctx.Err(), context.Canceled) {
		return clientClosed
	}
	return code
}

// SetRoute names the route a handler of Options.Wrap answers itself, for the request log and the metrics.
func SetRoute(ctx context.Context, route string) {
	rpc.SetRoute(ctx, route)
}

// Route is the route that answered the request of a context Options.Wrap saw, once it was answered.
func Route(ctx context.Context) string {
	return routeName(rpc.RouteOf(ctx))
}

// methodName is a request's method for a metric: a caller may send any word, so one HTTP does not define is "other".
func methodName(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	}
	return "other"
}

// probes are the routes that machines ask every few seconds. In the log only one that failed is news.
var probes = map[string]bool{"/healthz": true, "/readyz": true, "/health": true}

// finish reports one answered request.
func finish(ctx context.Context, method, route, id string, code int, start time.Time, accessLog bool) {
	method = methodName(method)
	tags := map[string]string{"route": route, "method": method, "status_class": strconv.Itoa(code/100) + "xx"}
	telemetry.Count("argus.http.requests", 1, tags)
	telemetry.Timed(ctx, "argus.http.latency", start, tags)
	if accessLog && (!probes[route] || code >= http.StatusBadRequest) {
		slog.InfoContext(ctx, "request", "request_id", id, "method", method, "route", route, "status", code,
			"duration_ms", float64(time.Since(start).Microseconds())/1000)
	}
}

// The streams: queues such as a topic of Kafka whose messages come in as entries.

// Listen takes in the messages of the streams of Config and Options until ctx ends. An error says that one of them can
// never work. A queue that does not answer is tried again. Work calls it, so only a process with a worker of its own
// does too. Several processes may listen, they share the messages.
func (s *Server) Listen(ctx context.Context) error {
	subs := append([]stream.Subscription{}, s.o.Streams...)
	for _, c := range s.o.Config.Streams {
		sub, err := subscription(c)
		if err != nil {
			return err
		}
		subs = append(subs, sub)
	}
	all := make([]*core.Listener, len(subs))
	for i, sub := range subs {
		var err error
		if all[i], err = core.NewListener(s.d, sub); err != nil {
			return err
		}
	}
	var wg sync.WaitGroup
	for _, l := range all {
		wg.Go(func() { l.Run(ctx) })
	}
	wg.Wait()
	return nil
}

// subscription is a stream of the operator's.
func subscription(c config.Stream) (stream.Subscription, error) {
	t, err := kafka.New(kafka.Options{Name: c.Name, Brokers: c.Brokers, Topic: c.Topic, Group: c.Group, TLS: c.TLS,
		SASL: c.SASL, User: c.User, Password: c.Password})
	return stream.Subscription{Source: t, Map: c.Map,
		Scope: scope.Scope{Tenant: c.Tenant, Namespace: c.Namespace}}, err
}

// The work beside serving: reading files, with or without the queue, and saying whether the process is ready.

// Work runs core's own jobs and listens to the streams until ctx ends.
func (s *Server) Work(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	heard := make(chan error, 1)
	go func() {
		err := s.Listen(ctx)
		if err != nil {
			stop()
		}
		heard <- err
	}()
	err := s.d.Worker(ctx)
	stop()
	return errors.Join(err, <-heard)
}

// JobHandlers are the handlers of core's own jobs by kind, for a process with a worker of its own: reading a file
// dropped on the workbench into the document store, learning facts from a document, copying a namespace, asking a
// question of an answer test, and running a rule.
func (s *Server) JobHandlers() map[string]jobs.Handler {
	return s.d.JobHandlers()
}

// ResumeRules goes on with rules that a process left when it stopped. A process with a worker of its own calls it once
// when it starts. Work does so itself.
func (s *Server) ResumeRules(ctx context.Context) error {
	return s.d.ResumeRules(ctx)
}

// FollowGrants tells Options.Follower about the changes of grants until ctx ends. More than one process may do so.
func (s *Server) FollowGrants(ctx context.Context) {
	if s.o.Follower != nil {
		s.followed().Run(ctx)
	}
}

// followed sends the changes of grants to the host's copy.
func (s *Server) followed() people.Relay {
	return people.Relay{DB: s.d.Access.DB, To: s.o.Follower}
}

// ReadFile stores a file as a source of a scope, extracts from it and returns the upload as the workbench shows it
// (id, status, doc_id, facts, entities, error). A file that could be stored but not read is an upload whose status
// is failed, not an error.
func (s *Server) ReadFile(ctx context.Context, sc search.Scope, f File) (map[string]any, error) {
	ctx = scope.With(ctx, sc)
	if err := s.d.Search.Touch(ctx, sc); err != nil {
		return nil, err
	}
	in, err := s.d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	v, err := in.Read(core.LearnHere(ctx), ingest.Drop{Name: f.Name, Data: f.Data, By: f.By, Modified: f.Modified})
	if fault.KindOf(err) != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	if err != nil {
		return nil, err
	}
	view, err := s.d.LearnUpload(ctx, v)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(view)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, json.Unmarshal(b, &out)
}

// Gauges reports what the knowledge base holds, over every scope, as the argus.kb gauges. A process that serves can
// hand it to telemetry.AddGaugeSource. One process per database is enough.
func (s *Server) Gauges(ctx context.Context) error {
	if s.o.Follower != nil {
		if err := s.followed().Gauges(ctx); err != nil {
			return err
		}
	}
	return s.d.Gauges(ctx)
}

// Status says what stores the documents of the context's scope, how many there are and how far behind they are.
func (s *Server) Status(ctx context.Context) (map[string]any, error) {
	b, err := s.d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return b.Status(ctx)
}

// ready answers GET /readyz: 200 once Postgres answers, in tables that this version can work with, and the default
// scope's search documents are built.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	SetRoute(r.Context(), "/readyz")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var st map[string]any
	err := s.d.Fits(ctx)
	if err == nil {
		st, err = s.Status(scope.With(ctx, scope.Default))
	}
	code, out := http.StatusOK, map[string]any{"version": s.o.Version}
	if err != nil {
		code = http.StatusServiceUnavailable
		out["error"] = "the store or the search index does not answer"
		if errors.Is(err, ErrNewer) {
			out["error"] = err.Error()
		}
	} else {
		out["store"], out["search"], out["search_lag_s"] = st["store"], st["engine"], st["lag_seconds"]
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(out)
}
