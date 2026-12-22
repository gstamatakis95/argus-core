// Tests of core as a library, from outside its package: what a platform plugs in is used, scopes stay apart, a
// shared index is followed by several processes, and an agent can call the tools over MCP.

package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	core "github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/ports/scope"
	"github.com/gstamatakis95/argus-core/ports/search"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
	"github.com/gstamatakis95/argus-core/server"
)

// page is a small file the rules can read.
const page = "# Acme Corp\n\n| Customer | Plan | Seats |\n| --- | --- | --- |\n| Acme Corp | Enterprise | 40 |\n" +
	"| Globex | Starter | 12 |\n| Initech | Enterprise | 25 |\n"

// shared is an index two processes use: core's own with a state kept beside it, counting full rebuilds.
type shared struct {
	*core.Local
	mu       sync.Mutex
	states   map[search.Scope]search.State
	replaced int
}

// newShared makes an empty shared index.
func newShared() *shared {
	return &shared{Local: core.NewLocal(), states: map[search.Scope]search.State{}}
}

// Name is shared.
func (s *shared) Name() string { return "shared" }

// Replace counts and passes on.
func (s *shared) Replace(ctx context.Context, sc search.Scope, kind string, docs []search.Doc) error {
	s.mu.Lock()
	s.replaced++
	s.mu.Unlock()
	return s.Local.Replace(ctx, sc, kind, docs)
}

// State reads a scope's state.
func (s *shared) State(_ context.Context, sc search.Scope) (search.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[sc]
	return st, ok, nil
}

// Keep writes a scope's state.
func (s *shared) Keep(_ context.Context, sc search.Scope, st search.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[sc] = st
	return nil
}

// tenantOf reads the scope from the headers a platform's edge would set.
func tenantOf(r *http.Request) (search.Scope, error) {
	return scope.New(r.Header.Get("x-tenant"), r.Header.Get("x-ns"))
}

// open opens a server on a database.
func open(t *testing.T, url string, o server.Options) *server.Server {
	t.Helper()
	o.DatabaseURL = url
	s, err := server.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// get answers a path in a tenant as JSON.
func get(t *testing.T, base, path, tenant string) (int, map[string]any, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	req.Header.Set("x-tenant", tenant)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out, resp.Header
}

// results counts the results of a search answer.
func results(m map[string]any) int {
	l, _ := m["results"].([]any)
	return len(l)
}

// twoProcesses opens a worker and an API over one database and one shared index; the worker has read a file for the
// tenant acme and the relay has passed it on.
func twoProcesses(t *testing.T) (*server.Server, string, *shared) {
	t.Helper()
	t.Setenv("ARGUS_BLOB_DIR", t.TempDir())
	ctx, url, ix := context.Background(), dbtest.Database(t), newShared()
	worker, api := open(t, url, server.Options{Index: ix}), open(t, url, server.Options{Index: ix, Scope: tenantOf})
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)
	acme, _ := scope.New("acme", "")
	v, err := worker.ReadFile(ctx, acme, server.File{Name: "plans.md", Data: []byte(page), By: "ada"})
	if err != nil || v["status"] != "done" || v["doc_id"] == nil {
		t.Fatalf("upload %v %v", v, err)
	}
	n, lag, err := worker.RelayOnce(ctx)
	if err != nil || n == 0 || lag != 0 {
		t.Fatalf("the relay wrote %d documents, lag %v (%v)", n, lag, err)
	}
	return worker, ts.URL, ix
}

// TestSharedIndexIsTakenOver finds in one process what another indexed, without building the index again.
func TestSharedIndexIsTakenOver(t *testing.T) {
	_, url, ix := twoProcesses(t)
	before := ix.replaced
	code, found, _ := get(t, url, "/search?q=globex", "acme")
	if code != http.StatusOK || results(found) == 0 {
		t.Fatalf("acme finds nothing: %d %v", code, found)
	}
	if ix.replaced != before {
		t.Errorf("a new process rebuilt a current index (%d replacements)", ix.replaced-before)
	}
}

// TestTenantsStayApart checks that a second tenant finds nothing of the first, and which scopes a relay follows.
func TestTenantsStayApart(t *testing.T) {
	worker, url, _ := twoProcesses(t)
	if _, other, _ := get(t, url, "/search?q=globex", "umbrella"); results(other) != 0 {
		t.Fatalf("another tenant sees acme's documents: %v", other)
	}
	if ss, err := worker.Scopes(context.Background()); err != nil || len(ss) != 3 {
		t.Fatalf("scopes %v (%v), want default, acme and umbrella", ss, err)
	}
	if code, _, _ := get(t, url, "/search?q=x", "Not A Tenant"); code != http.StatusBadRequest {
		t.Errorf("a bad tenant name gave %d", code)
	}
}

// TestGaugesCoverEveryScope counts a file read for a tenant that is not the default one.
func TestGaugesCoverEveryScope(t *testing.T) {
	worker, _, _ := twoProcesses(t)
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	if err := worker.Gauges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := mem.Total("argus.kb.documents", nil); n != 1 {
		t.Errorf("%v documents, want 1", n)
	}
}

// TestRefusedFile tells a file core does not read from a failure.
func TestRefusedFile(t *testing.T) {
	t.Setenv("ARGUS_BLOB_DIR", t.TempDir())
	s := open(t, dbtest.Database(t), server.Options{})
	_, err := s.ReadFile(context.Background(), scope.Default, server.File{Name: "a.exe", Data: []byte("MZ")})
	if !errors.Is(err, server.ErrRefused) {
		t.Fatalf("got %v", err)
	}
	if !server.Readable("a.PDF") || server.Readable("a.exe") || len(server.Supported()) == 0 {
		t.Error("the kinds of files core reads are wrong")
	}
}

// TestProbesWrapAndMCP checks readiness, the request id, the platform's wrapper around every route and an agent's
// session over HTTP.
func TestProbesWrapAndMCP(t *testing.T) {
	ctx := context.Background()
	var wrapped int
	var route string
	s := open(t, dbtest.Database(t), server.Options{Version: "1.2.3", AccessLog: true, Scope: tenantOf,
		Wrap: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wrapped++
				next.ServeHTTP(w, r)
				route = server.Route(r.Context())
			})
		}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	code, ready, h := get(t, ts.URL, "/readyz", "")
	if code != http.StatusOK || ready["search"] != "in-process" || ready["version"] != "1.2.3" || wrapped != 1 ||
		len(h.Get(server.RequestID)) != 32 {
		t.Fatalf("ready %d %v, wrapped %d, headers %v", code, ready, wrapped, h)
	}
	if route != "/readyz" {
		t.Errorf("the wrapper saw the route %q", route)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkTools(t, tools.Tools)
	res, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "ask_graph", Arguments: map[string]any{
		"question": "Who uses Summit?"}})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"citations"`) {
		t.Fatalf("answer %+v (%v)", res, err)
	}
	res, err = c.CallTool(ctx, &mcp.CallToolParams{Name: "fact_history", Arguments: map[string]any{"fact_id": "no"}})
	if err != nil || !res.IsError {
		t.Fatalf("a fact that does not exist: %+v (%v)", res, err)
	}
}

// checkTools checks how many tools an agent sees and which of them say that they do more than read.
func checkTools(t *testing.T, tools []*mcp.Tool) {
	t.Helper()
	var out []string
	for _, tl := range tools {
		if !tl.Annotations.ReadOnlyHint {
			out = append(out, tl.Name)
		}
	}
	slices.Sort(out)
	if len(tools) != 25 || !slices.Equal(out, []string{"report_wrong_answer", "suggest_fact"}) {
		t.Errorf("%d tools, and these write: %v", len(tools), out)
	}
}
