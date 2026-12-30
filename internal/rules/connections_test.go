// Tests of connections and the vault: what may be connected, what a connection gives to rules, and that a secret is
// sealed and never shown.

package rules_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/builtin"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/rulestest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
)

// ticketIn is the input of the tool of the test server.
type ticketIn struct {
	Title string `json:"title"`
}

// ticketServer is an MCP server with two tools that asks for a token.
func ticketServer(t *testing.T, made *[]string) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "tickets", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "create", Description: "Makes a ticket"}, func(_ context.Context,
		_ *mcp.CallToolRequest, in ticketIn) (*mcp.CallToolResult, map[string]any, error) {
		*made = append(*made, in.Title)
		return nil, map[string]any{"id": len(*made)}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "drop"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult,
		any, error) {
		return nil, nil, errors.New("not allowed")
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// connected opens the service with the actions that need connections.
func connected(t *testing.T) (*bench, *rules.Rules) {
	t.Helper()
	b := &bench{t: t, ctx: context.Background(), g: rulestest.New(), q: jobstest.Store(t)}
	r, err := rules.Open(b.ctx, dbtest.Schema(t, rules.Migrations()...), scope.Default, rules.Options{
		Graphs: func(context.Context, scope.Scope) (rules.Graph, error) { return b.g, nil }, Jobs: b.q,
		PrivateHosts: true, SecretsKey: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Actions: func(cs action.Connections) action.Source {
			c := outbound.Client("test", 5e9, true)
			return action.Join(builtin.MCP(cs, c), builtin.Webhook(cs, c), builtin.Slack(cs, c, "http://127.0.0.1:1"))
		}})
	if err != nil {
		t.Fatal(err)
	}
	b.r = r
	b.g.Matched = func() {
		if _, err := r.Follow(b.ctx); err != nil {
			t.Error(err)
		}
	}
	return b, r
}

// TestMCP connects a server, picks one tool, runs a rule with it and cannot disconnect it while the rule is live.
func TestMCP(t *testing.T) {
	var made []string
	srv := ticketServer(t, &made)
	b, r := connected(t)
	key, wrong := "key", "wrong"
	in := rules.ConnectionIn{Name: "tickets", Kind: action.MCP, URL: srv.URL, Secret: &wrong,
		Tools: map[string]bool{"create": false}}
	if _, err := r.Connect(b.ctx, "Mia", in); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("a wrong token: %v", err)
	}
	in.Secret = &key
	offered, err := r.Offer(b.ctx, in)
	if err != nil || len(offered) != 2 {
		t.Fatalf("%v %v", offered, err)
	}
	c, err := r.Connect(b.ctx, "Mia", in)
	if err != nil || !c.Secret || len(c.Tools) != 1 || c.Tools[0].Name != "create" || c.Tools[0].Repeatable {
		t.Fatalf("%+v %v", c, err)
	}
	in.Secret = nil
	if _, err := r.Connect(b.ctx, "Mia", in); err != nil {
		t.Fatalf("saving again without the token: %v", err)
	}
	b.createsTicket(srv.URL)
	b.usedThenGone(&made)
}

// usedThenGone checks that the rule of createsTicket made one ticket, and that its connection goes only after it.
func (b *bench) usedThenGone(made *[]string) {
	t, r := b.t, b.r
	t.Helper()
	if b.run(rules.RunFinished); len(*made) != 1 || (*made)[0] != "Billing" {
		t.Errorf("%v", *made)
	}
	if err := r.Disconnect(b.ctx, "Mia", "tickets"); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("a connection in use: %v", err)
	}
	if err := r.Delete(b.ctx, "Mia", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := r.Disconnect(b.ctx, "Mia", "tickets"); err != nil {
		t.Error(err)
	}
}

// createsTicket publishes a rule that calls the tool of the server, and changes an owner.
func (b *bench) createsTicket(url string) {
	b.t.Helper()
	call := `call: mcp
      with: { method: tools/call, parameters: { name: create, arguments: { title: '${ .subject.name }' } },
        transport: { http: { endpoint: '` + url + `' } } }
`
	src := strings.Replace(quick, "call: tell:1.0.0@default\n"+
		"      with: { text: '${ \"\\(.subject.name): \\(.after.value.name)\" }' }\n",
		call, 1)
	b.publish(src)
	for _, x := range [][2]string{{"Service", "Billing"}, {"Person", "Ann"}, {"Person", "Bob"}} {
		if _, err := b.g.Add(b.ctx, x[0], x[1]); err != nil {
			b.t.Fatal(err)
		}
	}
	b.own("Ann")
	b.own("Bob")
	b.work()
}

// TestConnections refuses what cannot be connected.
func TestConnections(t *testing.T) {
	b, r := connected(t)
	token, empty := "xoxb-1", ""
	for name, in := range map[string]rules.ConnectionIn{
		"a name with a space":   {Name: "my hook", Kind: action.Webhook, URL: "https://example.com"},
		"no address":            {Name: "hook", Kind: action.Webhook},
		"another kind":          {Name: "mail", Kind: "mail"},
		"Slack without a token": {Name: "slack", Kind: action.Slack, Secret: &empty},
	} {
		if _, err := r.Connect(b.ctx, "Mia", in); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, in := range []rules.ConnectionIn{{Name: "slack", Kind: action.Slack, Secret: &token},
		{Name: "hook", Kind: action.Webhook, URL: "https://example.com/x", Secret: &token}} {
		if _, err := r.Connect(b.ctx, "Mia", in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Connect(b.ctx, "Mia", rules.ConnectionIn{Name: "two", Kind: action.Slack,
		Secret: &token}); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("a second Slack app: %v", err)
	}
	moved, err := r.Connect(b.ctx, "Mia", rules.ConnectionIn{Name: "hook", Kind: action.Webhook,
		URL: "https://evil.example"})
	if err != nil || moved.Secret {
		t.Errorf("the secret went along to another address: %+v %v", moved, err)
	}
	c, err := r.Catalog(b.ctx)
	if err != nil || len(c.Actions) != 2 || c.Actions[0].Input[1].Words[0] != "hook" || len(c.Examples) != 4 {
		t.Errorf("%+v %v", c, err)
	}
}

// TestVault keeps a secret sealed, and opens it only for its scope and name and with its key.
func TestVault(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, rules.Migrations()...), scope.Default,
		rules.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	key := func(b byte) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))) }
	v, err := rules.NewVault(st, key('a'))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put(ctx, scope.Default, "slack", "secret"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get(ctx, scope.Default, "slack"); err != nil || got != "secret" {
		t.Errorf("%q %v", got, err)
	}
	elsewhere := scope.Scope{Tenant: "default", Namespace: "other"}
	if _, err := v.Get(ctx, elsewhere, "slack"); !errors.Is(err, secrets.ErrNone) {
		t.Errorf("another namespace: %v", err)
	}
	other, _ := rules.NewVault(st, key('b'))
	if _, err := other.Get(ctx, scope.Default, "slack"); err == nil {
		t.Error("another key opens it")
	}
	none, _ := rules.NewVault(st, "")
	if err := none.Put(ctx, scope.Default, "x", "y"); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("without a key: %v", err)
	}
	if _, err := rules.NewVault(st, "short"); err == nil {
		t.Error("a short key")
	}
}
