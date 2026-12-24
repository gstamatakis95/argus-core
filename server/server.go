// Package server is Argus core as a library: it opens every domain over one Postgres database and serves them as one
// HTTP handler (gRPC, gRPC-Web, Connect JSON, the REST API, the workbench and MCP), with the work that goes on
// beside it. cmd/argus is this package with core's defaults. A platform embeds it and plugs in where search
// documents and files live (ports/search, ports/blob), who may call (ports/access) and what it sends to its
// telemetry (ports/telemetry). Everything else is core's.
package server

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/guides"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	argusmcp "github.com/gstamatakis95/argus-core/internal/mcp"
	"github.com/gstamatakis95/argus-core/internal/operations"
	"github.com/gstamatakis95/argus-core/internal/rest"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/blob"
	"github.com/gstamatakis95/argus-core/ports/documents"
	"github.com/gstamatakis95/argus-core/ports/jobs"
	ports "github.com/gstamatakis95/argus-core/ports/operations"
	"github.com/gstamatakis95/argus-core/ports/rerank"
	"github.com/gstamatakis95/argus-core/ports/search"
	"github.com/gstamatakis95/argus-core/ports/secrets"
	"github.com/gstamatakis95/argus-core/workbench"
)

// Options are the choices of one process. The zero value of each is core's default.
type Options struct {
	// DatabaseURL is the Postgres database every domain has a schema in (required).
	DatabaseURL string
	// Version is reported by /health, /readyz and MCP.
	Version string
	// Config is what the operator decided (the standard setup without a model).
	Config Config
	// SettingsTTL is how long a namespace's settings are cached (5 seconds).
	SettingsTTL time.Duration
	// Index holds the search documents (the memory of the process).
	Index search.Index
	// Documents is the store that facts are read from (core's own, where files dropped on the workbench go).
	Documents documents.Store
	// Secrets keeps the secrets of the places rules reach (sealed in the database with Config.SecretsKey).
	Secrets secrets.Store
	// Reranker is what the reranker "service" asks to put search results in order (the one of Config).
	Reranker rerank.Reranker
	// Blobs holds dropped files until they are read (the folder of Config).
	Blobs blob.Store
	// Static is the workbench (the copy built into the binary).
	Static fs.FS
	// Guides are the docs folders shown at /docs, each with its menu in site.json (none: /docs leads to GitHub). The
	// first is core's own, docs.Files.
	Guides []Guides
	// Token, when set, is the bearer token the routes under /ui need, and the RPCs and /mcp too when Authenticator is
	// nil. A host with an Authenticator checks /mcp itself, in Wrap.
	Token string
	// Scope names the tenant and namespace of a REST or MCP request (LabScope).
	Scope func(r *http.Request) (search.Scope, error)
	// Authenticator says who makes an RPC, or a REST request for alerts, watches or notifications (the local user). A
	// person reaches only those of the member whose name is their Subject.
	Authenticator access.Authenticator
	// Authorizer says whether an RPC is allowed (always).
	Authorizer access.Authorizer
	// Wrap goes around every route, inside the request log and metrics (nothing).
	Wrap func(http.Handler) http.Handler
	// Operations are what agents can do over MCP with the host's own routes and services, besides core's own.
	Operations []*ports.Catalogue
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
}

// Open opens every domain, applying pending migrations.
func Open(ctx context.Context, o Options) (*Server, error) {
	d, err := core.Open(ctx, core.Options{URL: o.DatabaseURL, Config: o.Config, SettingsTTL: o.SettingsTTL,
		Blobs: o.Blobs, Documents: o.Documents, Index: o.Index, Secrets: o.Secrets, Reranker: o.Reranker})
	if err != nil {
		return nil, err
	}
	return Of(d, o), nil
}

// Of serves domains that are open already.
func Of(d *core.Domains, o Options) *Server {
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Scope == nil {
		o.Scope = LabScope
	}
	if o.Static == nil {
		o.Static = workbench.App()
	}
	api := apiOf(d, o)
	d.Views = api.Tools()
	d.Access.Operator = operator(o)
	return &Server{d: d, o: o, api: api}
}

// operator tells which calls come from whoever runs the program: all of them on a laptop where nobody signs in, and
// those with the API token where one is set. A host that says who calls has no operator.
func operator(o Options) func(http.Header) bool {
	switch {
	case o.Authenticator != nil:
		return nil
	case o.Token != "":
		return func(h http.Header) bool {
			return subtle.ConstantTimeCompare([]byte(h.Get("Authorization")), []byte("Bearer "+o.Token)) == 1
		}
	}
	return func(http.Header) bool { return rest.OpenMode() }
}

// apiOf makes the REST API of some options.
func apiOf(d *core.Domains, o Options) *rest.API {
	return rest.New(d, rest.Options{Static: o.Static, Version: o.Version, Token: o.Token, Scope: o.Scope,
		RUM: o.Config.RUM, Auth: o.Authenticator, Authz: o.Authorizer, Guides: guidesOf(o.Guides)})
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

// LabScope is core's rule for a request's scope: the default tenant and the namespace the browser chose (the
// x-argus-namespace header, the argus_ns cookie or ?ns=).
func LabScope(r *http.Request) (search.Scope, error) {
	return rest.LabScope(r)
}

// Handler serves everything.
func (s *Server) Handler() http.Handler {
	ops := s.operations()
	h := s.routes(s.api, ops)
	if s.o.Wrap != nil {
		h = s.o.Wrap(h)
	}
	ops.Serve = h
	return observe(operations.Arriving(h), s.o.AccessLog)
}

// routes serves everything without what a host puts around it.
func (s *Server) routes(api *rest.API, ops *operations.Set) http.Handler {
	srv := rpc.NewServer(s.o.Authenticator)
	if s.o.Authorizer != nil {
		srv.Authorize(s.o.Authorizer)
	}
	srv.Mount(s.d.Mounts()...)
	srv.Mux.Handle("/", api)
	tools := operations.Checked(argusmcp.Handler(s.mcp(ops)))
	if s.o.Authenticator == nil {
		tools = api.GuardTools(tools)
	} else {
		tools = s.authenticated(tools)
	}
	srv.Mux.Handle("/mcp", s.scoped("/mcp", http.MaxBytesHandler(tools, maxTool)))
	srv.Mux.HandleFunc("GET /readyz", s.ready)
	if s.o.Authenticator == nil {
		return api.GuardRPC(srv.Mux)
	}
	return srv.Mux
}

// maxTool is the most a request to the agent tools may send, 4 MB.
const maxTool = 4 << 20

// scoped binds a request's scope to its context for a handler outside the REST API.
func (s *Server) scoped(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.SetRoute(r.Context(), route)
		sc, err := s.o.Scope(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r.WithContext(scope.With(r.Context(), sc)))
	})
}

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
			if why, err := s.refused(ctx, name); why != "" || err != nil {
				return map[string]any{"error": why, "status": http.StatusForbidden}, err
			}
			return s.d.Tool(core.WithAgent(ctx, operations.CallerName(ctx)), name, args)
		}, ops.Operation)
}

// authenticated tells the agent tools who calls, by the host's Authenticator.
func (s *Server) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.o.Authenticator.Authenticate(r.Context(), r.Header)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(access.WithPrincipal(r.Context(), p)))
	})
}

// refused says why the caller may not run an agent tool, empty when they may. The host is asked what it is asked for
// the same tools over AskService. An operation is checked as the request it becomes.
func (s *Server) refused(ctx context.Context, name string) (string, error) {
	p, known := access.PrincipalOf(ctx)
	if !known || s.o.Authorizer == nil {
		return "", nil
	}
	need := access.AskQuery
	if slices.ContainsFunc(s.d.Tools(), func(t tool.Tool) bool { return t.Name == name && t.Writes }) {
		need = access.FactsSuggest
	}
	sc := scope.Of(ctx)
	ok, why, err := s.o.Authorizer.Check(ctx, p, need, access.Resource{Tenant: sc.Tenant, Namespace: sc.Namespace})
	if err != nil || ok {
		return "", err
	}
	return cmp.Or(why, "you need "+need+" here"), nil
}

// Stdio serves MCP on standard input and output, in one scope, for an agent on the same machine. Its operations go
// around what a host puts in front of requests from the network, and carry the API token when there is one.
func (s *Server) Stdio(ctx context.Context, sc search.Scope) error {
	o := s.o
	o.Scope = func(r *http.Request) (search.Scope, error) {
		named, err := rest.LabScope(r)
		if err != nil {
			return named, err
		}
		return scope.New(sc.Tenant, named.Namespace)
	}
	ops := s.operations()
	ops.Serve = s.routes(apiOf(s.d, o), ops)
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
