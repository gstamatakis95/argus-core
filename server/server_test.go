// Tests of core as a library, from outside its package: what a platform plugs in is used, scopes stay apart, a
// shared index is followed by several processes, and an agent can call the tools over MCP.

package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	domain "github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search/opensearch"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// page is a small file the rules can read.
const page = "# Acme Corp\n\n| Customer | Plan | Seats |\n| --- | --- | --- |\n| Acme Corp | Enterprise | 40 |\n" +
	"| Globex | Starter | 12 |\n| Initech | Enterprise | 25 |\n"

// shared is an index two processes use: core's own with a state kept beside it, counting full rebuilds.
type shared struct {
	*index.Local
	mu       sync.Mutex
	states   map[string]search.State
	replaced int
}

// newShared makes an empty shared index.
func newShared() *shared {
	return &shared{Local: index.NewLocal(), states: map[string]search.State{}}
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
func (s *shared) State(_ context.Context, sc search.Scope, layer string) (search.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[sc.Key()+layer]
	return st, ok, nil
}

// Keep writes a scope's state.
func (s *shared) Keep(_ context.Context, sc search.Scope, layer string, st search.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[sc.Key()+layer] = st
	return nil
}

// open opens a server on a database.
func open(t *testing.T, url string, o server.Options) *server.Server {
	t.Helper()
	o.DatabaseURL, o.Config.Files = url, t.TempDir()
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
	if tenant != "" {
		req.Header.Set("Argus-Tenant", tenant)
	}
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

// twoProcesses opens a worker and an API over one database and one shared index. The worker has read a file for the
// tenant acme and the relay has passed it on.
func twoProcesses(t *testing.T) (*server.Server, string, *shared) {
	t.Helper()
	ctx, url, ix := context.Background(), dbtest.Database(t), newShared()
	worker, api := open(t, url, server.Options{Index: ix}), open(t, url, server.Options{Index: ix})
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

// TestDatabasesShareOneOpenSearch opens two databases on one OpenSearch. Each finds what it holds and nothing of the
// other, and a new process on the same database goes on with the same documents.
func TestDatabasesShareOneOpenSearch(t *testing.T) {
	engine := os.Getenv("ARGUS_TEST_OS_URL")
	if engine == "" {
		t.Skip("ARGUS_TEST_OS_URL is not set")
	}
	o := server.Options{Config: server.Config{SearchURL: engine}}
	first, second := dbtest.Database(t), dbtest.Database(t)
	finds := func(url string) int {
		t.Helper()
		ts := httptest.NewServer(open(t, url, o).Handler())
		defer ts.Close()
		_, ready, _ := get(t, ts.URL, "/readyz", "")
		code, found, _ := get(t, ts.URL, "/search?q=globex", "")
		if code != http.StatusOK || ready["search"] != "opensearch" {
			t.Fatalf("search gave %d %v, ready %v", code, found, ready)
		}
		return results(found)
	}
	v, err := open(t, first, o).ReadFile(t.Context(), scope.Default, server.File{Name: "plans.md", Data: []byte(page)})
	if err != nil || v["status"] != "done" {
		t.Fatalf("upload %v %v", v, err)
	}
	if finds(first) == 0 {
		t.Error("a second process on the database finds nothing")
	}
	if n := finds(second); n != 0 {
		t.Errorf("another database finds %d documents that are not its own", n)
	}
	dropIndexes(t, engine, first)
	dropIndexes(t, engine, second)
}

// dropIndexes deletes the indexes of a database.
func dropIndexes(t *testing.T, engine, url string) {
	t.Helper()
	d, err := db.Open(t.Context(), url, domain.DBSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	name, err := domain.NameOf(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	x, err := opensearch.Open(engine, opensearch.Options{Prefix: name})
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Drop(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestSearchThatDoesNotAnswer names what is missing at the start.
func TestSearchThatDoesNotAnswer(t *testing.T) {
	_, err := server.Open(t.Context(), server.Options{DatabaseURL: dbtest.Database(t),
		Config: server.Config{SearchURL: "opensearch+http://127.0.0.1:1"}})
	if err == nil || !strings.Contains(err.Error(), "search_url") {
		t.Fatalf("got %v", err)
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
	s := open(t, dbtest.Database(t), server.Options{Version: "1.2.3", AccessLog: true,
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
	if len(tools) != 29 ||
		!slices.Equal(out, []string{"add_facts", "change_operation", "report_wrong_answer", "suggest_fact"}) {
		t.Errorf("%d tools, and these write: %v", len(tools), out)
	}
}

// listed is a document on the workbench.
type listed struct {
	Title    string
	Facts    int
	Entities int
}

// TestFactsAreReadFromAnotherDocumentStore gives core a document store that is not its own. The knowledge layer finds
// its documents, proposes an ontology and reads facts from them, and they show on the workbench.
func TestFactsAreReadFromAnotherDocumentStore(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	docs, ns := documents.NewMemory(), fmt.Sprintf("elsewhere-%d", time.Now().UnixNano())
	for _, name := range []string{"one", "two", "three"} {
		raw, err := parse.Bytes(ctx, name+".md", []byte(page), name)
		if err != nil {
			t.Fatal(err)
		}
		in := documents.Input{SourceRef: name, SourceType: raw.SourceType, Title: raw.Title, Body: raw.Body,
			Meta: map[string]any{"upload": map[string]any{"name": name}}}
		for _, x := range raw.Segments {
			in.Segments = append(in.Segments, documents.Segment{Start: x.Start, End: x.End, Kind: x.Kind,
				Speaker: x.Speaker, Role: x.Role, Heading: x.Heading})
		}
		docs.Put(scope.Scope{Tenant: scope.Default.Tenant, Namespace: ns}, in)
	}
	s, err := server.Open(ctx, server.Options{DatabaseURL: dbtest.URL(t), Documents: docs})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.Handler()
	get := func() []listed {
		r := httptest.NewRequest(http.MethodGet, "/ui/documents", nil)
		r.Header.Set("x-argus-namespace", ns)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var got struct{ Items []listed }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, w.Body)
		}
		return got.Items
	}
	if got := get(); len(got) != 3 || got[0].Entities != 0 {
		t.Fatalf("before anything was read: %+v", got)
	}
	worked := make(chan struct{})
	defer func() {
		stop()
		<-worked
	}()
	go func() {
		defer close(worked)
		_ = s.Work(ctx)
	}()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got := get(); got[0].Entities > 0 && got[0].Facts > 0 {
			return
		}
	}
	t.Fatalf("nothing was read: %+v", get())
}

// TestUnknownMethodsShareOneTag checks that a caller cannot make new series by inventing methods.
func TestUnknownMethodsShareOneTag(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{}).Handler())
	defer ts.Close()
	for _, method := range []string{"XAAAA1", "XAAAA2", http.MethodGet} {
		req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	other := mem.Total("argus.http.requests", map[string]string{"method": "other"})
	if get := mem.Total("argus.http.requests", map[string]string{"method": "GET"}); other != 2 || get != 1 {
		t.Errorf("%v other and %v GET requests", other, get)
	}
}

// TestCallerWhoLeavesIsNoServerError checks that a request its caller gives up counts as 4xx, and that a failure with
// the caller still there counts as 5xx.
func TestCallerWhoLeavesIsNoServerError(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	started := make(chan struct{})
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/slow":
				close(started)
				<-r.Context().Done()
				w.WriteHeader(http.StatusInternalServerError)
			case "/broken":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	ts := httptest.NewServer(open(t, dbtest.Database(t), server.Options{Wrap: wrap}).Handler())
	ctx, leave := context.WithCancel(context.Background())
	go func() {
		<-started
		leave()
	}()
	for path, ctx := range map[string]context.Context{"/slow": ctx, "/broken": context.Background()} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := http.DefaultClient.Do(req); err == nil {
			_ = res.Body.Close()
		} else if path == "/broken" {
			t.Fatal(err)
		}
	}
	ts.Close()
	left := mem.Total("argus.http.requests", map[string]string{"status_class": "4xx"})
	if broken := mem.Total("argus.http.requests", map[string]string{"status_class": "5xx"}); left != 1 || broken != 1 {
		t.Errorf("%v requests given up and %v broken, want 1 of each", left, broken)
	}
}

// TestBrowsersAreToldWhatNoPageNeeds reads the headers of the workbench, with and without scripts of the host, of a
// guide and of an answer.
func TestBrowsersAreToldWhatNoPageNeeds(t *testing.T) {
	for head, own := range map[string]bool{"": true, "<script>1</script>": false} {
		h := open(t, "memory://headers"+strconv.FormatBool(own), server.Options{Head: head}).Handler()
		for path, scripts := range map[string]bool{"/": own, "/docs/": false, "/health": false} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			policy := w.Header().Get("Content-Security-Policy")
			if !strings.Contains(policy, "frame-ancestors 'self'") ||
				strings.Contains(policy, "script-src") != scripts ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s with head %q: %v", path, head, w.Header())
			}
		}
	}
}
