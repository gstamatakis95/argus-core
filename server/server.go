// Package server is Argus core as a library: it opens every domain over one Postgres database and serves them as one
// HTTP handler (gRPC, gRPC-Web, Connect JSON, the REST API, the workbench and MCP), with the work that goes on
// beside it. cmd/argus is this package with core's defaults. A platform embeds it and plugs in where search
// documents and files live (ports/search, ports/blob), who may call (ports/access) and what it sends to its
// telemetry (ports/telemetry). Everything else is core's.
package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/guides"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	argusmcp "github.com/gstamatakis95/argus-core/internal/mcp"
	"github.com/gstamatakis95/argus-core/internal/rest"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/blob"
	"github.com/gstamatakis95/argus-core/ports/documents"
	"github.com/gstamatakis95/argus-core/ports/jobs"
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
	// SettingsTTL is how long a namespace's settings are cached (5 seconds).
	SettingsTTL time.Duration
	// Index holds the search documents (the memory of the process).
	Index search.Index
	// Documents is the store that facts are read from (core's own, where files dropped on the workbench go).
	Documents documents.Store
	// Secrets keeps the secrets of the places rules reach (sealed in the database with ARGUS_SECRETS_KEY).
	Secrets secrets.Store
	// Reranker is what the reranker "service" asks to put search results in order (the one at ARGUS_RERANK_URL).
	Reranker rerank.Reranker
	// Blobs holds dropped files until they are read (ARGUS_BLOB_DIR).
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
	d, err := core.Open(ctx, core.Options{URL: o.DatabaseURL, SettingsTTL: o.SettingsTTL, Blobs: o.Blobs,
		Documents: o.Documents, Index: o.Index, Secrets: o.Secrets, Reranker: o.Reranker})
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
	api := rest.New(d, rest.Options{Static: o.Static, Version: o.Version, Token: o.Token, Scope: o.Scope,
		Auth: o.Authenticator, Authz: o.Authorizer, Guides: guidesOf(o.Guides)})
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
	srv := rpc.NewServer(s.o.Authenticator)
	if s.o.Authorizer != nil {
		srv.Authorize(s.o.Authorizer)
	}
	srv.Mount(s.d.Mounts()...)
	srv.Mux.Handle("/", s.api)
	tools := argusmcp.Handler(s.mcp())
	if s.o.Authenticator == nil {
		tools = s.api.GuardTools(tools)
	}
	srv.Mux.Handle("/mcp", s.scoped("/mcp", http.MaxBytesHandler(tools, maxTool)))
	srv.Mux.HandleFunc("GET /readyz", s.ready)
	var h http.Handler = srv.Mux
	if s.o.Authenticator == nil {
		h = s.api.GuardRPC(h)
	}
	if s.o.Wrap != nil {
		h = s.o.Wrap(h)
	}
	return observe(h, s.o.AccessLog)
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

// mcp makes the MCP server of the agent tools.
func (s *Server) mcp() *mcp.Server {
	return argusmcp.New(s.o.Version, s.d.Tools(), s.d.Tool)
}

// Stdio serves MCP on standard input and output, in one scope, for an agent on the same machine.
func (s *Server) Stdio(ctx context.Context, sc search.Scope) error {
	return argusmcp.Stdio(scope.With(ctx, sc), s.mcp())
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
