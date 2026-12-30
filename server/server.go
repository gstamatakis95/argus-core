// Package server is Argus as a library: it opens every domain over one Postgres database and serves them as one
// HTTP handler (gRPC, gRPC-Web, Connect JSON, the REST API, the workbench and MCP), with the work that goes on
// beside it. cmd/argus is this package with core's defaults. A platform embeds it and plugs in where search
// documents and files live (ports/search, ports/blob), model providers (ports/llmgateway) and what it sends to its
// telemetry (ports/telemetry). Everything else is core's.
package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/guard"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/signin"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/guides"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	argusmcp "github.com/gstamatakis95/argus-knowledge-base/internal/mcp"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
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
	// Index holds the search documents (the engine Config.SearchURL names, or the memory of the process).
	Index search.Index
	// Documents is the store that facts are read from (core's own, where files dropped on the workbench go).
	Documents documents.Store
	// Secrets keeps the secrets of the places rules reach (sealed in the database with Config.SecretsKey).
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
type Guides = guides.Set

// Server is core, open and ready to serve.
type Server struct {
	d   *core.Domains
	o   Options
	api *rest.API
	who *guard.Guard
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
	return signin.Dial(ctx, own, addresses)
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
	d.Access.Cfg = service.Config{BootstrapOwners: who.Owners, Creators: who.Creators, TrustEmail: who.TrustEmail}
	if o.Engine != nil {
		d.Access.Engine = o.Engine
	}
	if o.Follower != nil {
		d.Access.DB.Follow()
	}
	gate := &guard.Guard{Access: d.Access}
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
	h, err := guides.New(sets)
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
	return service.HasSession(h) || h.Get("Authorization") != ""
}

// Handler serves everything.
func (s *Server) Handler() http.Handler {
	ops := s.operations()
	h := s.routes(ops)
	if s.o.Wrap != nil {
		h = s.o.Wrap(h)
	}
	h = traced(h)
	ops.Serve = h
	return observe(hardened(operations.Arriving(h)), s.o.AccessLog)
}

// routes serves everything without what a host puts around it. One guard answers for all of it.
func (s *Server) routes(ops *operations.Set) http.Handler {
	srv := rpc.NewServer(s.who)
	srv.Authorize(s.who)
	srv.Interceptor.Entered = func(ctx context.Context, procedure string) (context.Context, error) {
		return s.d.Enter(ctx, operations.OnlyReads(strings.TrimPrefix(procedure, "/")))
	}
	srv.Mount(s.d.Mounts()...)
	srv.Mux.Handle("/", s.api)
	tools := http.MaxBytesHandler(operations.Checked(argusmcp.Handler(s.mcp(ops))), maxTool)
	guarded := s.api.Guarded(access.WorkspaceRead, tools)
	srv.Mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		rpc.SetRoute(r.Context(), "/mcp")
		guarded.ServeHTTP(w, r)
	})
	srv.Mux.HandleFunc("GET /readyz", s.ready)
	pages := signin.Pages{Access: s.d.Access, Public: s.o.Config.SignIn.PublicURL, Lasts: sessionFor}
	pages.Register(srv.Mux)
	return signin.Protect(s.who.Wrap(srv.Mux), s.o.Config.SignIn.PublicURL)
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
	return argusmcp.New(s.o.Version, append(ops.Tools(), s.d.Tools()...),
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
	return argusmcp.Stdio(operations.WithToken(scope.With(ctx, sc), s.o.Token), s.mcp(ops))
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
	return parse.KindOf(name) != ""
}

// Supported are the file name endings core reads.
func Supported() []string {
	return parse.Supported()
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
