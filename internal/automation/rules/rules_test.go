// Tests of connections and the vault: what may be connected, what a connection gives to rules, and that a secret is
// sealed and never shown.

package rules_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules/rulestest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
	b := &bench{t: t, ctx: context.Background(), g: rulestest.New(), q: dbtest.Jobs(t)}
	r, err := rules.Open(b.ctx, dbtest.Schema(t, rules.Migrations()...), scope.Default, rules.Options{
		Graphs: func(context.Context, scope.Scope) (rules.Graph, error) { return b.g, nil }, Jobs: b.q,
		PrivateHosts: true,
		Actions: func(cs rules.Connections) rules.Source {
			c := outbound.Client("test", 5e9, true)
			return rules.JoinActions(rules.MCP(cs, c), rules.Webhook(cs, c), rules.Slack(cs, c, "http://127.0.0.1:1"))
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
	in := rules.ConnectionIn{Name: "tickets", Kind: rules.MCPKind, URL: srv.URL, Secret: &wrong,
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
	b.publish(steps(flow.Step{Name: "make", Tool: flow.RemoteTool(url, "create"),
		With: map[string]any{"title": "{subject.name}"}}))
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
		"a name with a space":   {Name: "my hook", Kind: rules.WebhookKind, URL: "https://example.com"},
		"no address":            {Name: "hook", Kind: rules.WebhookKind},
		"another kind":          {Name: "mail", Kind: "mail"},
		"Slack without a token": {Name: "slack", Kind: rules.SlackKind, Secret: &empty},
	} {
		if _, err := r.Connect(b.ctx, "Mia", in); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, in := range []rules.ConnectionIn{{Name: "slack", Kind: rules.SlackKind, Secret: &token},
		{Name: "hook", Kind: rules.WebhookKind, URL: "https://example.com/x", Secret: &token}} {
		if _, err := r.Connect(b.ctx, "Mia", in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Connect(b.ctx, "Mia", rules.ConnectionIn{Name: "two", Kind: rules.SlackKind,
		Secret: &token}); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("a second Slack app: %v", err)
	}
	moved, err := r.Connect(b.ctx, "Mia", rules.ConnectionIn{Name: "hook", Kind: rules.WebhookKind,
		URL: "https://evil.example"})
	if err != nil || moved.Secret {
		t.Errorf("the secret went along to another address: %+v %v", moved, err)
	}
	c, err := r.Catalog(b.ctx)
	if err != nil || len(c.Actions) != 2 || c.Actions[0].Input[1].Words[0] != "hook" || len(c.Examples) != 4 {
		t.Errorf("%+v %v", c, err)
	}
}

// Tests of the rules service over the graph in memory: from writing a rule to its runs, with waits, failures,
// answers, pauses and crashes.

// owner is a rule that tells about a new owner after a wait, and quick the same without the wait.
var (
	owner = flow.Rule{Name: "owner", Title: "New owner", Trigger: flow.Trigger{Kinds: []string{flow.Replaced},
		Class: "Service", Property: "ownedBy"}, Steps: []flow.Step{{Name: "pause", Wait: "PT5M"}, tells}}
	quick = steps(tells)
	tells = flow.Step{Name: "tell", Tool: "tell", With: map[string]any{"text": "{subject.name}: {after.value}"}}
)

// steps is the rule with other steps.
func steps(s ...flow.Step) flow.Rule {
	out := owner
	out.Steps = s
	return out
}

// bench is the service with a clock that the test moves.
type bench struct {
	t     *testing.T
	ctx   context.Context
	g     *rulestest.Graph
	r     *rules.Rules
	db    db.DB
	q     jobs.Store
	now   time.Time
	told  []string
	fail  error
	gone  bool
	calls int
	// during is called while a call is on its way, once.
	during func()
	// queued is called right after a job was queued, once.
	queued func()
}

// tell is an action that must not be carried out twice.
func (b *bench) tell() rules.Source {
	return rules.Func(func(context.Context, flow.Vocabulary) ([]rules.Action, error) {
		if b.gone {
			return nil, nil
		}
		return []rules.Action{{Title: "Tell", Tool: flow.Tool{Name: "tell",
			Input:  flow.Record(map[string]*flow.Type{"text": flow.StringType}),
			Output: func(map[string]*flow.Type) *flow.Type { return flow.StringType }},
			Do: func(_ context.Context, q flow.Request) (any, error) {
				b.calls++
				if f := b.during; f != nil {
					b.during = nil
					f()
				}
				if b.fail != nil {
					return nil, b.fail
				}
				b.told = append(b.told, q.With["text"].(string))
				return "ok", nil
			}}}, nil
	})
}

// queue is the queue with every job due at once, and a list of when each was to run.
type queue struct {
	jobs.Store
	at *[]time.Time
	// queued is called right after a job was queued, once.
	queued *func()
}

// Enqueue notes the time and makes the job due.
func (q queue) Enqueue(ctx context.Context, s scope.Scope, j jobs.Job) (int64, error) {
	*q.at = append(*q.at, j.RunAfter)
	j.RunAfter = time.Time{}
	id, err := q.Store.Enqueue(ctx, s, j)
	if f := *q.queued; f != nil && err == nil {
		*q.queued = nil
		f()
	}
	return id, err
}

// newBench opens the service, with its options changed.
func newBench(t *testing.T, change ...func(*rules.Options)) (*bench, *[]time.Time) {
	t.Helper()
	at := &[]time.Time{}
	b := &bench{t: t, ctx: context.Background(), g: rulestest.New(), q: dbtest.Jobs(t), now: time.Now().UTC()}
	o := rules.Options{
		Graphs:  func(context.Context, scope.Scope) (rules.Graph, error) { return b.g, nil },
		Jobs:    queue{Store: b.q, at: at, queued: &b.queued},
		Actions: func(rules.Connections) rules.Source { return b.tell() }, Secrets: &secrets.Memory{},
		Now: func() time.Time { return b.now }}
	for _, fn := range change {
		fn(&o)
	}
	b.db = dbtest.Schema(t, rules.Migrations()...)
	r, err := rules.Open(b.ctx, b.db, scope.Default, o)
	if err != nil {
		t.Fatal(err)
	}
	b.r = r
	b.g.Matched = func() {
		if _, err := r.Follow(b.ctx); err != nil {
			t.Error(err)
		}
	}
	for _, x := range [][2]string{{"Service", "Billing"}, {"Person", "Ann"}, {"Person", "Bob"}, {"Person", "Cid"}} {
		if _, err := b.g.Add(b.ctx, x[0], x[1]); err != nil {
			t.Fatal(err)
		}
	}
	b.own("Ann")
	return b, at
}

// own gives Billing an owner.
func (b *bench) own(person string) {
	b.t.Helper()
	if err := b.g.Own(b.ctx, "Billing", person); err != nil {
		b.t.Fatal(err)
	}
}

// publish saves and publishes a rule.
func (b *bench) publish(form flow.Rule) rules.Rule {
	b.t.Helper()
	id := ""
	if _, err := b.r.Get(b.ctx, "owner"); err == nil {
		id = "owner"
	}
	if _, err := b.r.Save(b.ctx, "Mia", id, form, time.Time{}); err != nil {
		b.t.Fatal(err)
	}
	rule, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{})
	if err != nil {
		b.t.Fatal(err)
	}
	return rule
}

// work runs the jobs that are there.
func (b *bench) work() {
	b.t.Helper()
	w := &jobs.Worker{Store: b.q, Kinds: []string{rules.JobKind}, Concurrency: 1, Handler: b.r.Handle,
		Backoff: func(int) time.Duration { return 0 }}
	if _, err := w.RunOnce(b.ctx); err != nil {
		b.t.Fatal(err)
	}
}

// run is the newest run, which has to be in a state.
func (b *bench) run(state string) rules.Run {
	b.t.Helper()
	rs, err := b.r.Runs(b.ctx, rules.RunFilter{Limit: 1})
	if err != nil || len(rs) != 1 {
		b.t.Fatalf("%v %v", rs, err)
	}
	if rs[0].State != state {
		b.t.Fatalf("the run is %s, want %s: %+v", rs[0].State, state, rs[0])
	}
	return rs[0]
}

// TestLater tries a call again that did not go through, with longer and longer waits, and gives up in the end.
func TestLater(t *testing.T) {
	b, at := newBench(t)
	b.publish(quick)
	busy := flow.Fault("communication", 429, "Busy", "")
	busy.Later = true
	b.fail = busy
	b.own("Bob")
	for range 20 {
		b.work()
	}
	run := b.run(rules.RunFailed)
	if b.calls != 9 || !(*at)[2].After((*at)[1]) {
		t.Errorf("%d calls, at %v", b.calls, *at)
	}
	b.fail = nil
	if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, rules.AnswerAgain); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
}

// TestMisfit pauses a rule whose action is gone, and leaves the repaired rule alone when the old run fails.
func TestMisfit(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	b.own("Bob")
	b.work()
	b.gone = true
	b.work()
	b.run(rules.RunHeld)
	if rule, err := b.r.Get(b.ctx, "owner"); err != nil || rule.State != rules.Paused {
		t.Fatalf("%+v %v", rule, err)
	}
	b.publish(steps(owner.Steps[0]))
	b.work()
	if run := b.run(rules.RunFailed); run.Fault == nil {
		t.Errorf("%+v", run)
	}
	if rule, err := b.r.Get(b.ctx, "owner"); err != nil || rule.State != rules.Live {
		t.Fatalf("%+v %v", rule, err)
	}
}

// TestSaveRefuses refuses a second rule with a name and a name that cannot be used.
func TestSaveRefuses(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	if _, err := b.r.Save(b.ctx, "Mia", "", owner, time.Time{}); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("a second rule with the name: %v", err)
	}
	_, err := b.r.Save(b.ctx, "Mia", "", flow.Rule{Name: "New owner"}, time.Time{})
	if !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("a name that cannot be used: %v", err)
	}
}

// TestCrash stops the service between each of its steps: the match is taken twice and the jobs are run twice.
func TestCrash(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.g.Matched = nil
	b.own("Bob")
	ms, err := b.g.Matches(b.ctx, 1)
	if err != nil || len(ms) != 1 {
		t.Fatal(ms, err)
	}
	for range 2 {
		if _, err := b.r.Follow(b.ctx); err != nil {
			t.Fatal(err)
		}
		b.g.Put(ms[0])
	}
	b.work()
	run := b.run(rules.RunFinished)
	job, _ := json.Marshal(map[string]any{"run": run.ID, "turn": 1})
	if _, err := b.r.Handle(b.ctx, jobs.Job{Scope: scope.Default, Payload: job}); err != nil {
		t.Fatal(err)
	}
	if len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
}

// TestTry plays a rule on what happened without telling anybody, and says why other changes do not start it.
func TestTry(t *testing.T) {
	b, _ := newBench(t)
	b.own("Bob")
	got, err := b.r.Try(b.ctx, owner, "")
	if err != nil || got.Started != 1 || got.Looked != 6 || len(got.Plays[0].Steps) != 2 || len(b.told) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if with := got.Plays[0].Steps[1].With.(map[string]any); with["text"] != "Billing: Bob" {
		t.Errorf("%v", with)
	}
	wrong := owner
	wrong.Property = "owned"
	if got, err := b.r.Try(b.ctx, wrong, ""); err != nil || len(got.Problems) == 0 {
		t.Errorf("%+v %v", got, err)
	}
	b.publish(owner)
	why, err := b.r.Why(b.ctx, "Billing")
	if err != nil || len(why) != 3 || !why[0].Rules[0].Starts ||
		!strings.Contains(why[1].Rules[0].Why, "argus.fact.added") {
		t.Errorf("%+v %v", why, err)
	}
}

// TestDrop pauses a rule, and ends what was held when it is published again.
func TestDrop(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	b, _ := newBench(t)
	b.publish(quick)
	b.g.Matched = nil
	b.own("Bob")
	if _, err := b.r.Pause(b.ctx, "Mia", "owner", ""); err != nil {
		t.Fatal(err)
	}
	b.run(rules.RunHeld)
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Drop: true}); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunStopped); b.calls != 0 {
		t.Errorf("%d calls", b.calls)
	}
	for _, state := range []string{rules.RunHeld, rules.RunStopped} {
		if n := mem.Total("argus.rules.runs", map[string]string{"outcome": state}); n != 1 {
			t.Errorf("counted %v runs %s, want 1", n, state)
		}
	}
}

// TestRefusedPublish asks a rule to start for too much. The rule that is live stays as it is, here and in the graph.
func TestRefusedPublish(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	for i := range 501 {
		if _, err := b.g.Add(b.ctx, "Person", fmt.Sprint("P", i)); err != nil {
			t.Fatal(err)
		}
	}
	people := steps(flow.Step{Name: "tell", Tool: "tell", With: map[string]any{"text": "{subject.name}"}})
	people.Trigger = flow.Trigger{Kinds: []string{flow.EntityAdded}}
	if rule, err := b.r.Save(b.ctx, "Mia", "owner", people, time.Time{}); err != nil || len(rule.Problems) != 0 {
		t.Fatalf("%+v %v", rule, err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Now: true}); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("started for more than 500 things: %v", err)
	}
	b.own("Bob")
	b.work()
	if run := b.run(rules.RunFinished); run.Version != 1 || len(b.told) != 1 {
		t.Errorf("%+v, told %v", run, b.told)
	}
}

// TestKeptBefore opens rules that version 0.3.0 kept: one that can be carried over is live and starts as before, and
// one that says more is paused with its text, and says why.
func TestKeptBefore(t *testing.T) {
	b, _ := newBench(t)
	st, err := store.Open(b.ctx, b.db, scope.Default, rules.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	const file = `document: { dsl: '1.1.0', namespace: demo, name: %s, version: '1.0.0', title: New owner }
schedule: { on: { one: { with: { type: argus.fact.replaced, class: Service, property: ownedBy } } } }
input: { from: '${ .[0] }' }
do:
  - tell:
      call: tell:1.0.0@default
      with: { text: %s }
`
	for name, text := range map[string]string{"owner": `'${ "\(.subject.name): \(.after.value.name)" }'`,
		"clever": `'${ .subject.name | ascii_upcase }'`} {
		src, now := fmt.Sprintf(file, name, text), store.Now()
		row := store.Row{"id": name, "title": name, "summary": "", "state": rules.Live, "note": "", "version": 1,
			"source": src, "created_at": now, "created_by": "Mia", "updated_at": now, "updated_by": "Mia"}
		if _, err := st.Insert(b.ctx, rules.Tables()[0], row); err != nil {
			t.Fatal(err)
		}
		row = store.Row{"id": name + "@1", "rule_id": name, "version": 1, "source": src, "published_at": now,
			"published_by": "Mia"}
		if _, err := st.Insert(b.ctx, rules.Tables()[1], row); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.r.Resume(b.ctx); err != nil {
		t.Fatal(err)
	}
	b.own("Bob")
	b.work()
	if b.run(rules.RunFinished); len(b.told) != 1 || b.told[0] != "Billing: Bob" {
		t.Errorf("told %v", b.told)
	}
	got, err := b.r.Get(b.ctx, "clever")
	if err != nil || got.State != rules.Paused || got.Form != nil || !strings.Contains(got.Unread, "ascii_upcase") ||
		!strings.Contains(got.Note, "Write it again") {
		t.Errorf("%+v %v", got, err)
	}
}

// TestGraph runs the contract on the graph in memory.
func TestGraph(t *testing.T) {
	rulestest.Contract(t, func(*testing.T) (rules.Graph, rulestest.Driver) {
		g := rulestest.New()
		return g, g
	})
}

// TestRunOfDeadJob: a run whose job was tried as often as it may, because the database was away, fails at the next
// start instead of waiting for ever, and goes on when a person says so.
func TestRunOfDeadJob(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.own("Bob")
	down := &jobs.Worker{Store: b.q, Kinds: []string{rules.JobKind}, Concurrency: 1, Backoff: func(int) time.Duration {
		return 0
	}, Handler: func(context.Context, jobs.Job) (json.RawMessage, error) {
		return nil, errors.New("the database is down")
	}}
	for range 40 {
		_, _ = down.RunOnce(b.ctx)
	}
	b.now = b.now.Add(time.Hour)
	if err := b.r.Resume(b.ctx); err != nil {
		t.Fatal(err)
	}
	run := b.run(rules.RunFailed)
	if run.Fault == nil || run.Fault.Detail != "the database is down" {
		t.Errorf("the run says %+v", run.Fault)
	}
	b.goesOn(run.ID)
}

// goesOn answers that a failed run is to go on, after which it makes its one call.
func (b *bench) goesOn(id string) {
	b.t.Helper()
	if _, _, err := b.r.Answer(b.ctx, "Mia", id, rules.AnswerAgain); err != nil {
		b.t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); b.calls != 1 {
		b.t.Errorf("%d calls, want 1", b.calls)
	}
}

// TestVault writes its key once, shares it, and never seals with another one than the rest of the database.
func TestVault(t *testing.T) {
	ctx, a, b := t.Context(), scope.Default, scope.Scope{Tenant: "other", Namespace: "default"}
	st, err := store.Open(ctx, dbtest.Schema(t, rules.Migrations()...), a, rules.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "argus.key")
	first, second := rules.NewVault(st, file), rules.NewVault(st, file)
	if err := errors.Join(first.Usable(), first.Put(ctx, a, "x", "1"), second.Put(ctx, b, "x", "2")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v %v", info, err)
	}
	for s, want := range map[scope.Scope]string{a: "1", b: "2"} {
		if got, err := rules.NewVault(st, file).Get(ctx, s, "x"); err != nil || got != want {
			t.Errorf("%v reads %q %v", s, got, err)
		}
	}
	damaged := filepath.Join(t.TempDir(), "argus.key")
	if err := os.WriteFile(damaged, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "argus.key")
	if err := os.WriteFile(other, []byte(base64.StdEncoding.EncodeToString(make([]byte, 32))), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, says := range map[string]string{filepath.Join(t.TempDir(), "argus.key"): "is missing",
		other: "another key", damaged: "32 bytes"} {
		if err := rules.NewVault(st, name).Put(ctx, b, "y", "3"); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%v, want %q", err, says)
		}
	}
	if rules.NewVault(st, damaged).Usable() == nil {
		t.Error("a damaged key is usable")
	}
}
