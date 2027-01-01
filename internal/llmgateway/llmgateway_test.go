// Tests of what the ledgers set aside for calls under way: one cap for all processes that share a database, holds
// that end with their call or, when a process died, with their lease, and prices known before a call.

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
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Tests of the limiter: limits that hold for several processes, workspaces that do not hold each other up, pauses, and
// who may set a limit.

// scratch is an empty database with the domain's tables.
func scratch(t *testing.T) db.DB {
	t.Helper()
	return dbtest.Schema(t, Migrations()...)
}

// fixed makes the limits of an operator.
func fixed(t *testing.T, limits ...config.Limit) []rule {
	t.Helper()
	out, err := fixedRules(limits, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// from is a call of a workspace to a model of the provider p.
func from(tenant, model string) *llmgateway.Call {
	return &llmgateway.Call{Provider: "p", Model: model, Started: time.Now(), Context: &gatewayv1.CallContext{
		Scope: &commonv1.Scope{Tenant: tenant, Namespace: "main"}}}
}

// take asks for a turn within an hour.
func take(t *testing.T, l *Limiter, call *llmgateway.Call, want llmgateway.Want) llmgateway.Turn {
	t.Helper()
	if want.Within == 0 {
		want.Within = time.Hour
	}
	got, err := l.Take(context.Background(), call, want)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// about wants a wait of roughly so many seconds.
func about(t *testing.T, what string, got llmgateway.Turn, seconds float64) {
	t.Helper()
	if s := got.Wait.Seconds(); !got.Booked || s > seconds+0.1 || s < seconds-2 {
		t.Errorf("%s: %+v, want about %v seconds", what, got, seconds)
	}
}

// TestALimitHoldsAcrossProcesses books from two limiters at once that share only the database.
func TestALimitHoldsAcrossProcesses(t *testing.T) {
	d, rules := scratch(t), fixed(t, config.Limit{Provider: "p", Model: "m", RequestsPerMinute: 20})
	var mu sync.Mutex
	var wg sync.WaitGroup
	first, last := 0, time.Duration(0)
	for range 2 {
		l := &Limiter{DB: d, Fixed: rules}
		for range 20 {
			wg.Go(func() {
				got, err := l.Take(context.Background(), from("acme", "m"), llmgateway.Want{Within: time.Hour})
				mu.Lock()
				defer mu.Unlock()
				if err != nil || !got.Booked {
					t.Error(got, err)
				}
				if got.Wait < time.Minute-5*time.Second {
					first++
				}
				last = max(last, got.Wait)
			})
		}
	}
	wg.Wait()
	if first > 20 || last < time.Minute || last > 130*time.Second {
		t.Errorf("%d calls in the first minute, the last after %s", first, last)
	}
}

// TestAPauseHoldsForEverybody has a provider refuse a model. All wait for it, and the calls to others go on.
func TestAPauseHoldsForEverybody(t *testing.T) {
	d, ctx := scratch(t), context.Background()
	l, other := &Limiter{DB: d}, &Limiter{DB: d}
	for range 3 {
		if err := l.Refused(ctx, from("acme", "m"), 0); err != nil {
			t.Fatal(err)
		}
	}
	first := take(t, other, from("other", "m"), llmgateway.Want{})
	about(t, "refusals at the same time count once", first, 5)
	about(t, "one after the other", take(t, other, from("other", "m"), llmgateway.Want{}), 6)
	about(t, "another model", take(t, other, from("other", "n"), llmgateway.Want{}), 0)
	if got := take(t, other, from("other", "m"), llmgateway.Want{Moving: true}); got.Booked {
		t.Errorf("a call with another provider waits: %+v", got)
	}
	about(t, "still paused when its turn came", take(t, other, from("other", "m"), llmgateway.Want{After: &first}), 7)
	if err := l.Refused(ctx, from("acme", "m"), 40*time.Second); err != nil {
		t.Fatal(err)
	}
	about(t, "as long as the provider says", take(t, l, from("acme", "m"), llmgateway.Want{}), 40)
	shown, err := l.Show(ctx, scope.Default, nil)
	if err != nil || len(shown.GetPauses()) != 1 || shown.GetPauses()[0].GetModel() != "m" {
		t.Errorf("shows %v: %v", shown, err)
	}
}

// TestTokensAreLimited counts the prompt at first and the answer once it is there.
func TestTokensAreLimited(t *testing.T) {
	l := &Limiter{DB: scratch(t), Fixed: fixed(t, config.Limit{Model: "m", TokensPerMinute: 1000})}
	call := from("acme", "m")
	got := take(t, l, call, llmgateway.Want{Tokens: 100})
	about(t, "the first", got, 0)
	call.Turn = &got
	if err := l.Answered(context.Background(), call, 900); err != nil {
		t.Fatal(err)
	}
	about(t, "after a long answer", take(t, l, call, llmgateway.Want{Tokens: 1}), 61)
	about(t, "another model", take(t, l, from("acme", "n"), llmgateway.Want{Tokens: 100}), 0)
}

// owner is an authorizer that lets somebody manage one namespace, and not the workspace.
type owner struct{}

// Check allows what names a namespace.
func (owner) Check(_ context.Context, _ access.Principal, _ string, r access.Resource) (bool, string, error) {
	return r.Namespace != "", "only here", nil
}

// TestSetLimits sets limits through the handler, for a workspace and for a namespace, and reads them elsewhere.
func TestSetLimits(t *testing.T) {
	d, err := Build(context.Background(), Options{DB: scratch(t),
		Providers: []llmgateway.Provider{providers.NewHash(0)}, Models: config.Models{
			Limits: []config.Limit{{Provider: "hash", RequestsPerMinute: 9}}}})
	if err != nil {
		t.Fatal(err)
	}
	here := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "main"})
	next := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "next"})
	away := scope.With(context.Background(), scope.Scope{Tenant: "other", Namespace: "main"})
	set := func(ctx context.Context, reach gatewayv1.Reach, limits ...*gatewayv1.Limit) error {
		_, err := d.Handler.SetLimits(ctx, &gatewayv1.SetLimitsRequest{Reach: reach,
			Limits: limits})
		return err
	}
	count := func(what string, ctx context.Context, want int) {
		t.Helper()
		got, err := d.Handler.Limits(ctx, &gatewayv1.LimitsRequest{})
		if err != nil || len(got.GetLimits()) != want {
			t.Errorf("%s: %v %v, want %d limits", what, got, err, want)
		}
	}
	ns, limit := gatewayv1.Reach_REACH_NAMESPACE, &gatewayv1.Limit{RequestsPerMinute: 5}
	if err := errors.Join(set(here, 0, limit), set(here, ns, limit)); err != nil {
		t.Fatal(err)
	}
	count("the namespace", here, 3)
	count("its neighbour", next, 2)
	count("another workspace", away, 1)
	for name, err := range map[string]error{
		"no number":       set(here, 0, &gatewayv1.Limit{}),
		"no provider":     set(here, 0, &gatewayv1.Limit{Provider: "nobody", RequestsPerMinute: 1}),
		"twice":           set(here, 0, limit, limit),
		"below zero":      set(here, 0, &gatewayv1.Limit{RequestsPerMinute: -1}),
		"everybody":       set(here, gatewayv1.Reach_REACH_EVERYBODY, limit),
		"no right to all": set(access.WithAuthorizer(here, owner{}), 0, limit),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := set(access.WithAuthorizer(here, owner{}), ns, limit); err != nil {
		t.Error("the owner of a namespace was refused:", err)
	}
	if err := errors.Join(d.Erase(here, scope.Scope{Tenant: "acme", Namespace: "main"}),
		d.EraseTenant(here, "acme")); err != nil {
		t.Fatal(err)
	}
	count("after erasing", here, 1)
}

// TestFixedLimitsAreChecked refuses to start with a limit that cannot work.
func TestFixedLimitsAreChecked(t *testing.T) {
	_, err := Build(context.Background(), Options{Models: config.Models{Limits: []config.Limit{{Provider: "typo",
		RequestsPerMinute: 1}}}})
	if err == nil || !strings.Contains(err.Error(), "typo") {
		t.Error(err)
	}
}

// Tests of the LLM Gateway: model settings resolved per step and passed to the provider, routing with fallback
// after transient errors, the budget cap and the Spend call, streaming and decide through the Connect handler,
// the offline hash embedder, plug-ins written with providerServer, and the Postgres ledger.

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

// domain serves a service through the Connect handler and returns a client for it.
func domain(t *testing.T, s *llmgateway.Gateway, ledger Ledger,
	budget float64) llmgatewayv1connect.LLMGatewayServiceClient {
	t.Helper()
	h := &Handler{Gateway: s, Ledger: ledger, Cap: budget}
	srv := rpc.NewServer(nil)
	srv.Mount(h.Calls()...)
	hs := httptest.NewServer(srv.Mux)
	t.Cleanup(hs.Close)
	return llmgatewayv1connect.NewLLMGatewayServiceClient(hs.Client(), hs.URL)
}

// claude is a provider of kind anthropic with the models that are known, over a fake upstream.
func claude(t *testing.T, u *upstream) llmgateway.Provider {
	t.Helper()
	p, err := providers.Open(t.Context(), providers.Config{ProviderInfo: &gatewayv1.ProviderInfo{Name: "anthropic",
		Kind: config.Anthropic, Url: start(t, u)}, Key: providers.Fixed("k")})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestBudgetAndSpend records cost per step and model, reports it, and refuses a call that could pass the cap: each
// costs $0.0002 and could cost a little over $0.001.
func TestBudgetAndSpend(t *testing.T) {
	up := &upstream{answer: claudeAnswer}
	s := llmgateway.New(nil)
	s.Register(claude(t, up))
	ledger := &memoryLedger{}
	s.Use(llmgateway.Budget{Ledger: ledger, DefaultCap: 0.0013})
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

// TestBuildOffline registers only the hash embedder when nothing is configured, so core embeds offline, and
// a generate call has no provider.
func TestBuildOffline(t *testing.T) {
	d, err := Build(context.Background(), Options{Providers: []llmgateway.Provider{providers.NewHash(0)}})
	if err != nil {
		t.Fatal(err)
	}
	c := domain(t, d.Gateway, d.Ledger, d.Handler.Cap)
	ctx := context.Background()
	e, err := c.Embed(ctx, connect.NewRequest(&gatewayv1.EmbedRequest{Texts: []string{"Acme Corp", "acme corp"}}))
	if err != nil {
		t.Fatal(err)
	}
	if e.Msg.GetProvider() != llmgateway.HashProvider || e.Msg.GetModel() != "hash-ngram-v1-1024" ||
		len(e.Msg.GetVectors()[0].GetValues()) != 1024 {
		t.Fatalf("embed %v", e.Msg.GetModel())
	}
	if _, err := c.Generate(ctx, connect.NewRequest(&gatewayv1.GenerateRequest{})); connect.CodeOf(err) !=
		connect.CodeFailedPrecondition {
		t.Fatalf("no generator: %v", err)
	}
	p, _ := c.Providers(ctx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if len(p.Msg.GetProviders()) != 1 || p.Msg.GetProviders()[0].GetName() != llmgateway.HashProvider {
		t.Fatalf("providers %v", p.Msg)
	}
}

// TestDecideOverHTTPProvider decides with the generic JSON provider and rejects a choice outside the options.
func TestDecideOverHTTPProvider(t *testing.T) {
	up := &upstream{answer: `{"choice":"yes","scores":{"yes":0.9,"no":0.1},"rationale":"r",
		"usage":{"input_tokens":3,"output_tokens":1,"cost_usd":0.001}}`}
	s := llmgateway.New(nil)
	s.Register(providers.NewHTTPJSON(providers.Config{ProviderInfo: &gatewayv1.ProviderInfo{Url: start(t, up)},
		Key: providers.Fixed("tok")}))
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
	d, err := Build(t.Context(), Options{Models: toEcho, Providers: []llmgateway.Provider{echo{}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Gateway.Generate(t.Context(), &gatewayv1.GenerateRequest{})
	if err != nil || out.GetProvider() != "echo" {
		t.Errorf("answered by %q: %v", out.GetProvider(), err)
	}
	_, err = Build(t.Context(), Options{Providers: []llmgateway.Provider{echo{}, echo{}}})
	if err == nil || !strings.Contains(err.Error(), "two model providers") {
		t.Errorf("two providers of one name: %v", err)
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
		text = llmgateway.TextOf(msgs[len(msgs)-1].GetContent())
	}
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(text)}, Provider: "echo",
		StopReason: "end_turn", Model: req.GetModel().GetModel()}, nil
}

// TestProviderServerPlugin serves a Go provider as a plug-in and routes generate and stream to it.
func TestProviderServerPlugin(t *testing.T) {
	srv := rpc.NewServer(nil)
	srv.Mount(providers.Calls(echo{})...)
	hs := httptest.NewServer(srv.Mux)
	t.Cleanup(hs.Close)
	ctx := context.Background()
	p, err := llmgateway.DialPlugin(ctx, hs.Client(), hs.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) || p.Offers(gatewayv1.Capability_CAPABILITY_EMBED) {
		t.Fatalf("capabilities %v", p.Info())
	}
	s := llmgateway.New(nil)
	s.Register(p)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer"},
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{llmgateway.TextPart("ping")}}}}
	out, err := s.Generate(ctx, req)
	if err != nil || llmgateway.TextOf(out.GetContent()) != "ping" || out.GetModel() != "fast" {
		t.Fatalf("%v %v", out, err)
	}
	var done *gatewayv1.GenerateResponse
	err = s.Stream(ctx, req, func(ev *gatewayv1.StreamEvent) error {
		done = ev.GetDone()
		return nil
	})
	if err != nil || llmgateway.TextOf(done.GetContent()) != "ping" {
		t.Fatalf("stream %v %v", done, err)
	}
	if _, err := s.Embed(ctx, &gatewayv1.EmbedRequest{}); !errors.Is(err, llmgateway.ErrNoProvider) {
		t.Fatalf("the plug-in does not embed: %v", err)
	}
}

// TestCallsWithoutARunHaveTheirOwnCap checks that what runs spend does not use up the cap of calls that name no run,
// and that the report for the scope still counts everything.
func TestCallsWithoutARunHaveTheirOwnCap(t *testing.T) {
	ledgers := map[string]Ledger{"memory": &memoryLedger{},
		"database": dbLedger{DB: dbtest.Schema(t, Migrations()...)}}
	for name, ledger := range ledgers {
		up := &upstream{answer: claudeAnswer}
		s := llmgateway.New(nil)
		s.Register(claude(t, up))
		s.Use(llmgateway.Budget{Ledger: ledger, DefaultCap: 0.00225})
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

// TestTokensByStep counts what each step asked of a model in the scope, in memory and in the database.
func TestTokensByStep(t *testing.T) {
	for name, ledger := range map[string]Ledger{"memory": &memoryLedger{},
		"database": dbLedger{DB: dbtest.Schema(t, Migrations()...)}} {
		s := llmgateway.New(nil)
		s.Register(claude(t, &upstream{answer: claudeAnswer}))
		s.Use(llmgateway.Budget{Ledger: ledger, DefaultCap: 1})
		c, ctx := domain(t, s, ledger, 1), context.Background()
		for _, step := range []string{"verify", "answer", "verify"} {
			req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: step}}
			if _, err := c.Generate(ctx, connect.NewRequest(req)); err != nil {
				t.Fatal(name, err)
			}
		}
		of := func(since string) []*gatewayv1.StepTokens {
			got, err := c.Tokens(ctx, connect.NewRequest(&gatewayv1.TokensRequest{Since: since}))
			if err != nil {
				t.Fatal(name, err)
			}
			return got.Msg.GetSteps()
		}
		if got := of(""); len(got) != 2 || got[0].GetStep() != "answer" || got[1].GetCalls() != 2 ||
			got[1].GetInputTokens() != 2000 || got[1].GetOutputTokens() != 400 {
			t.Errorf("%s: %v", name, got)
		}
		if got := of("2999-01-01T00:00:00Z"); len(got) != 0 {
			t.Errorf("%s: calls of the future %v", name, got)
		}
		if _, err := c.Tokens(ctx, connect.NewRequest(&gatewayv1.TokensRequest{Since: "May"})); err == nil {
			t.Errorf("%s: May is no instant", name)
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
	noSpend := brokenDB{dbtest.Schema(t, Migrations()...), spend}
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
	l := &softLedger{Ledger: dbLedger{DB: brokenDB{dbtest.Schema(t, Migrations()...), spend}}}
	if err := l.Add(context.Background(), &llmgateway.Call{}); err != nil || l.failed.Load() != 1 {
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
	raw := dbLedger{DB: dbtest.Schema(t, Migrations()...)}
	call := &llmgateway.Call{Context: &gatewayv1.CallContext{RunId: "r"}, Usage: &gatewayv1.Usage{CostUsd: 2}}
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	if err := (&softLedger{Ledger: raw}).Add(ctx, call); err != nil {
		t.Fatal(err)
	}
	if got, err := raw.Spent(context.Background(), "r"); err != nil || got != 2 {
		t.Fatalf("spent %v %v", got, err)
	}
	if mem.Total("argus.tenant.llm_cost_usd", map[string]string{"tenant": "default"}) != 2 {
		t.Errorf("reported %+v, want the tenant's spend", mem.Points)
	}
}

// cutter is a plug-in's provider whose streams break off. It knows what they have used, or not.
type cutter struct {
	echo
	used *gatewayv1.Usage
}

// Info names its model and what that costs.
func (cutter) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "echo", Models: []*gatewayv1.Model{{Id: "m", InputUsd: 4, OutputUsd: 20}}}
}

// Stream sends some text and fails.
func (c cutter) Stream(_ context.Context, _ *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	text := &gatewayv1.StreamEvent_TextDelta{TextDelta: "Hello you"}
	if err := emit(&gatewayv1.StreamEvent{Event: text}); err != nil {
		return err
	}
	err := &llmgateway.Transient{Err: errors.New("overloaded")}
	if c.used == nil {
		return err
	}
	return &llmgateway.BrokenStream{Err: err, Usage: c.used}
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
		srv.Mount(providers.Calls(cutter{used: c.used})...)
		hs := httptest.NewServer(srv.Mux)
		t.Cleanup(hs.Close)
		d, err := Build(context.Background(), Options{Models: toEcho})
		if err != nil {
			t.Fatal(err)
		}
		p, err := llmgateway.DialPlugin(context.Background(), hs.Client(), hs.URL)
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

// asker is an authorizer that lets somebody do everything but manage settings.
type asker struct{}

// Check refuses one action.
func (asker) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	return action != access.SettingsManage, "only asking", nil
}

// pick is a choice for one step.
func pick(step string, spec *commonv1.ModelSpec) *commonv1.Models {
	return &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{step: spec}}
}

// desk is a gateway that people can register providers with, over the network.
type desk struct {
	*Domain
	t    *testing.T
	keys *secrets.Memory
}

// opened makes a desk with the providers of an operator, over a database when there is one.
func opened(t *testing.T, d db.DB, m config.Models) *desk {
	t.Helper()
	all, err := providers.Configured(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	dom, err := Build(t.Context(), Options{DB: d, Models: m, Providers: all, Open: func(ctx context.Context,
		info *gatewayv1.ProviderInfo, key func(context.Context) (string, error)) (llmgateway.Provider, error) {
		return providers.Open(ctx, providers.Config{ProviderInfo: info, Key: key})
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := &desk{Domain: dom, t: t, keys: &secrets.Memory{}}
	dom.KeepKeys(p.keys)
	was := kset.Current()
	kset.Install(&kset.Resolver{Deployment: &settingsv1.Settings{}})
	kset.InstallLLM(dom.Gateway)
	t.Cleanup(func() {
		kset.Install(was)
		kset.InstallLLM(nil)
		llmgateway.SetScopeModels(nil, nil)
	})
	return p
}

// client asks the gateway as somebody whose rights a check decides, as the workspace acme.
func (p *desk) client(who access.Authorizer) llmgatewayv1connect.LLMGatewayServiceClient {
	srv := rpc.NewServer(nil)
	srv.Authorize(who)
	srv.Mount(p.Handler.Calls()...)
	hs := httptest.NewServer(srv.Mux)
	p.t.Cleanup(hs.Close)
	return llmgatewayv1connect.NewLLMGatewayServiceClient(hs.Client(), hs.URL, rpc.ClientOptions()...)
}

// in is the context of a workspace.
func in(tenant string) context.Context {
	return scope.With(context.Background(), scope.Scope{Tenant: tenant, Namespace: "main"})
}

// put registers a provider in a workspace.
func (p *desk) put(tenant string, info *gatewayv1.ProviderInfo, key *string) (*gatewayv1.ProvidersResponse, error) {
	return p.Handler.PutProvider(in(tenant), &gatewayv1.PutProviderRequest{Provider: info, Key: key})
}

// account is a provider of kind anthropic at a fake upstream, which may use one model.
func account(name, url string) *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: name, Kind: config.Anthropic, Url: url,
		Models: []*gatewayv1.Model{{Id: "claude-haiku-5-5"}}}
}

// keyed is an upstream that answers and notes the key of each request. It refuses the busy one.
type keyed struct {
	mu   sync.Mutex
	keys []string
	busy string
}

// ServeHTTP answers.
func (k *keyed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key := r.Header.Get("X-Api-Key")
	k.keys = append(k.keys, key)
	if k.busy != "" && key == k.busy {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	_, _ = io.WriteString(w, claudeAnswer)
}

// asks makes calls for a workspace and says which provider answered, with which key.
func asks(t *testing.T, p *desk, up *keyed) func(tenant string) string {
	return func(tenant string) string {
		t.Helper()
		out, err := p.Gateway.Generate(in(tenant), &gatewayv1.GenerateRequest{})
		if err != nil {
			return err.Error()
		}
		return out.GetProvider() + " " + up.keys[len(up.keys)-1]
	}
}

// TestRegisteringWhileArgusRuns brings two accounts of one company and uses them. Another workspace has nothing
// of it, and nobody sees a key.
func TestRegisteringWhileArgusRuns(t *testing.T) {
	for name, d := range map[string]db.DB{"memory": nil, "database": scratch(t)} {
		t.Run(name, func(t *testing.T) {
			up := &keyed{}
			hs := httptest.NewServer(up)
			defer hs.Close()
			p := opened(t, d, config.Models{})
			ask := asks(t, p, up)
			first := account("batch", hs.URL)
			first.Models[0].InputUsd = 100
			if _, err := p.put("acme", first, new("key-1")); err != nil {
				t.Fatal(err)
			}
			got, err := p.put("acme", account("team", hs.URL), new("key-2"))
			if err != nil || len(got.Providers) != 3 {
				t.Fatal(got, err)
			}
			x := got.Providers[0]
			if x.Name != "batch" || !x.Own || !x.HasKey || x.Models[0].OutputUsd != 0.5 ||
				strings.Contains(got.String(), "key-1") {
				t.Errorf("what is shown: %v", x)
			}
			a, b := ask("acme"), ask("other")
			if a != "batch key-1" || !strings.Contains(b, "no provider") {
				t.Errorf("asked %s, and another workspace %s", a, b)
			}
			spent, err := p.Handler.Spend(in("acme"), &gatewayv1.SpendRequest{})
			if err != nil || spent.ByProvider["batch"] < 0.1 {
				t.Errorf("spent %v: %v", spent, err)
			}
		})
	}
}

// TestChangingWhileArgusRuns changes a registered account, its key and its address, and takes it away with its key.
func TestChangingWhileArgusRuns(t *testing.T) {
	for name, d := range map[string]db.DB{"memory": nil, "database": scratch(t)} {
		t.Run(name, func(t *testing.T) {
			up := &keyed{}
			hs := httptest.NewServer(up)
			defer hs.Close()
			p := opened(t, d, config.Models{})
			ask := asks(t, p, up)
			first := account("batch", hs.URL)
			if _, err := p.put("acme", first, new("key-1")); err != nil {
				t.Fatal(err)
			}
			first.RequestsPerMinute = 6000
			if _, err := p.put("acme", first, nil); err != nil || ask("acme") != "batch key-1" {
				t.Errorf("a change without the key lost it: %v", err)
			}
			if _, err := p.put("acme", first, new("key-3")); err != nil || ask("acme") != "batch key-3" {
				t.Errorf("a new key is not used: %v", err)
			}
			first.Url += "/moved"
			got, err := p.put("acme", first, nil)
			if err != nil || got.Providers[0].HasKey || ask("acme") != "batch " {
				t.Errorf("the key followed to another address: %v %v", got, err)
			}
			gone := &gatewayv1.DeleteProviderRequest{Name: "batch"}
			_, err = p.put("acme", first, new("key-4"))
			_, taken := p.Handler.DeleteProvider(in("acme"), gone)
			if err := errors.Join(err, taken); err != nil {
				t.Error(err)
			}
			if a := ask("acme"); !strings.Contains(a, "no provider") {
				t.Errorf("after it was taken away: %s", a)
			}
			if _, err := p.keys.Get(t.Context(), workspace("acme"), "llm/batch"); err == nil {
				t.Error("the key is still there")
			}
			if _, err = p.Handler.DeleteProvider(in("acme"), gone); connect.CodeOf(err) != connect.CodeNotFound {
				t.Errorf("taken away twice: %v", err)
			}
		})
	}
}

// TestEachAccountHasItsOwnLimit goes to the second account of the same company when the first has no room, by its
// registered limit and after a refusal, and never waits while there is one that can answer.
func TestEachAccountHasItsOwnLimit(t *testing.T) {
	up := &keyed{}
	hs := httptest.NewServer(up)
	defer hs.Close()
	p := opened(t, nil, config.Models{})
	small, large := account("a-small", hs.URL), account("b-large", hs.URL)
	small.RequestsPerMinute = 1
	for key, x := range map[string]*gatewayv1.ProviderInfo{"small": small, "large": large} {
		if _, err := p.put("acme", x, new(key)); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(want string) {
		t.Helper()
		started := time.Now()
		if _, err := p.Gateway.Generate(in("acme"), &gatewayv1.GenerateRequest{}); err != nil {
			t.Fatal(err)
		}
		if got := up.keys[len(up.keys)-1]; got != want || time.Since(started) > 2*time.Second {
			t.Errorf("asked with the key %s after %v, want %s", got, time.Since(started), want)
		}
	}
	ask("small")
	ask("large")
	small.RequestsPerMinute, up.busy = 0, "small"
	if _, err := p.put("acme", small, nil); err != nil {
		t.Fatal(err)
	}
	ask("large")
	before := len(up.keys)
	ask("large")
	if n := len(up.keys) - before; n != 1 {
		t.Errorf("the account that pauses was asked again: %v", up.keys)
	}
	shown, err := p.Handler.Limits(in("acme"), &gatewayv1.LimitsRequest{})
	if err != nil || len(shown.Pauses) != 1 || shown.Pauses[0].Provider != "a-small" {
		t.Errorf("shows %v: %v", shown, err)
	}
	if shown, err = p.Handler.Limits(in("other"), &gatewayv1.LimitsRequest{}); err != nil || len(shown.Pauses) != 0 {
		t.Errorf("another workspace sees %v: %v", shown, err)
	}
}

// TestLimitsOfAModel counts the calls to one registered model, whoever asks, and shows the limit to all of them.
func TestLimitsOfAModel(t *testing.T) {
	hs := httptest.NewServer(&keyed{})
	defer hs.Close()
	x := account("shared", hs.URL)
	x.Models = []*gatewayv1.Model{{Id: "claude-haiku-5-5", RequestsPerMinute: 1}, {Id: "claude-opus-5-5"}}
	p := opened(t, nil, config.Models{Providers: []config.Provider{{ProviderInfo: x, Key: "k"}}})
	ask := func(tenant, model string) error {
		ctx := llmgateway.WithPatience(in(tenant), time.Second)
		_, err := p.Gateway.Generate(ctx, &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: model}})
		return err
	}
	if err := errors.Join(ask("acme", "claude-haiku-5-5"), ask("other", "claude-opus-5-5")); err != nil {
		t.Fatal(err)
	}
	if err := ask("other", "claude-haiku-5-5"); !errors.Is(err, llmgateway.ErrLimited) {
		t.Errorf("the limit does not count everybody: %v", err)
	}
	shown, err := p.Handler.Limits(in("other"), &gatewayv1.LimitsRequest{})
	if err != nil || len(shown.Limits) != 1 || !shown.Limits[0].Fixed || shown.Limits[0].WaitSeconds < 30 ||
		shown.Limits[0].Limit.Model != "claude-haiku-5-5" {
		t.Errorf("shows %v: %v", shown, err)
	}
}

// TestWhatCannotBeRegistered refuses a name that the operator uses, vectors and what cannot work, and whoever may not
// manage the whole workspace.
func TestWhatCannotBeRegistered(t *testing.T) {
	p := opened(t, nil, config.Models{Providers: []config.Provider{{ProviderInfo: account("shared", "http://x.test")}}})
	vectors := &gatewayv1.ProviderInfo{Name: "v", Kind: config.OpenAI,
		Models: []*gatewayv1.Model{{Id: "e", Embeds: true}}}
	for want, x := range map[string]*gatewayv1.ProviderInfo{"the operator has": account("shared", "http://x.test"),
		"makes vectors": vectors, "no kind of provider": {Name: "x"},
		"not made of small letters": {Kind: config.OpenAI}} {
		_, err := p.put("acme", x, nil)
		if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	mine := &gatewayv1.PutProviderRequest{Provider: account("mine", "http://x.test")}
	if _, err := p.client(asker{}).PutProvider(t.Context(), connect.NewRequest(mine)); connect.CodeOf(err) !=
		connect.CodePermissionDenied {
		t.Errorf("somebody who may only ask: %v", err)
	}
	if _, err := p.Handler.PutProvider(access.WithAuthorizer(in("acme"), owner{}), mine); connect.CodeOf(err) !=
		connect.CodePermissionDenied {
		t.Errorf("the owner of a namespace: %v", err)
	}
	p.KeepKeys(nil)
	if _, err := p.put("acme", account("mine", "http://x.test"), new("k")); !errors.Is(err, errNoSecrets) {
		t.Errorf("a key that cannot be kept: %v", err)
	}
	got, err := p.client(asker{}).Providers(t.Context(), connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if err != nil || len(got.Msg.Providers) != 2 || got.Msg.Providers[1].Url != "" {
		t.Errorf("who may ask sees %v: %v", got, err)
	}
	if got.Msg.NoKeys == "" {
		t.Error("nobody hears that keys cannot be kept")
	}
}

// TestAWorkspaceTakesItsProvidersWithIt erases one workspace. Its providers and keys go, those of another stay.
func TestAWorkspaceTakesItsProvidersWithIt(t *testing.T) {
	p := opened(t, scratch(t), config.Models{})
	for _, tenant := range []string{"acme", "other"} {
		if _, err := p.put(tenant, account("mine", "http://x.test"), new("k")); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.EraseTenant(in("acme"), "acme"); err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[string]int{"acme": 0, "other": 1} {
		list, err := p.Registry.Of(t.Context(), tenant)
		_, gone := p.keys.Get(t.Context(), workspace(tenant), "llm/mine")
		if err != nil || len(list) != want || (gone == nil) != (want == 1) {
			t.Errorf("%s: %d providers, key %v, %v", tenant, len(list), gone, err)
		}
	}
}

// TestModelsOnOffer lists every registered model with the standard one first, and says what is known of it.
func TestModelsOnOffer(t *testing.T) {
	x := account("shared", "http://x.test")
	x.Models = []*gatewayv1.Model{{Id: "claude-opus-5-6"}, {Id: "claude-haiku-5-5", Name: "quick",
		StandsFor: []string{"fast"}}, {Id: "claude-haiku-5-5", Name: "quick-deep", Effort: "max"}}
	c := opened(t, nil, config.Models{Providers: []config.Provider{{ProviderInfo: x}}}).client(asker{})
	list := func(step string) []*gatewayv1.ModelChoice {
		t.Helper()
		got, err := c.Models(t.Context(), connect.NewRequest(&gatewayv1.ModelsRequest{Steps: []string{step}}))
		if err != nil {
			t.Fatal(err)
		}
		return got.Msg.GetSteps()[0].GetChoices()
	}
	var names []string
	for _, x := range list("answer") {
		names = append(names, x.Model)
	}
	if got := strings.Join(names, " "); got != "quick claude-opus-5-6 quick-deep" {
		t.Errorf("on offer: %s", got)
	}
	if x := list("answer")[0]; x.Kind != config.Anthropic || x.Id != "claude-haiku-5-5" || x.About.OutputUsd != 0.5 {
		t.Errorf("the first: %v", x)
	}
	all, err := c.Models(t.Context(), connect.NewRequest(&gatewayv1.ModelsRequest{}))
	if err != nil || len(all.Msg.GetSteps()) != len(kset.Steps()) {
		t.Fatalf("%d steps, %v", len(all.Msg.GetSteps()), err)
	}
	_, err = c.Models(t.Context(), connect.NewRequest(&gatewayv1.ModelsRequest{Steps: []string{"typo"}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("an unknown step: %v", err)
	}
	kset.Install(&kset.Resolver{Deployment: &settingsv1.Settings{Llm: &settingsv1.LLM{Off: new(true)}}})
	if got := list("answer"); len(got) != 0 {
		t.Errorf("models are off, and there is %v", got)
	}
}

// TestWhoMayChoose lets somebody without the right to manage settings pick a registered model, and nothing else.
func TestWhoMayChoose(t *testing.T) {
	x, y := account("first", "http://x.test"), account("second", "http://x.test")
	y.Models[0].Name = "big"
	two := []config.Provider{{ProviderInfo: x}, {ProviderInfo: y}}
	c := opened(t, nil, config.Models{Providers: two}).client(asker{})
	for name, x := range map[string]struct {
		models *commonv1.Models
		ok     bool
	}{
		"one on offer":     {pick("answer", &commonv1.ModelSpec{Provider: "second", Model: "big"}), true},
		"by its id":        {pick("answer", &commonv1.ModelSpec{Provider: "second", Model: "claude-haiku-5-5"}), true},
		"for every step":   {&commonv1.Models{All: &commonv1.ModelSpec{Provider: "second", Model: "big"}}, true},
		"not registered":   {pick("answer", &commonv1.ModelSpec{Model: "claude-fable-5-2"}), false},
		"of another one":   {pick("answer", &commonv1.ModelSpec{Provider: "first", Model: "big"}), false},
		"no such provider": {pick("answer", &commonv1.ModelSpec{Provider: "nobody", Model: "big"}), false},
		"how it runs": {pick("answer", &commonv1.ModelSpec{Provider: "second", Model: "big", MaxTokens: 90000}),
			false},
	} {
		ctx := kset.WithPicked(t.Context(), x.models)
		_, err := c.Providers(ctx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
		if x.ok && err != nil || !x.ok && connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
}
