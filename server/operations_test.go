// Tests of what agents do over MCP besides asking: they look an operation up and run it, under the rights of whoever
// they come as, in the scope they came for, and through everything a host puts in front of core.

package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// agent is a session over MCP.
type agent struct {
	t *testing.T
	s *mcp.ClientSession
}

// headers puts headers on every request.
type headers map[string]string

// RoundTrip sends a request with the headers.
func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect starts a session over HTTP with some headers.
func connect(t *testing.T, url string, h headers) agent {
	t.Helper()
	return session(t, &mcp.StreamableClientTransport{Endpoint: url + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: h}})
}

// session starts a session over a transport.
func session(t *testing.T, tr mcp.Transport) agent {
	t.Helper()
	s, err := mcp.NewClient(&mcp.Implementation{Name: "Claude Code", Version: "0"}, nil).Connect(t.Context(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return agent{t, s}
}

// call runs a tool and returns its answer and whether it went wrong.
func (a agent) call(name string, args map[string]any) (map[string]any, bool) {
	a.t.Helper()
	res, err := a.s.CallTool(a.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		a.t.Fatalf("%s %v: %v", name, args, err)
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		a.t.Fatal(err)
	}
	return out, res.IsError
}

// does runs an operation that must work and returns its result.
func (a agent) does(tool, operation, namespace string, args map[string]any) any {
	a.t.Helper()
	out, bad := a.call(tool, map[string]any{"operation": operation, "arguments": args, "namespace": namespace,
		"agent": "Hermes"})
	if bad {
		a.t.Fatalf("%s: %v", operation, out)
	}
	return out["result"]
}

// refused runs an operation that must not work and returns the status and the reason.
func (a agent) refused(tool, operation string, args map[string]any) (float64, string) {
	a.t.Helper()
	out, bad := a.call(tool, map[string]any{"operation": operation, "arguments": args})
	if !bad {
		a.t.Fatalf("%s was let through: %v", operation, out)
	}
	code, _ := out["status"].(float64)
	return code, out["error"].(string)
}

// field is a text in an object.
func field(v any, name string) string {
	m, _ := v.(map[string]any)
	s, _ := m[name].(string)
	return s
}

// text is a value as JSON, to look for something in it.
func text(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

const (
	reads   = "read_operation"
	changes = "change_operation"
)

// serve runs a server over HTTP.
func serve(t *testing.T, o server.Options) string {
	t.Helper()
	ts := httptest.NewServer(open(t, dbtest.Database(t), o).Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

// llmOff is a change of the settings.
var llmOff = map[string]any{"settings": map[string]any{"llm": map[string]any{"off": true}}, "merge": true}

// addClass is the change of an ontology that adds a class.
func addClass(name string) map[string]any {
	return map[string]any{"ops": []any{map[string]any{"op": "add_class", "label": name, "definition": "A test."}}}
}

// TestAgentLooksOperationsUp finds operations by subject, by words and by name, with what they take.
func TestAgentLooksOperationsUp(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	all, _ := a.call("find_operations", nil)
	if s := text(all); !strings.Contains(s, "ontology") || !strings.Contains(s, "automations") {
		t.Errorf("the overview is %s", s)
	}
	found, _ := a.call("find_operations", map[string]any{"query": "merge entities"})
	if s := text(found); !strings.Contains(s, "merge_entities") {
		t.Errorf("a search gave %s", s)
	}
	one, _ := a.call("find_operations", map[string]any{"names": []string{"edit_ontology"}})
	if s := text(one); !strings.Contains(s, `"ops"`) || strings.Contains(s, `"reviewer"`) {
		t.Errorf("edit_ontology takes %s", s)
	}
}

// TestAgentChangesThings does over MCP what people do on the workbench: over a route, over a contract, with a file and
// in another namespace, each time under the agent's name.
func TestAgentChangesThings(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	a.does(changes, "edit_ontology", "", addClass("Spaceship"))
	if s := text(a.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Hermes") {
		t.Errorf("the change is not under the agent's name: %s", s)
	}
	a.does(changes, "add_person_or_agent", "", map[string]any{"tenant": "default", "name": "Ada", "role": "admin"})
	if s := text(a.does(reads, "list_team_members", "", nil)); !strings.Contains(s, "Ada") {
		t.Errorf("the team is %s", s)
	}
	up := a.does(changes, "upload_file", "", map[string]any{"name": "plans.md",
		"content_base64": base64.StdEncoding.EncodeToString([]byte(page))})
	if !strings.Contains(text(up), "plans.md") {
		t.Errorf("the upload is %v", up)
	}
	a.does(changes, "change_settings", "", llmOff)
	if s := text(a.does(reads, "get_settings", "", nil)); !strings.Contains(s, `"off":true`) ||
		!strings.Contains(s, "Hermes") {
		t.Errorf("the settings are %s", s)
	}
	a.does(changes, "create_namespace", "", map[string]any{"name": "moon"})
	a.does(changes, "edit_ontology", "moon", addClass("Crater"))
	here, there := text(a.does(reads, "get_ontology_document", "", nil)),
		text(a.does(reads, "get_ontology_document", "moon", nil))
	if strings.Contains(here, "Crater") || !strings.Contains(there, "Crater") || strings.Contains(there, "Spaceship") {
		t.Error("a change went into the wrong namespace")
	}
	run := a.does(changes, "run_population", "", map[string]any{})
	if s := text(a.does(reads, "list_extraction_runs", "", nil)); !strings.Contains(s, field(run, "id")) {
		t.Errorf("the run %v is not among %s", run, s)
	}
}

// tracing is a sink that marks the requests of its trace.
type tracing struct{ *telemetry.Memory }

// Inject writes a mark.
func (tracing) Inject(_ context.Context, h http.Header) { h.Set("x-trace", "on") }

// TestCallsOfAgentsAreMeasured checks what telemetry is told: the operation and how it went, a span that goes on in the
// operation's own request, and no name that an agent made up.
func TestCallsOfAgentsAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(tracing{mem})
	defer telemetry.Use(telemetry.Null{})
	var traced atomic.Bool
	a := connect(t, serve(t, server.Options{Wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ontology" && r.Header.Get("x-trace") == "on" {
				traced.Store(true)
			}
			next.ServeHTTP(w, r)
		})
	}}), nil)
	a.does(reads, "get_ontology_document", "", nil)
	a.refused(reads, "my_secret", nil)
	a.refused(reads, "list_facts", map[string]any{"colour": "red"})
	for _, c := range []map[string]string{
		{"tool": reads, "operation": "get_ontology_document", "outcome": "ok", "agent": "claude"},
		{"tool": reads, "operation": "list_facts", "outcome": "invalid"},
	} {
		if mem.Total("argus.mcp.calls", c) != 1 {
			t.Errorf("no call was counted as %v", c)
		}
	}
	if mem.Total("argus.mcp.calls", map[string]string{"operation": "my_secret"}) != 0 {
		t.Error("an operation that does not exist became a tag")
	}
	if !slices.Contains(mem.Spans, "argus.mcp.tool") || !traced.Load() {
		t.Errorf("the spans are %v, the operation is in the trace: %v", mem.Spans, traced.Load())
	}
}

// TestAgentIsToldWhatIsWrong checks the refusals an agent can learn from.
func TestAgentIsToldWhatIsWrong(t *testing.T) {
	a := connect(t, serve(t, server.Options{}), nil)
	for _, c := range []struct {
		tool, operation string
		args            map[string]any
		says            string
	}{
		{reads, "fly_to_the_moon", nil, "There is no operation"},
		{reads, "edit_ontology", nil, changes},
		{changes, "list_facts", nil, reads},
		{changes, "delete_document", nil, "id"},
		{changes, "delete_document", map[string]any{"id": ".."}, "id"},
		{reads, "list_facts", map[string]any{"colour": "red"}, "colour"},
		{reads, "get_document", map[string]any{"id": "doc_0000000000000000"}, ""},
	} {
		if _, why := a.refused(c.tool, c.operation, c.args); why == "" || !strings.Contains(why, c.says) {
			t.Errorf("%s %v says %q", c.operation, c.args, why)
		}
	}
}

// TestLongAnswersComeInParts reads an answer that is too long for an agent bit by bit.
func TestLongAnswersComeInParts(t *testing.T) {
	long := `{"a":"` + strings.Repeat("é", 120_000) + `"}`
	c := operations.MustLoad([]byte(`{"areas":[{"name":"host","about":"The host.","operations":[
		{"name":"read_long","at":"GET /long","does":"Read it.","input":{"type":"object"}}]}]}`), nil).
		HandledBy(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(long)) }))
	a := connect(t, serve(t, server.Options{Operations: []*operations.Catalogue{c}}), nil)
	var got strings.Builder
	for from := 0.0; ; {
		out, _ := a.call(reads, map[string]any{"operation": "read_long", "from": from})
		got.WriteString(out["text"].(string))
		next, more := out["next_from"].(float64)
		if !more {
			break
		}
		from = next
	}
	if got.String() != long {
		t.Errorf("%d bytes came back of %d", got.Len(), len(long))
	}
}

// TestAgentHasTheRightsOfItsToken has members come with their own tokens. An agent does what the member may, under the
// member's name.
func TestAgentHasTheRightsOfItsToken(t *testing.T) {
	url := serve(t, server.Options{Token: "root"})
	root := connect(t, url, headers{"Authorization": "Bearer root"})
	token := func(name, role string) headers {
		m := root.does(changes, "add_person_or_agent", "", map[string]any{"tenant": "default", "name": name,
			"role": role, "kind": "agent"})
		return headers{"Authorization": "Bearer " + field(m, "token"), "x-argus-actor": "Somebody"}
	}
	ada, vera := connect(t, url, token("Ada", "admin")), connect(t, url, token("Vera", "viewer"))
	ada.does(changes, "edit_ontology", "", addClass("Spaceship"))
	if s := text(ada.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Ada") ||
		strings.Contains(s, "Hermes") || strings.Contains(s, "Somebody") {
		t.Errorf("a member's change is recorded as %s", s)
	}
	vera.does(reads, "get_ontology_document", "", nil)
	for op, args := range map[string]map[string]any{
		"edit_ontology":       addClass("Rocket"),
		"add_person_or_agent": {"tenant": "default", "name": "Eve", "role": "admin"},
		"write_facts":         {},
		"change_settings":     llmOff,
	} {
		code, why := vera.refused(changes, op, args)
		if code != http.StatusForbidden || !strings.Contains(why, "right") {
			t.Errorf("%s for a viewer: %v %s", op, code, why)
		}
	}
	if out, _ := vera.call(changes, map[string]any{"operation": "write_facts"}); !strings.Contains(text(out["instead"]),
		"suggest_fact") {
		t.Errorf("a refused agent is not told what it can do instead: %v", out)
	}
	res, err := http.Post(url+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token the tools answer %d", res.StatusCode)
	}
}

// host is what a platform puts around core: rules of its own, before core's.
func host(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ontology/") && r.Method != http.MethodGet && r.Header.Get("x-late") != "" {
			http.Error(w, `{"detail":"the host says no"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// TestAgentGoesThroughTheHost checks that an operation passes everything the host puts in front of core, that the
// workspace stays the caller's, that the agent tools need their own rights, and that a host's operation gets its
// headers.
func TestAgentGoesThroughTheHost(t *testing.T) {
	c := operations.MustLoad([]byte(`{"areas":[{"name":"host","about":"The host.","operations":[
		{"name":"greet_user","at":"GET /hello","does":"Say hello.","input":{"type":"object"}}]}]}`), nil).
		HandledBy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"hello":"` + r.Header.Get("x-late") + `"}`))
		}))
	url := serve(t, server.Options{Token: "root", Wrap: host, Operations: []*operations.Catalogue{c}})
	if code, b := post(t, url+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
		`{"tenant": "acme", "name": "Acme"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	tokens := crew(t, url, "root", "acme", newcomer{"Ada", "editor", ""}, newcomer{"Vera", "member", ""})
	ada := connect(t, url, headers{"Authorization": "Bearer " + tokens["Ada"]})
	late := connect(t, url, headers{"Authorization": "Bearer " + tokens["Ada"], "x-late": "yes"})
	vera := connect(t, url, headers{"Authorization": "Bearer " + tokens["Vera"]})
	ada.does(changes, "edit_ontology", "", addClass("Spaceship"))
	ada.does(reads, "check_consistency", "", nil)
	if s := text(ada.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Ada") {
		t.Errorf("the change is recorded as %s", s)
	}
	if s := text(connect(t, url, headers{"Authorization": "Bearer root"}).does(reads, "get_ontology_document", "",
		nil)); strings.Contains(s, "Spaceship") {
		t.Errorf("the change left the workspace: %s", s)
	}
	if code, why := late.refused(changes, "edit_ontology", addClass("Rocket")); code != http.StatusForbidden ||
		why != "the host says no" {
		t.Errorf("a route: %v %s", code, why)
	}
	if code, why := vera.refused(changes, "import_owl", nil); code != http.StatusForbidden ||
		!strings.Contains(why, "Edit the ontology") {
		t.Errorf("a call: %v %s", code, why)
	}
	for _, tool := range []string{"suggest_fact", "ask_graph"} {
		if out, bad := vera.call(tool, map[string]any{}); !bad || !strings.Contains(field(out, "error"), "right") {
			t.Errorf("%s without the right: %v", tool, out)
		}
	}
	if out, _ := ada.call("ask_graph", map[string]any{"question": "Who?"}); strings.Contains(field(out, "error"),
		"right") {
		t.Error("whoever may ask is refused")
	}
	if got := late.does(reads, "greet_user", "", nil); field(got, "hello") != "yes" {
		t.Errorf("the host's operation answers %v", got)
	}
}

// TestAgentOnTheSameMachine runs the tools on standard input and output. The operations work in the scope the server
// was started for, although no request names a tenant.
func TestAgentOnTheSameMachine(t *testing.T) {
	s := open(t, dbtest.Database(t), server.Options{Token: "root"})
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Stdio(ctx, scope.Scope{Tenant: "acme", Namespace: "moon"}) }()
	a := session(t, &mcp.IOTransport{Reader: outR, Writer: inW})
	a.does(changes, "edit_ontology", "", addClass("Crater"))
	if got := text(a.does(reads, "get_ontology_document", "", nil)); !strings.Contains(got, "Crater") {
		t.Errorf("the ontology is %s", got)
	}
	a.does(reads, "get_settings", "", nil)
	scopes, err := s.Scopes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range scopes {
		if sc.Tenant != "acme" && sc.Namespace == "moon" {
			t.Errorf("the change went to %v", sc)
		}
	}
	stop()
	_ = a.s.Close()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("the session ended with %v", err)
	}
}

// requests is a sink that writes down which requests it traces.
type requests struct {
	*telemetry.Memory
	mu   sync.Mutex
	seen []string
}

// Request opens a span and writes down how it ends.
func (s *requests) Request(r *http.Request) (context.Context, func(string, string, int)) {
	return r.Context(), func(method, route string, code int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen = append(s.seen, fmt.Sprint(method, " ", route, " ", code))
	}
}

// TestRequestsAreTraced checks that a sink sees requests by their route, the one behind an operation of an agent too,
// and no probe.
func TestRequestsAreTraced(t *testing.T) {
	sink := &requests{Memory: &telemetry.Memory{}}
	telemetry.Use(sink)
	defer telemetry.Use(telemetry.Null{})
	url := serve(t, server.Options{})
	a := connect(t, url, nil)
	sink.mu.Lock()
	sink.seen = nil
	sink.mu.Unlock()
	a.does(reads, "get_ontology_document", "", nil)
	get(t, url, "/health", "")
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !slices.Contains(sink.seen, "GET /ontology 200") || !slices.Contains(sink.seen, "POST /mcp 200") {
		t.Errorf("the traces are %v", sink.seen)
	}
	if slices.ContainsFunc(sink.seen, func(s string) bool { return strings.Contains(s, "health") }) {
		t.Errorf("a probe was traced: %v", sink.seen)
	}
}
