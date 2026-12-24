// Tests of what agents do over MCP besides asking: they look an operation up and run it, under the rights of whoever
// they come as, in the scope they came for, and through everything a host puts in front of core.

package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/operations"
	"github.com/gstamatakis95/argus-core/ports/scope"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
	"github.com/gstamatakis95/argus-core/server"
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
	t.Setenv("ARGUS_BLOB_DIR", t.TempDir())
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
	a.does(changes, "add_team_member", "", map[string]any{"name": "Ada", "role": "admin"})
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

// TestAgentHasTheRightsOfItsToken lets members sign in with their own tokens. An agent does what the member may, under
// the member's name, and the API token that core puts in the place of a member's never counts for it.
func TestAgentHasTheRightsOfItsToken(t *testing.T) {
	t.Setenv("ARGUS_ACCESS", "members")
	url := serve(t, server.Options{Token: "root"})
	root := connect(t, url, headers{"Authorization": "Bearer root"})
	token := func(name, role string) headers {
		m := root.does(changes, "add_team_member", "", map[string]any{"name": name, "role": role})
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
		"edit_ontology":   addClass("Rocket"),
		"add_team_member": {"name": "Eve", "role": "admin"},
		"write_facts":     {},
		"change_settings": llmOff,
	} {
		code, why := vera.refused(changes, op, args)
		if code != http.StatusForbidden || !strings.Contains(why, "role") {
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

// host is what a platform puts around core: it knows people by a header, and each may take some actions.
type host map[string]string

// wrap refuses a write under /ui to whoever may not edit.
func (h host) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := r.Header.Get("x-user")
		if strings.HasPrefix(r.URL.Path, "/ontology/") && r.Method != http.MethodGet && h[who] != "edit" {
			http.Error(w, `{"detail":"the host says no"}`, http.StatusForbidden)
			return
		}
		r.Header.Set("x-argus-actor", who)
		next.ServeHTTP(w, r)
	})
}

// Authenticate reads the header.
func (h host) Authenticate(_ context.Context, r http.Header) (access.Principal, error) {
	who := r.Get("x-user")
	if h[who] == "" {
		return access.Principal{}, errors.New("who are you")
	}
	return access.Principal{Subject: who, Kind: "user", Tenant: "acme"}, nil
}

// Check lets everybody read, and those who edit do the rest.
func (h host) Check(_ context.Context, p access.Principal, action string, r access.Resource) (bool, string, error) {
	return r.Tenant == "acme" && (h[p.Subject] == "edit" || action == access.OntologyRead ||
		action == access.WorkspaceRead), "not for you", nil
}

// TestAgentGoesThroughTheHost checks that an operation passes everything the host puts in front of core, that the
// tenant stays the caller's, that the agent tools need their own rights, and that a host's operation gets its headers.
func TestAgentGoesThroughTheHost(t *testing.T) {
	h := host{"Ada": "edit", "Vera": "read"}
	c := operations.MustLoad([]byte(`{"areas":[{"name":"host","about":"The host.","operations":[
		{"name":"greet_user","at":"GET /hello","does":"Say hello.","input":{"type":"object"}}]}]}`), nil).
		HandledBy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"hello":"` + r.Header.Get("x-user") + `"}`))
		}))
	acme := func(r *http.Request) (scope.Scope, error) {
		lab, err := server.LabScope(r)
		return scope.Scope{Tenant: "acme", Namespace: lab.Namespace}, err
	}
	url := serve(t, server.Options{Wrap: h.wrap, Scope: acme, Authenticator: h, Authorizer: h,
		Operations: []*operations.Catalogue{c}})
	ada, vera := connect(t, url, headers{"x-user": "Ada"}), connect(t, url, headers{"x-user": "Vera"})
	ada.does(changes, "edit_ontology", "", addClass("Spaceship"))
	ada.does(reads, "check_consistency", "", nil)
	if s := text(vera.does(reads, "list_change_sets", "", nil)); !strings.Contains(s, "Ada") {
		t.Errorf("the change is recorded as %s", s)
	}
	if code, why := vera.refused(changes, "edit_ontology", addClass("Rocket")); code != http.StatusForbidden ||
		why != "the host says no" {
		t.Errorf("a route: %v %s", code, why)
	}
	if code, why := vera.refused(changes, "import_owl", nil); code != http.StatusForbidden || why != "not for you" {
		t.Errorf("a call: %v %s", code, why)
	}
	for _, tool := range []string{"suggest_fact", "ask_graph"} {
		if out, bad := vera.call(tool, map[string]any{}); !bad || out["error"] != "not for you" {
			t.Errorf("%s without the right: %v", tool, out)
		}
	}
	if out, _ := ada.call("ask_graph", map[string]any{"question": "Who?"}); out["error"] == "not for you" {
		t.Error("whoever may ask is refused")
	}
	if got := vera.does(reads, "greet_user", "", nil); field(got, "hello") != "Vera" {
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
