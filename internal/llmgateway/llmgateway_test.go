// Tests of the LLM Gateway: model settings resolved per step and passed to the provider, routing with fallback
// after transient errors, the budget cap and the Spend call, streaming and decide through the Connect handler,
// the offline hash embedder, plug-ins written with providerServer, and the Postgres ledger.

package llmgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/anthropic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/hash"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/httpjson"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/openai"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/adapter"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// upstream is a fake model API that records request bodies and answers with a status and a body.
type upstream struct {
	mu     sync.Mutex
	status int
	answer string
	bodies []map[string]any
}

// ServeHTTP records and answers.
func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	if u.status != 0 {
		w.WriteHeader(u.status)
	}
	_, _ = io.WriteString(w, u.answer)
}

// start serves a fake upstream for the test.
func start(t *testing.T, u *upstream) string {
	t.Helper()
	srv := httptest.NewServer(u)
	t.Cleanup(srv.Close)
	return srv.URL
}

const claudeAnswer = `{"model":"claude-haiku-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",
"usage":{"input_tokens":1000,"output_tokens":200}}`

const openaiAnswer = `{"model":"m","choices":[{"message":{"role":"assistant","content":"from openai"},
"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`

// domain serves a service through the Connect handler and returns a client for it.
func domain(t *testing.T, s *port.Gateway, ledger Ledger, budget float64) llmgatewayv1connect.LLMGatewayServiceClient {
	t.Helper()
	h := &Handler{Gateway: s, Ledger: ledger, Cap: budget}
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return llmgatewayv1connect.NewLLMGatewayServiceHandler(h, opts...)
	})
	hs := httptest.NewServer(srv.Mux)
	t.Cleanup(hs.Close)
	return llmgatewayv1connect.NewLLMGatewayServiceClient(hs.Client(), hs.URL)
}

// TestStepDefaultsReachTheProvider resolves each step's defaults, a deployment override and the request's spec.
func TestStepDefaultsReachTheProvider(t *testing.T) {
	up := &upstream{answer: claudeAnswer}
	s := port.New(nil)
	s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, up), APIKey: "k", Fallbacks: true}))
	c := domain(t, s, nil, 0)
	ctx := context.Background()
	call := func(step string, spec *commonv1.ModelSpec) map[string]any {
		_, err := c.Generate(ctx, connect.NewRequest(&gatewayv1.GenerateRequest{
			Context: &gatewayv1.CallContext{Step: step}, Model: spec}))
		if err != nil {
			t.Fatal(err)
		}
		return up.bodies[len(up.bodies)-1]
	}
	effort := func(b map[string]any) any { return b["output_config"].(map[string]any)["effort"] }
	b := call("extract", &commonv1.ModelSpec{Effort: "high"})
	if b["model"] != "claude-haiku-5-5" || effort(b) != "high" || b["max_tokens"] != 16000.0 {
		t.Fatalf("extract with effort high keeps the default model: %v", b)
	}
	b = call("canon_types", nil)
	if b["model"] != "claude-opus-5-5" || effort(b) != "high" || b["fallbacks"] != "default" {
		t.Fatalf("canon_types defaults: %v", b)
	}
	port.SetScopeModels(func(context.Context, scope.Scope, string) *commonv1.ModelSpec {
		return &commonv1.ModelSpec{Model: "claude-opus-5-5"}
	})
	defer port.SetScopeModels(nil)
	b = call("judge", &commonv1.ModelSpec{MaxTokens: 100, ThinkingBudgetTokens: 50})
	th := b["thinking"].(map[string]any)
	if b["model"] != "claude-opus-5-5" || effort(b) != "high" || b["max_tokens"] != 100.0 ||
		th["budget_tokens"] != 50.0 {
		t.Fatalf("judge with a deployment model and a request cap: %v", b)
	}
}

// TestFallbackAfterTransientErrors retries the first provider, then falls back to the second of the route.
func TestFallbackAfterTransientErrors(t *testing.T) {
	busy, ok := &upstream{status: 529, answer: `{"type":"error"}`}, &upstream{answer: openaiAnswer}
	s := port.New(port.Routes{"generate": {"anthropic", "openai"}})
	s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, busy), APIKey: "k"}))
	s.Register(openai.New(openai.Config{BaseURL: start(t, ok), Models: adapter.ModelMap{"*": "m"}}))
	s.Use(port.Telemetry{}, port.Backoff{Base: time.Millisecond, Max: 2})
	c := domain(t, s, nil, 0)
	resp, err := c.Generate(context.Background(), connect.NewRequest(&gatewayv1.GenerateRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Msg.GetProvider() != "openai" || len(busy.bodies) != 2 ||
		adapter.Text(resp.Msg.GetContent()) != "from openai" {
		t.Fatalf("provider %s after %d tries", resp.Msg.GetProvider(), len(busy.bodies))
	}
	s2 := port.New(port.Routes{"generate": {"anthropic"}})
	s2.Register(anthropic.New(anthropic.Config{BaseURL: start(t, busy), APIKey: "k"}))
	s2.Use(port.Backoff{Base: time.Millisecond, Max: 1})
	_, err = domain(t, s2, nil, 0).Generate(context.Background(), connect.NewRequest(&gatewayv1.GenerateRequest{}))
	if connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("an exhausted route is unavailable: %v", err)
	}
}

// TestBudgetAndSpend records cost per step and model, reports it, and refuses a call that could pass the cap: each
// costs $0.0002 and could cost a little over $0.001.
func TestBudgetAndSpend(t *testing.T) {
	up := &upstream{answer: claudeAnswer}
	s := port.New(nil)
	s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, up), APIKey: "k"}))
	ledger := &memoryLedger{}
	s.Use(port.Budget{Ledger: ledger, DefaultCap: 0.0013})
	c := domain(t, s, ledger, 0.0013)
	ctx := context.Background()
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "verify", RunId: "r1"}}
	for range 2 {
		if _, err := c.Generate(ctx, connect.NewRequest(req)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.Generate(ctx, connect.NewRequest(req))
	if connect.CodeOf(err) != connect.CodeResourceExhausted || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("third call: %v", err)
	}
	sp, err := c.Spend(ctx, connect.NewRequest(&gatewayv1.SpendRequest{RunId: "r1"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := sp.Msg.GetByStep()["verify"]; got < 0.00039 || got > 0.00041 || sp.Msg.GetCapUsd() != 0.0013 ||
		sp.Msg.GetByModel()["claude-haiku-5-5"] != got {
		t.Fatalf("spend %v", sp.Msg)
	}
	other, _ := c.Spend(ctx, connect.NewRequest(&gatewayv1.SpendRequest{RunId: "r2"}))
	if other.Msg.GetTotalUsd() != 0 {
		t.Fatalf("another run spent nothing: %v", other.Msg)
	}
}

// TestStreamThroughHandler streams events from the adapter to a Connect client.
func TestStreamThroughHandler(t *testing.T) {
	up := &upstream{answer: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":" +
		"\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":3}}}\n\nevent: content_block_start\ndata: {\"type\":" +
		"\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":" +
		"\"text_delta\",\"text\":\"Hi\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":" +
		"{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: " +
		"{\"type\":\"message_stop\"}\n\n"}
	s := port.New(nil)
	s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, up), APIKey: "k"}))
	st, err := domain(t, s, nil, 0).Stream(context.Background(), connect.NewRequest(&gatewayv1.GenerateRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var events []*gatewayv1.StreamEvent
	for st.Receive() {
		events = append(events, st.Msg())
	}
	if st.Err() != nil || len(events) != 2 || events[0].GetTextDelta() != "Hi" ||
		events[1].GetDone().GetStopReason() != "end_turn" {
		t.Fatalf("events %v err %v", events, st.Err())
	}
}

// TestBuildOffline registers only the hash embedder when nothing is configured, so core embeds offline, and
// a generate call has no provider.
func TestBuildOffline(t *testing.T) {
	d, err := Build(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := domain(t, d.Gateway, d.Ledger, d.Handler.Cap)
	ctx := context.Background()
	e, err := c.Embed(ctx, connect.NewRequest(&gatewayv1.EmbedRequest{Texts: []string{"Acme Corp", "acme corp"}}))
	if err != nil {
		t.Fatal(err)
	}
	if e.Msg.GetProvider() != hash.Name || e.Msg.GetModel() != "hash-ngram-v1-1024" ||
		len(e.Msg.GetVectors()[0].GetValues()) != 1024 {
		t.Fatalf("embed %v", e.Msg.GetModel())
	}
	if _, err := c.Generate(ctx, connect.NewRequest(&gatewayv1.GenerateRequest{})); connect.CodeOf(err) !=
		connect.CodeFailedPrecondition {
		t.Fatalf("no generator: %v", err)
	}
	p, _ := c.Providers(ctx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if len(p.Msg.GetProviders()) != 1 || p.Msg.GetProviders()[0].GetName() != hash.Name {
		t.Fatalf("providers %v", p.Msg)
	}
}

// TestDecideOverHTTPProvider decides with the generic JSON provider and rejects a choice outside the options.
func TestDecideOverHTTPProvider(t *testing.T) {
	up := &upstream{answer: `{"choice":"yes","scores":{"yes":0.9,"no":0.1},"rationale":"r",
		"usage":{"input_tokens":3,"output_tokens":1,"cost_usd":0.001}}`}
	s := port.New(nil)
	s.Register(httpjson.New("http", start(t, up), "tok"))
	c := domain(t, s, nil, 0)
	ctx := context.Background()
	d, err := c.Decide(ctx, connect.NewRequest(&gatewayv1.DecideRequest{Question: "q", Options: []string{"yes", "no"},
		Model: &commonv1.ModelSpec{Model: "my-model"}}))
	if err != nil || d.Msg.GetChoice() != "yes" || d.Msg.GetScores()["yes"] != 0.9 {
		t.Fatalf("%v %v", d, err)
	}
	if up.bodies[0]["model"] != "my-model" || up.bodies[0]["options"].([]any)[1] != "no" {
		t.Fatalf("body %v", up.bodies[0])
	}
	if _, err := c.Decide(ctx, connect.NewRequest(&gatewayv1.DecideRequest{Options: []string{"no"}})); err == nil {
		t.Fatal("a choice outside the options is an error")
	}
	if _, err := c.Decide(ctx, connect.NewRequest(&gatewayv1.DecideRequest{})); connect.CodeOf(err) !=
		connect.CodeInvalidArgument {
		t.Fatalf("no options: %v", err)
	}
}

// TestOwnProviders routes calls to a provider that the host brings, and refuses a second one of the same name.
func TestOwnProviders(t *testing.T) {
	d, err := Build(t.Context(), Options{Models: toEcho, Own: []port.Provider{echo{}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Gateway.Generate(t.Context(), &gatewayv1.GenerateRequest{})
	if err != nil || out.GetProvider() != "echo" {
		t.Errorf("answered by %q: %v", out.GetProvider(), err)
	}
	for _, taken := range []Options{{Own: []port.Provider{echo{}, echo{}}},
		{Own: []port.Provider{echo{}}, Models: config.Models{Providers: []config.Provider{
			{Name: "echo", Kind: config.HTTP, URL: "http://127.0.0.1:1"}}}}} {
		if _, err := Build(t.Context(), taken); err == nil || !strings.Contains(err.Error(), "two model providers") {
			t.Errorf("two providers of one name: %v", err)
		}
	}
}

// echo is a plug-in's provider: it repeats the last user text and decides for the first option.
type echo struct{}

// Info describes the provider.
func (echo) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "echo", Version: "1"}
}

// Generate repeats the last message's text.
func (echo) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	msgs := req.GetMessages()
	text := ""
	if len(msgs) > 0 {
		text = adapter.Text(msgs[len(msgs)-1].GetContent())
	}
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{adapter.TextPart(text)}, Provider: "echo",
		StopReason: "end_turn", Model: req.GetModel().GetModel()}, nil
}

// TestProviderServerPlugin serves a Go provider as a plug-in and routes generate and stream to it.
func TestProviderServerPlugin(t *testing.T) {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) { return ProviderHandler(echo{}, opts...) })
	hs := httptest.NewServer(srv.Mux)
	t.Cleanup(hs.Close)
	ctx := context.Background()
	p, err := port.DialPlugin(ctx, hs.Client(), hs.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) || p.Offers(gatewayv1.Capability_CAPABILITY_EMBED) {
		t.Fatalf("capabilities %v", p.Info())
	}
	s := port.New(nil)
	s.Register(p)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer"},
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{adapter.TextPart("ping")}}}}
	out, err := s.Generate(ctx, req)
	if err != nil || adapter.Text(out.GetContent()) != "ping" || out.GetModel() != "claude-haiku-5-5" {
		t.Fatalf("%v %v", out, err)
	}
	var done *gatewayv1.GenerateResponse
	err = s.Stream(ctx, req, func(ev *gatewayv1.StreamEvent) error {
		done = ev.GetDone()
		return nil
	})
	if err != nil || adapter.Text(done.GetContent()) != "ping" {
		t.Fatalf("stream %v %v", done, err)
	}
	if _, err := s.Embed(ctx, &gatewayv1.EmbedRequest{}); !errors.Is(err, port.ErrNoProvider) {
		t.Fatalf("the plug-in does not embed: %v", err)
	}
}

// TestDBLedger keeps spend in Postgres per scope and run.
func TestDBLedger(t *testing.T) {
	d := dbtest.Schema(t, store.Migrations(), Migrations())
	l := dbLedger{DB: d}
	a := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "default"})
	b := scope.With(context.Background(), scope.Scope{Tenant: "globex", Namespace: "default"})
	add := func(ctx context.Context, run, step, model string, cost float64) {
		call := &port.Call{Context: &gatewayv1.CallContext{RunId: run, Step: step}, Model: model, Provider: "anthropic",
			Usage: &gatewayv1.Usage{InputTokens: 10, OutputTokens: 2, CostUsd: cost}}
		if err := l.Add(ctx, call); err != nil {
			t.Fatal(err)
		}
	}
	add(a, "r1", "extract", "claude-haiku-5-5", 0.25)
	add(a, "r1", "judge", "claude-fable-5-2", 0.5)
	add(a, "r2", "extract", "claude-haiku-5-5", 1)
	add(b, "r1", "extract", "claude-haiku-5-5", 4)
	if got, err := l.Spent(a, "r1"); err != nil || got != 0.75 {
		t.Fatalf("run spend %v %v", got, err)
	}
	sp, err := l.Spend(a, "")
	if err != nil || sp.GetTotalUsd() != 1.75 || sp.GetByStep()["extract"] != 1.25 ||
		sp.GetByModel()["claude-fable-5-2"] != 0.5 {
		t.Fatalf("scope spend %v %v", sp, err)
	}
	want := Totals{Calls: 3, InputTokens: 30, OutputTokens: 6, CostUSD: 1.75}
	if got, err := l.Totals(a); err != nil || got != want {
		t.Fatalf("totals %v %v", got, err)
	}
	if got, _ := l.Spend(b, ""); got.GetTotalUsd() != 4 {
		t.Fatalf("other tenant %v", got)
	}
}

// TestCallsWithoutARunHaveTheirOwnCap checks that what runs spend does not use up the cap of calls that name no run,
// and that the report for the scope still counts everything.
func TestCallsWithoutARunHaveTheirOwnCap(t *testing.T) {
	ledgers := map[string]Ledger{"memory": &memoryLedger{},
		"database": dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations())}}
	for name, ledger := range ledgers {
		up := &upstream{answer: claudeAnswer}
		s := port.New(nil)
		s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, up), APIKey: "k"}))
		s.Use(port.Budget{Ledger: ledger, DefaultCap: 0.00225})
		c, ctx := domain(t, s, ledger, 0.00225), context.Background()
		call := func(cc *gatewayv1.CallContext) error {
			_, err := c.Generate(ctx, connect.NewRequest(&gatewayv1.GenerateRequest{Context: cc}))
			return err
		}
		for range 2 {
			if err := call(&gatewayv1.CallContext{Step: "extract", RunId: "r1", BudgetUsd: 5}); err != nil {
				t.Fatal(name, err)
			}
		}
		for range 2 {
			if err := call(&gatewayv1.CallContext{Step: "answer"}); err != nil {
				t.Fatalf("%s: the runs used up the cap of other calls: %v", name, err)
			}
		}
		if err := call(&gatewayv1.CallContext{Step: "answer"}); connect.CodeOf(err) != connect.CodeResourceExhausted {
			t.Fatalf("%s: over the cap: %v", name, err)
		}
		sp, err := c.Spend(ctx, connect.NewRequest(&gatewayv1.SpendRequest{}))
		if err != nil || sp.Msg.GetTotalUsd() < 0.00079 {
			t.Fatalf("%s: the scope's spend is %v %v", name, sp, err)
		}
	}
}

// brokenDB is a database with one table that takes no new rows.
type brokenDB struct {
	db.DB
	table *db.Table
}

// brokenTx is a transaction of a brokenDB.
type brokenTx struct {
	db.Tx
	table *db.Table
}

// InTx runs fn in a transaction that refuses inserts into the table.
func (d brokenDB) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return d.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, brokenTx{tx, d.table}) })
}

// Insert fails for the table.
func (x brokenTx) Insert(ctx context.Context, t *db.Table, cols []string, rows []db.Row) ([]db.Row, error) {
	if t == x.table {
		return nil, errors.New("disk full")
	}
	return x.Tx.Insert(ctx, t, cols, rows)
}

// toEcho sends every call to the provider echo.
var toEcho = config.Models{Routes: map[string][]string{"generate": {"echo"}}}

// TestAPaidAnswerOutlivesTheLedger returns the answer when its cost cannot be written down.
func TestAPaidAnswerOutlivesTheLedger(t *testing.T) {
	noSpend := brokenDB{dbtest.Schema(t, store.Migrations(), Migrations()), spend}
	d, err := Build(context.Background(), Options{DB: noSpend, Models: toEcho})
	if err != nil {
		t.Fatal(err)
	}
	d.Gateway.Register(echo{})
	out, err := d.Gateway.Generate(context.Background(), &gatewayv1.GenerateRequest{})
	if err != nil || out.GetProvider() != "echo" {
		t.Fatalf("the paid answer is lost: %v %v", out, err)
	}
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	l := &softLedger{Ledger: dbLedger{DB: brokenDB{dbtest.Schema(t, store.Migrations(), Migrations()), spend}}}
	if err := l.Add(context.Background(), &port.Call{}); err != nil || l.failed.Load() != 1 {
		t.Fatalf("%v, %d failures counted", err, l.failed.Load())
	}
	if n := mem.Total("argus.llm.ledger_errors", map[string]string{"op": "add"}); n != 1 {
		t.Errorf("reported %v failures, want 1", n)
	}
}

// TestACallerThatLeftIsStillCharged writes the cost down also when the caller's context has ended.
func TestACallerThatLeftIsStillCharged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw := dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations())}
	call := &port.Call{Context: &gatewayv1.CallContext{RunId: "r"}, Usage: &gatewayv1.Usage{CostUsd: 2}}
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	if err := (&softLedger{Ledger: raw}).Add(ctx, call); err != nil {
		t.Fatal(err)
	}
	if got, err := raw.Spent(context.Background(), "r"); err != nil || got != 2 {
		t.Fatalf("spent %v %v", got, err)
	}
	if len(mem.Points) != 1 || mem.Points[0].Name != "argus.tenant.llm_cost_usd" || mem.Points[0].Tags["tenant"] == "" {
		t.Errorf("reported %+v, want the tenant's spend", mem.Points)
	}
}

// TestABrokenStreamCostsMoney records the cost of a stream that broke off, from what the provider had said by then.
func TestABrokenStreamCostsMoney(t *testing.T) {
	up := &upstream{answer: "data: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\"," +
		"\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\ndata: {\"type\":\"content_block_start\"," +
		"\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\ndata: {\"type\":" +
		"\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello you\"}}\n\n"}
	s, ledger := port.New(nil), &memoryLedger{}
	s.Register(anthropic.New(anthropic.Config{BaseURL: start(t, up), APIKey: "k"}))
	s.Use(port.Budget{Ledger: ledger, DefaultCap: 1})
	err := s.Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if err == nil {
		t.Fatal("a cut stream is an error")
	}
	got, _ := ledger.Totals(context.Background())
	if got.Calls != 1 || got.InputTokens != 1000 || got.OutputTokens != 3 || got.CostUSD <= 0 {
		t.Fatalf("recorded %+v", got)
	}
}

// cutter is a plug-in's provider whose streams break off. It knows what they have used, or not.
type cutter struct {
	echo
	used *gatewayv1.Usage
}

// Stream sends some text and fails.
func (c cutter) Stream(_ context.Context, _ *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	text := &gatewayv1.StreamEvent_TextDelta{TextDelta: "Hello you"}
	if err := emit(&gatewayv1.StreamEvent{Event: text}); err != nil {
		return err
	}
	err := &port.Transient{Err: errors.New("overloaded")}
	if c.used == nil {
		return err
	}
	return &port.BrokenStream{Err: err, Usage: c.used}
}

// TestABrokenPluginStream breaks off the stream of a plug-in: the client gets the text and an error and no answer, and
// the ledger has the usage the plug-in reported, else an estimate at the price of the model.
func TestABrokenPluginStream(t *testing.T) {
	for name, c := range map[string]struct {
		used *gatewayv1.Usage
		want Totals
	}{
		"reported":  {&gatewayv1.Usage{InputTokens: 7, OutputTokens: 5, CostUsd: 0.25}, Totals{1, 7, 5, 0.25}},
		"estimated": {nil, Totals{1, 2, 3, (2*4.0 + 3*20.0) / 1e6}},
	} {
		srv := rpc.NewServer(nil)
		srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
			return ProviderHandler(cutter{used: c.used}, opts...)
		})
		hs := httptest.NewServer(srv.Mux)
		t.Cleanup(hs.Close)
		d, err := Build(context.Background(), Options{Models: toEcho})
		if err != nil {
			t.Fatal(err)
		}
		p, err := port.DialPlugin(context.Background(), hs.Client(), hs.URL)
		if err != nil {
			t.Fatal(err)
		}
		d.Gateway.Register(p)
		st, err := domain(t, d.Gateway, d.Ledger, 0).Stream(context.Background(), connect.NewRequest(
			&gatewayv1.GenerateRequest{System: "Be brief", Model: &commonv1.ModelSpec{Model: "strong"}}))
		if err != nil {
			t.Fatal(err)
		}
		var events []*gatewayv1.StreamEvent
		for st.Receive() {
			events = append(events, st.Msg())
		}
		if len(events) != 1 || events[0].GetTextDelta() == "" || connect.CodeOf(st.Err()) != connect.CodeUnavailable {
			t.Fatalf("%s: events %v, error %v", name, events, st.Err())
		}
		if got, _ := d.Ledger.Totals(context.Background()); got != c.want {
			t.Errorf("%s: recorded %+v, want %+v", name, got, c.want)
		}
	}
}

// TestTheCapWithoutARunIsMonthly forgets what calls without a run spent before this month, and nothing of a run.
func TestTheCapWithoutARunIsMonthly(t *testing.T) {
	if got := capStart("", time.Date(2026, 3, 1, 1, 0, 0, 0, time.FixedZone("", 2*3600))); !got.Equal(
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the month starts at %v", got)
	}
	ctx, old := context.Background(), capStart("", time.Now()).Add(-time.Second)
	memory, database := &memoryLedger{}, dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations())}
	for _, run := range []string{"", "r"} {
		memory.entries = append(memory.entries, entry{at: old, scope: scope.Default, run: run, cost: 4})
		err := database.DB.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Insert(ctx, spend, []string{"at", "run_id", "step", "model", "cost_usd"},
				[]db.Row{{"at": old, "run_id": run, "step": "", "model": "", "cost_usd": 4.0}})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, l := range map[string]Ledger{"memory": memory, "database": database} {
		for run, want := range map[string]float64{"": 1, "r": 5} {
			call := &port.Call{Context: &gatewayv1.CallContext{RunId: run}, Usage: &gatewayv1.Usage{CostUsd: 1}}
			if err := l.Add(ctx, call); err != nil {
				t.Fatal(err)
			}
			if got, err := l.Spent(ctx, run); err != nil || got != want {
				t.Errorf("%s, run %q: spent %v, want %v: %v", name, run, got, want, err)
			}
		}
		if all, err := l.Spend(ctx, ""); err != nil || all.GetTotalUsd() != 10 {
			t.Errorf("%s: the report forgot something: %v %v", name, all, err)
		}
	}
}
