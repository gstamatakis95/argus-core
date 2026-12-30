// Tests of what the ledgers set aside for calls under way: one cap for all processes that share a database, holds
// that end with their call or, when a process died, with their lease, and prices known before a call.

package llmgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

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
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// slow is a provider whose calls take a while. Each costs $0.30 and could cost $0.40.
type slow struct {
	echo
	calls atomic.Int64
}

// Generate answers after a while.
func (p *slow) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	p.calls.Add(1)
	time.Sleep(20 * time.Millisecond)
	return &gatewayv1.GenerateResponse{Provider: "echo", Usage: &gatewayv1.Usage{CostUsd: 0.3}}, nil
}

// Price gives every call the same.
func (*slow) Price(_ gatewayv1.Capability, _ string, u *gatewayv1.Usage) { u.CostUsd = 0.4 }

// TestTheCapHoldsAcrossProcesses runs calls of one run through two gateways that share only the ledger's data.
func TestTheCapHoldsAcrossProcesses(t *testing.T) {
	database, memory := dbLedger{DB: dbtest.Schema(t, Migrations()...)}, &memoryLedger{}
	for name, ledgers := range map[string][2]Ledger{"database": {database, dbLedger{DB: database.DB}},
		"memory": {memory, memory}} {
		p := &slow{}
		var refused atomic.Int64
		var wg sync.WaitGroup
		for _, l := range ledgers {
			s := llmgateway.New(nil)
			s.Register(p)
			s.Use(llmgateway.Budget{Ledger: &softLedger{Ledger: l}, DefaultCap: 1})
			for range 10 {
				wg.Go(func() {
					_, err := s.Generate(context.Background(), &gatewayv1.GenerateRequest{
						Context: &gatewayv1.CallContext{RunId: "r"}})
					if errors.Is(err, llmgateway.ErrBudget) {
						refused.Add(1)
					} else if err != nil {
						t.Error(name, err)
					}
				})
			}
		}
		wg.Wait()
		spent, err := ledgers[0].Spent(context.Background(), "r")
		if err != nil || p.calls.Load() != 3 || refused.Load() != 17 || math.Abs(spent-0.9) > 1e-9 {
			t.Errorf("%s: %d calls, %d refused, spent $%v: %v", name, p.calls.Load(), refused.Load(), spent, err)
		}
	}
}

// TestHoldsAreKeptApart sets money aside for one run. Other runs, scopes and calls without a run have their own.
func TestHoldsAreKeptApart(t *testing.T) {
	other, err := scope.New("other", "ns")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, l := range map[string]Ledger{"memory": &memoryLedger{},
		"database": dbLedger{DB: dbtest.Schema(t, Migrations()...)}} {
		take := func(ctx context.Context, run string) (*llmgateway.Call, llmgateway.Room) {
			call := &llmgateway.Call{Context: &gatewayv1.CallContext{RunId: run}}
			room, err := l.Reserve(ctx, call, 0.7, 1)
			if err != nil {
				t.Fatal(name, err)
			}
			return call, room
		}
		first, room := take(ctx, "r")
		if !room.OK || first.Hold == "" {
			t.Fatalf("%s: %+v", name, room)
		}
		if _, room := take(ctx, "r"); room.OK || room.Held != 0.7 || room.Spent != 0 {
			t.Errorf("%s: the same run got %+v", name, room)
		}
		for _, x := range []struct {
			ctx context.Context
			run string
		}{{ctx, "s"}, {ctx, ""}, {scope.With(ctx, other), "r"}} {
			if _, room := take(x.ctx, x.run); !room.OK || room.Held != 0 {
				t.Errorf("%s: run %q got %+v", name, x.run, room)
			}
		}
		if err := l.Release(ctx, first); err != nil {
			t.Fatal(name, err)
		}
		if _, room := take(ctx, "r"); !room.OK {
			t.Errorf("%s: after the release: %+v", name, room)
		}
	}
}

// TestAHoldOfADeadProcessEnds never settles a call. Its money is free once the lease is over.
func TestAHoldOfADeadProcessEnds(t *testing.T) {
	l := dbLedger{DB: dbtest.Schema(t, Migrations()...), Lease: 200 * time.Millisecond}
	ctx, cc := context.Background(), &gatewayv1.CallContext{RunId: "r"}
	if room, err := l.Reserve(ctx, &llmgateway.Call{Context: cc}, 0.7, 1); err != nil || !room.OK {
		t.Fatal(room, err)
	}
	if room, err := l.Reserve(ctx, &llmgateway.Call{Context: cc}, 0.7, 1); err != nil || room.OK {
		t.Fatal(room, err)
	}
	time.Sleep(250 * time.Millisecond)
	if room, err := l.Reserve(ctx, &llmgateway.Call{Context: cc}, 0.7, 1); err != nil || !room.OK || room.Held != 0 {
		t.Fatal(room, err)
	}
}

// TestNoCallWithoutItsHold refuses a call when the ledger cannot set its money aside.
func TestNoCallWithoutItsHold(t *testing.T) {
	p, s := &slow{}, llmgateway.New(nil)
	s.Register(p)
	s.Use(llmgateway.Budget{Ledger: &softLedger{Ledger: dbLedger{
		DB: brokenDB{dbtest.Schema(t, Migrations()...), hold}}}, DefaultCap: 1})
	if _, err := s.Generate(context.Background(), &gatewayv1.GenerateRequest{}); err == nil || p.calls.Load() != 0 {
		t.Fatalf("got %v after %d calls", err, p.calls.Load())
	}
}

// TestProvidersKnowTheirPrices prices a model by the name a request gives it, as each provider prices its answers.
func TestProvidersKnowTheirPrices(t *testing.T) {
	chat, embed := gatewayv1.Capability_CAPABILITY_GENERATE, gatewayv1.Capability_CAPABILITY_EMBED
	open := NewOpenAI(OpenAIConfig{EmbedModel: "small", Models: llmgateway.ModelMap{"*": "large"},
		Prices: llmgateway.Prices{"large": {Input: 3, Output: 7}, "small": {Input: 1}}})
	for name, c := range map[string]struct {
		p     llmgateway.Pricer
		of    gatewayv1.Capability
		model string
		want  float64
	}{
		"claude":         {NewAnthropic(AnthropicConfig{}), chat, "strong", 24},
		"unknown claude": {NewAnthropic(AnthropicConfig{}), chat, "claude-new", 48},
		"mapped":         {open, chat, "claude-haiku-5-5", 10},
		"embedding":      {open, embed, "claude-haiku-5-5", 1},
	} {
		u := &gatewayv1.Usage{InputTokens: 1e6, OutputTokens: 1e6}
		if c.p.Price(c.of, c.model, u); math.Abs(u.CostUsd-c.want) > 1e-9 {
			t.Errorf("%s: $%v, want $%v", name, u.CostUsd, c.want)
		}
	}
}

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

// TestAWorkspaceDoesNotHoldUpTheOthers fills the limit of one workspace. Another one goes on.
func TestAWorkspaceDoesNotHoldUpTheOthers(t *testing.T) {
	l := &Limiter{DB: scratch(t), Fixed: fixed(t, config.Limit{RequestsPerMinute: 1, EachWorkspace: true},
		config.Limit{Provider: "p", RequestsPerMinute: 1000})}
	about(t, "the first", take(t, l, from("acme", "m"), llmgateway.Want{}), 0)
	about(t, "the second", take(t, l, from("acme", "m"), llmgateway.Want{}), 61)
	about(t, "the third", take(t, l, from("acme", "m"), llmgateway.Want{}), 122)
	about(t, "another workspace", take(t, l, from("other", "m"), llmgateway.Want{}), 0)
	call := from("acme", "m")
	if got := take(t, l, call, llmgateway.Want{Within: time.Second}); got.Booked ||
		!strings.Contains(got.Why, "1 times") {
		t.Errorf("a turn after %s: %+v", got.Wait, got)
	}
	about(t, "what was not booked does not count", take(t, l, call, llmgateway.Want{}), 183)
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
	shown, err := l.Show(ctx, scope.Default)
	if err != nil || len(shown.GetPauses()) != 1 || shown.GetPauses()[0].GetModel() != "m" {
		t.Errorf("shows %v: %v", shown, err)
	}
}

// TestPausesGrow doubles the pause while a provider goes on refusing, and starts over after an answer.
func TestPausesGrow(t *testing.T) {
	l, ctx, call := &Limiter{DB: scratch(t)}, context.Background(), from("acme", "m")
	over := func() {
		err := l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Set(ctx, turn, nil, db.Row{"paused_until": time.Now(), "full_at": time.Now()})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []float64{5, 10, 20, 40, 60, 60} {
		if err := l.Refused(ctx, call, 0); err != nil {
			t.Fatal(err)
		}
		about(t, "a longer pause", take(t, l, call, llmgateway.Want{}), want)
		over()
	}
	got := take(t, l, call, llmgateway.Want{})
	call.Turn = &got
	if err := l.Answered(ctx, call, 0); err != nil {
		t.Fatal(err)
	}
	if err := l.Refused(ctx, call, 0); err != nil {
		t.Fatal(err)
	}
	about(t, "after an answer", take(t, l, call, llmgateway.Want{}), 5)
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
	d, err := Build(context.Background(), Options{DB: scratch(t), Models: config.Models{
		Limits: []config.Limit{{Provider: "hash", RequestsPerMinute: 9}}}})
	if err != nil {
		t.Fatal(err)
	}
	here := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "main"})
	next := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "next"})
	away := scope.With(context.Background(), scope.Scope{Tenant: "other", Namespace: "main"})
	set := func(ctx context.Context, reach gatewayv1.Reach, limits ...*gatewayv1.Limit) error {
		_, err := d.Handler.SetLimits(ctx, connect.NewRequest(&gatewayv1.SetLimitsRequest{Reach: reach,
			Limits: limits}))
		return err
	}
	count := func(what string, ctx context.Context, want int) {
		t.Helper()
		got, err := d.Handler.Limits(ctx, connect.NewRequest(&gatewayv1.LimitsRequest{}))
		if err != nil || len(got.Msg.GetLimits()) != want {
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

const openaiAnswer = `{"model":"m","choices":[{"message":{"role":"assistant","content":"from openai"},
"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`

// domain serves a service through the Connect handler and returns a client for it.
func domain(t *testing.T, s *llmgateway.Gateway, ledger Ledger,
	budget float64) llmgatewayv1connect.LLMGatewayServiceClient {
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
	s := llmgateway.New(nil)
	s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, up), APIKey: "k", Fallbacks: true}))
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
	llmgateway.SetScopeModels(func(context.Context, scope.Scope, string) *commonv1.ModelSpec {
		return &commonv1.ModelSpec{Model: "claude-opus-5-5"}
	}, nil)
	defer llmgateway.SetScopeModels(nil, nil)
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
	s := llmgateway.New(llmgateway.Routes{"generate": {"anthropic", "openai"}})
	s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, busy), APIKey: "k"}))
	s.Register(NewOpenAI(OpenAIConfig{BaseURL: start(t, ok), Models: llmgateway.ModelMap{"*": "m"}}))
	s.Use(llmgateway.Telemetry{}, llmgateway.Backoff{Base: time.Millisecond, Max: 2})
	c := domain(t, s, nil, 0)
	resp, err := c.Generate(context.Background(), connect.NewRequest(&gatewayv1.GenerateRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Msg.GetProvider() != "openai" || len(busy.bodies) != 2 ||
		llmgateway.TextOf(resp.Msg.GetContent()) != "from openai" {
		t.Fatalf("provider %s after %d tries", resp.Msg.GetProvider(), len(busy.bodies))
	}
	s2 := llmgateway.New(llmgateway.Routes{"generate": {"anthropic"}})
	s2.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, busy), APIKey: "k"}))
	s2.Use(llmgateway.Backoff{Base: time.Millisecond, Max: 1})
	_, err = domain(t, s2, nil, 0).Generate(context.Background(), connect.NewRequest(&gatewayv1.GenerateRequest{}))
	if connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("an exhausted route is unavailable: %v", err)
	}
}

// TestBudgetAndSpend records cost per step and model, reports it, and refuses a call that could pass the cap: each
// costs $0.0002 and could cost a little over $0.001.
func TestBudgetAndSpend(t *testing.T) {
	up := &upstream{answer: claudeAnswer}
	s := llmgateway.New(nil)
	s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, up), APIKey: "k"}))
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

// TestStreamThroughHandler streams events from the adapter to a Connect client.
func TestStreamThroughHandler(t *testing.T) {
	up := &upstream{answer: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":" +
		"\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":3}}}\n\nevent: content_block_start\ndata: {\"type\":" +
		"\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":" +
		"\"text_delta\",\"text\":\"Hi\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":" +
		"{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: " +
		"{\"type\":\"message_stop\"}\n\n"}
	s := llmgateway.New(nil)
	s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, up), APIKey: "k"}))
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
	if e.Msg.GetProvider() != HashName || e.Msg.GetModel() != "hash-ngram-v1-1024" ||
		len(e.Msg.GetVectors()[0].GetValues()) != 1024 {
		t.Fatalf("embed %v", e.Msg.GetModel())
	}
	if _, err := c.Generate(ctx, connect.NewRequest(&gatewayv1.GenerateRequest{})); connect.CodeOf(err) !=
		connect.CodeFailedPrecondition {
		t.Fatalf("no generator: %v", err)
	}
	p, _ := c.Providers(ctx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
	if len(p.Msg.GetProviders()) != 1 || p.Msg.GetProviders()[0].GetName() != HashName {
		t.Fatalf("providers %v", p.Msg)
	}
}

// TestDecideOverHTTPProvider decides with the generic JSON provider and rejects a choice outside the options.
func TestDecideOverHTTPProvider(t *testing.T) {
	up := &upstream{answer: `{"choice":"yes","scores":{"yes":0.9,"no":0.1},"rationale":"r",
		"usage":{"input_tokens":3,"output_tokens":1,"cost_usd":0.001}}`}
	s := llmgateway.New(nil)
	s.Register(NewHTTPJSON("http", start(t, up), "tok"))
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
	d, err := Build(t.Context(), Options{Models: toEcho, Own: []llmgateway.Provider{echo{}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Gateway.Generate(t.Context(), &gatewayv1.GenerateRequest{})
	if err != nil || out.GetProvider() != "echo" {
		t.Errorf("answered by %q: %v", out.GetProvider(), err)
	}
	for _, taken := range []Options{{Own: []llmgateway.Provider{echo{}, echo{}}},
		{Own: []llmgateway.Provider{echo{}}, Models: config.Models{Providers: []config.Provider{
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
		text = llmgateway.TextOf(msgs[len(msgs)-1].GetContent())
	}
	return &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(text)}, Provider: "echo",
		StopReason: "end_turn", Model: req.GetModel().GetModel()}, nil
}

// TestProviderServerPlugin serves a Go provider as a plug-in and routes generate and stream to it.
func TestProviderServerPlugin(t *testing.T) {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) { return ProviderHandler(echo{}, opts...) })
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
	if err != nil || llmgateway.TextOf(out.GetContent()) != "ping" || out.GetModel() != "claude-haiku-5-5" {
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

// TestDBLedger keeps spend in Postgres per scope and run.
func TestDBLedger(t *testing.T) {
	d := dbtest.Schema(t, Migrations()...)
	l := dbLedger{DB: d}
	a := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "default"})
	b := scope.With(context.Background(), scope.Scope{Tenant: "globex", Namespace: "default"})
	add := func(ctx context.Context, run, step, model string, cost float64) {
		call := &llmgateway.Call{Context: &gatewayv1.CallContext{RunId: run, Step: step}, Model: model,
			Provider: "anthropic",
			Usage:    &gatewayv1.Usage{InputTokens: 10, OutputTokens: 2, CostUsd: cost}}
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
		"database": dbLedger{DB: dbtest.Schema(t, Migrations()...)}}
	for name, ledger := range ledgers {
		up := &upstream{answer: claudeAnswer}
		s := llmgateway.New(nil)
		s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, up), APIKey: "k"}))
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

// TestABrokenStreamCostsMoney records the cost of a stream that broke off, from what the provider had said by then.
func TestABrokenStreamCostsMoney(t *testing.T) {
	up := &upstream{answer: "data: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\"," +
		"\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\ndata: {\"type\":\"content_block_start\"," +
		"\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\ndata: {\"type\":" +
		"\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello you\"}}\n\n"}
	s, ledger := llmgateway.New(nil), &memoryLedger{}
	s.Register(NewAnthropic(AnthropicConfig{BaseURL: start(t, up), APIKey: "k"}))
	s.Use(llmgateway.Budget{Ledger: ledger, DefaultCap: 1})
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
		srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
			return ProviderHandler(cutter{used: c.used}, opts...)
		})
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

// TestTheCapWithoutARunIsMonthly forgets what calls without a run spent before this month, and nothing of a run.
func TestTheCapWithoutARunIsMonthly(t *testing.T) {
	if got := capStart("", time.Date(2026, 3, 1, 1, 0, 0, 0, time.FixedZone("", 2*3600))); !got.Equal(
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the month starts at %v", got)
	}
	ctx, old := context.Background(), capStart("", time.Now()).Add(-time.Second)
	memory, database := &memoryLedger{}, dbLedger{DB: dbtest.Schema(t, Migrations()...)}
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
			call := &llmgateway.Call{Context: &gatewayv1.CallContext{RunId: run}, Usage: &gatewayv1.Usage{CostUsd: 1}}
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

// Tests of the Anthropic adapter against a fake Messages API: request fields from the model spec, tools, structured
// output, the refusal fallback, streaming, transient errors and cost.

// fakeAPI records each request and answers with a fixed status, headers and body.
type fakeAPI struct {
	status  int
	header  map[string]string
	answer  string
	bodies  []map[string]any
	headers []http.Header
}

// ServeHTTP records the request and answers.
func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.bodies = append(f.bodies, body)
	f.headers = append(f.headers, r.Header.Clone())
	for k, v := range f.header {
		w.Header().Set(k, v)
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.answer)
}

// serve starts a fake API and a provider pointed at it.
func serve(t *testing.T, f *fakeAPI) *Anthropic {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewAnthropic(AnthropicConfig{BaseURL: srv.URL, APIKey: "test-key", Fallbacks: true, Client: srv.Client()})
}

const toolAnswer = `{"id":"msg_01","type":"message","role":"assistant","model":"claude-haiku-5-5",
"content":[{"type":"thinking","thinking":"","signature":"x"},{"type":"text","text":"Looking it up."},
{"type":"tool_use","id":"toolu_01","name":"search","input":{"query":"Acme plan","limit":3}}],
"stop_reason":"tool_use","stop_sequence":null,
"usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":500,"cache_creation_input_tokens":100}}`

// schema is a small output schema.
func schema(t *testing.T) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(map[string]any{"type": "object", "properties": map[string]any{
		"verdict": map[string]any{"type": "string"}}, "required": []any{"verdict"}, "additionalProperties": false})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSpecMapsOntoRequest checks model, effort, thinking budget, max tokens, temperature, system caching and tools.
func TestSpecMapsOntoRequest(t *testing.T) {
	f := &fakeAPI{answer: toolAnswer}
	p := serve(t, f)
	req := &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5", Effort: "high", MaxTokens: 1234,
			Temperature: new(0.3), ThinkingBudgetTokens: 2048},
		System:   "You extract knowledge",
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{llmgateway.TextPart("hi")}}},
		Tools:    []*gatewayv1.Tool{{Name: "search", Description: "Search the graph", InputSchema: schema(t)}},
		Stop:     []string{"END"},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"model": "claude-haiku-5-5", "max_tokens": 1234, "temperature": 0.3, "output_config.effort": "high",
		"thinking.type": "enabled", "thinking.budget_tokens": 2048, "system.0.text": "You extract knowledge",
		"system.0.cache_control.type": "ephemeral", "tools.0.name": "search", "tools.0.input_schema.type": "object",
		"stop_sequences.0": "END", "fallbacks": porttest.Absent,
	})
	if h := f.headers[0]; h.Get("x-api-key") != "test-key" || h.Get("anthropic-version") != "2023-06-01" ||
		h.Get("anthropic-beta") != "" {
		t.Fatalf("headers %v", h)
	}
	checkToolAnswer(t, resp)
}

// checkToolAnswer checks the answer to toolAnswer: the tool use, the cache tokens and the cost.
func checkToolAnswer(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[1].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "toolu_01" ||
		use.GetInput().GetFields()["limit"].GetNumberValue() != 3 || len(resp.GetContent()) != 2 {
		t.Fatalf("response %v", resp)
	}
	want := (1000*0.10 + 500*0.10*0.1 + 100*0.10*1.25 + 200*0.50) / 1e6
	if u := resp.GetUsage(); u.GetCacheReadTokens() != 500 || u.GetCacheWriteTokens() != 100 ||
		math.Abs(u.GetCostUsd()-want) > 1e-12 {
		t.Fatalf("usage %v, want cost %v", u, want)
	}
}

// TestDefaultsSendOnlyWhatIsSet mirrors the first version's request: no temperature, thinking or tool choice by
// default.
func TestDefaultsSendOnlyWhatIsSet(t *testing.T) {
	f := &fakeAPI{answer: toolAnswer}
	p := serve(t, f)
	_, err := p.Generate(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "fast"}})
	if err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	for _, k := range []string{"temperature", "thinking", "tool_choice", "fallbacks", "output_config", "system"} {
		if _, ok := b[k]; ok {
			t.Errorf("%s sent by default: %v", k, b)
		}
	}
	if b["model"] != "claude-haiku-5-5" || b["max_tokens"] != 4096.0 {
		t.Fatalf("alias or default max tokens: %v", b)
	}
}

// TestStructuredOutputAndFallback checks the json_schema format, the parsed answer, and that Opus asks for the
// server-side refusal fallback as the first version's backend does.
func TestStructuredOutputAndFallback(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-opus-5-5","content":[{"type":"text","text":"{\"verdict\":\"same\"}"}],
		"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`}
	p := serve(t, f)
	resp, err := p.Generate(context.Background(), &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "strong", Effort: "medium"}, OutputSchema: schema(t)})
	if err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	format := b["output_config"].(map[string]any)["format"].(map[string]any)
	if format["type"] != "json_schema" || format["schema"].(map[string]any)["required"] == nil {
		t.Fatalf("format %v", format)
	}
	if b["fallbacks"] != "default" || f.headers[0].Get("anthropic-beta") != fallbackBeta {
		t.Fatalf("fallback %v %v", b["fallbacks"], f.headers[0])
	}
	if resp.GetStructured().GetFields()["verdict"].GetStringValue() != "same" {
		t.Fatalf("structured %v", resp)
	}
	if want := (10*4.0 + 5*20.0) / 1e6; math.Abs(resp.GetUsage().GetCostUsd()-want) > 1e-12 {
		t.Fatalf("cost %v want %v", resp.GetUsage().GetCostUsd(), want)
	}
	_, _ = p.Generate(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "strong",
		Options: map[string]string{"fallbacks": "off"}}})
	if f.bodies[1]["fallbacks"] != nil {
		t.Fatal("fallbacks=off is honoured")
	}
}

// TestRefusalHasNoStructuredAnswer drops the structured answer of a refusal, as the first version returns None.
func TestRefusalHasNoStructuredAnswer(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-haiku-5-5","content":[{"type":"text","text":"{}"}],
		"stop_reason":"refusal","usage":{"input_tokens":1,"output_tokens":1}}`}
	resp, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{OutputSchema: schema(t),
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil || resp.GetStructured() != nil || resp.GetStopReason() != "refusal" {
		t.Fatalf("%v %v", resp, err)
	}
}

// TestTransientErrors marks 429 and 529 transient with the upstream's Retry-After, 400 is not transient.
func TestTransientErrors(t *testing.T) {
	cases := []struct {
		status    int
		transient bool
		wait      time.Duration
	}{{429, true, 7 * time.Second}, {529, true, 0}, {400, false, 0}}
	for _, c := range cases {
		f := &fakeAPI{status: c.status, answer: `{"type":"error","error":{"type":"x","message":"y"}}`}
		if c.wait > 0 {
			f.header = map[string]string{"Retry-After": "7"}
		}
		_, err := serve(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
		var tr *llmgateway.Transient
		if errors.As(err, &tr) != c.transient || (c.transient && tr.RetryAfter != c.wait) {
			t.Fatalf("status %d: %v", c.status, err)
		}
	}
}

// TestUnknownModelCostsTheMost assumes the most expensive price for an unknown model, as the first version does.
func TestUnknownModelCostsTheMost(t *testing.T) {
	u := &gatewayv1.Usage{InputTokens: 1e6}
	llmgateway.ClaudePrices.Cost("claude-future-9", u, true)
	if u.GetCostUsd() != 8.0 {
		t.Fatalf("cost %v", u.GetCostUsd())
	}
}

// sse is a recorded-shape stream of the Messages API: text, a tool use with partial JSON, the final usage.
var sse = events(
	"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model`+
		`":"claude-haiku-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_to`+
		`kens":1,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}}`,
	"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	"ping", `{"type": "ping"}`,
	"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
	"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}`,
	"content_block_stop", `{"type":"content_block_stop","index":0}`,
	"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_9",`+
		`"name":"search","input":{}}}`,
	"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+
		`"{\"query\": \"Ac"}}`,
	"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+
		`"me\"}"}}`,
	"content_block_stop", `{"type":"content_block_stop","index":1}`,
	"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"`+
		`output_tokens":42}}`,
	"message_stop", `{"type":"message_stop"}`,
)

// events writes name and data pairs as server-sent events.
func events(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		b.WriteString("event: " + pairs[i] + "\ndata: " + pairs[i+1] + "\n\n")
	}
	return b.String()
}

// TestStream folds server-sent events into deltas, a tool use and the whole answer.
func TestStream(t *testing.T) {
	f := &fakeAPI{answer: sse, header: map[string]string{"Content-Type": "text/event-stream"}}
	p := serve(t, f)
	var deltas []string
	var uses []*gatewayv1.ToolUse
	var done *gatewayv1.GenerateResponse
	err := p.Stream(context.Background(), &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "fast"}},
		func(ev *gatewayv1.StreamEvent) error {
			switch {
			case ev.GetTextDelta() != "":
				deltas = append(deltas, ev.GetTextDelta())
			case ev.GetToolUse() != nil:
				uses = append(uses, ev.GetToolUse())
			case ev.GetDone() != nil:
				done = ev.GetDone()
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["stream"] != true || len(deltas) != 2 || len(uses) != 1 ||
		uses[0].GetInput().GetFields()["query"].GetStringValue() != "Acme" {
		t.Fatalf("deltas %v uses %v", deltas, uses)
	}
	if llmgateway.TextOf(done.GetContent()) != "Hello world" || done.GetStopReason() != "tool_use" {
		t.Fatalf("done %v", done)
	}
	paidInFull(t, done.GetUsage())
}

// paidInFull wants the usage that sse reports, with its price.
func paidInFull(t *testing.T, u *gatewayv1.Usage) {
	t.Helper()
	if u.GetOutputTokens() != 42 || u.GetInputTokens() != 25 || u.GetCacheReadTokens() != 10 || u.GetCostUsd() <= 0 {
		t.Fatalf("usage %v", u)
	}
}

// TestStreamOverloaded turns an error event into a transient error.
func TestStreamOverloaded(t *testing.T) {
	f := &fakeAPI{answer: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"," +
		"\"message\":\"Overloaded\"}}\n\n"}
	err := serve(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if _, ok := errors.AsType[*llmgateway.Transient](err); !ok {
		t.Fatalf("want transient, got %v", err)
	}
}

// TestDecide answers a decision through structured output.
func TestDecide(t *testing.T) {
	f := &fakeAPI{answer: `{"model":"claude-haiku-5-5","content":[{"type":"text",
		"text":"{\"choice\":\"no\",\"rationale\":\"the text says otherwise\"}"}],"stop_reason":"end_turn",
		"usage":{"input_tokens":3,"output_tokens":4}}`}
	d, err := serve(t, f).Decide(context.Background(), &gatewayv1.DecideRequest{Question: "Is it so?",
		Options: []string{"yes", "no"}, OptionsHelp: map[string]string{"yes": "it is"}, Input: "It is not.",
		Model: &commonv1.ModelSpec{Model: "fast", Effort: "low"}})
	if err != nil || d.GetChoice() != "no" || d.GetRationale() == "" || d.GetProvider() != AnthropicName {
		t.Fatalf("%v %v", d, err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"output_config.format.schema.properties.choice.enum": []any{"yes", "no"}})
}

// TestStreamCutReportsUsage says what a stream cost that broke off: the tokens reported by then, and an estimate of
// the text that was not counted yet.
func TestStreamCutReportsUsage(t *testing.T) {
	before, _, _ := strings.Cut(sse, "event: message_stop")
	before0, _, _ := strings.Cut(sse, "event: message_delta")
	for name, c := range map[string]struct {
		body string
		out  int32
	}{"before the final count": {before0, 9}, "after it": {before, 42}} {
		err := serve(t, &fakeAPI{answer: c.body}).Stream(context.Background(), &gatewayv1.GenerateRequest{},
			porttest.NoAnswer(t))
		if _, ok := errors.AsType[*llmgateway.Transient](err); !ok {
			t.Errorf("%s: want transient, got %v", name, err)
		}
		u := porttest.Used(err)
		if u.GetInputTokens() != 25 || u.GetCacheReadTokens() != 10 || u.GetOutputTokens() != c.out ||
			u.GetCostUsd() <= 0 {
			t.Errorf("%s: %v", name, u)
		}
	}
}

// Test of the name under which an index keeps the vectors of an OpenAI-compatible server.

// TestEmbedsWith names the model of the server when the settings name none, and theirs when they do.
func TestEmbedsWith(t *testing.T) {
	s := llmgateway.New(nil)
	s.Register(NewOpenAI(OpenAIConfig{Name: "local", BaseURL: "http://127.0.0.1:1", EmbedModel: "bge-m3"}))
	for asked, want := range map[string]string{"": "bge-m3", "other": "other"} {
		p, m := s.EmbedsWith(t.Context(), &commonv1.ModelSpec{Model: asked})
		if p != "local" || m != want {
			t.Errorf("%q: %s %s", asked, p, m)
		}
	}
}

// Tests of the OpenAI-compatible adapter against a fake server: request fields, tool calls and tool results,
// structured output, streaming with tool call fragments, embeddings and transient errors.

// fakeServer answers each path with a fixed status and body, and records requests.
type fakeServer struct {
	status  int
	answers map[string]string
	paths   []string
	bodies  []map[string]any
	auth    []string
}

// ServeHTTP records the request and answers.
func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.paths, f.bodies, f.auth = append(f.paths, r.URL.Path), append(f.bodies, body),
		append(f.auth, r.Header.Get("Authorization"))
	if f.status != 0 {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.answers[r.URL.Path])
}

// openaiServe starts a fake server and a provider on it.
func openaiServe(t *testing.T, f *fakeServer) *OpenAI {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", APIKey: "k", SendEffort: true, Client: srv.Client(),
		Models: llmgateway.ModelMap{"*": "local-model"},
		Prices: llmgateway.Prices{"local-model": {Input: 1, Output: 2}}})
}

const toolCompletion = `{"id":"chatcmpl-1","object":"chat.completion","model":"local-model","choices":[{"index":0,
"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",
"function":{"name":"search","arguments":"{\"query\":\"Acme\"}"}}]},"finish_reason":"tool_calls"}],
"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":40}}}`

// TestRequestAndToolCalls maps the spec and the conversation, and reads a tool call and cached tokens.
func TestRequestAndToolCalls(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": toolCompletion}}
	p := openaiServe(t, f)
	input, _ := structpb.NewStruct(map[string]any{"query": "x"})
	req := &gatewayv1.GenerateRequest{
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5", Effort: "high", MaxTokens: 500,
			Temperature: proto.Float64(0)},
		System: "Be brief.",
		Messages: []*gatewayv1.Message{
			{Role: "user", Content: []*gatewayv1.ContentPart{llmgateway.TextPart("Find Acme")}},
			{Role: "assistant", Content: []*gatewayv1.ContentPart{llmgateway.ToolUsePart("call_0", "search", input)}},
			{Role: "user", Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolResult{
				ToolResult: &gatewayv1.ToolResult{ToolUseId: "call_0", Content: "nothing"}}}}},
		},
		Tools: []*gatewayv1.Tool{{Name: "search", Description: "Search"}},
	}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	porttest.Expect(t, f.bodies[0], map[string]any{
		"model": "local-model", "max_tokens": 500, "reasoning_effort": "high", "temperature": 0.0,
		"messages.0.role": "system", "messages.1.content": "Find Acme", "messages.2.tool_calls.0.id": "call_0",
		"messages.3.role": "tool", "messages.3.tool_call_id": "call_0", "tools.0.function.name": "search",
		"tools.0.function.parameters.type": "object",
	})
	if f.auth[0] != "Bearer k" {
		t.Fatalf("auth %q", f.auth[0])
	}
	checkToolCall(t, resp)
}

// checkToolCall checks the answer to toolCompletion: the tool use, cached tokens and cost.
func checkToolCall(t *testing.T, resp *gatewayv1.GenerateResponse) {
	t.Helper()
	use := resp.GetContent()[0].GetToolUse()
	if resp.GetStopReason() != "tool_use" || use.GetId() != "call_1" ||
		use.GetInput().GetFields()["query"].GetStringValue() != "Acme" {
		t.Fatalf("response %v", resp)
	}
	u := resp.GetUsage()
	if u.GetInputTokens() != 60 || u.GetCacheReadTokens() != 40 ||
		u.GetCostUsd() != (60*1+40*1*0.1+20*2)/1e6 {
		t.Fatalf("usage %v", u)
	}
}

// TestStructuredOutput sends a json_schema response format and parses the answer.
func TestStructuredOutput(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": `{"model":"local-model","choices":[{
		"message":{"role":"assistant","content":"{\"choice\":\"yes\",\"rationale\":\"r\"}"},"finish_reason":"stop"}]}`}}
	p := openaiServe(t, f)
	d, err := p.Decide(context.Background(), &gatewayv1.DecideRequest{Options: []string{"yes", "no"}, Question: "?"})
	if err != nil || d.GetChoice() != "yes" {
		t.Fatalf("%v %v", d, err)
	}
	rf := f.bodies[0]["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["strict"] != true || js["schema"] == nil {
		t.Fatalf("response_format %v", rf)
	}
	if _, ok := f.bodies[0]["reasoning_effort"]; ok {
		t.Fatal("no effort is sent when the spec has none")
	}
}

// TestReportedCost takes the cost a server reports before the one from the price table, whole and streamed.
func TestReportedCost(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.0123}`
	const whole = `{"model":"local-model","choices":[{"message":{"content":"Hi"},"finish_reason":"stop"}],` +
		usage + `}`
	const streamed = `data: {"model":"local-model","choices":[{"delta":{"content":"Hi"},"finish_reason":"stop"}],` +
		usage + "}\n\ndata: [DONE]\n\n"
	req := &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "x"}}
	resp, err := openaiServe(t, &fakeServer{answers: map[string]string{"/v1/chat/completions": whole}}).
		Generate(context.Background(), req)
	if err != nil || resp.GetUsage().GetCostUsd() != 0.0123 {
		t.Fatalf("whole: %v, %v", resp.GetUsage(), err)
	}
	var done *gatewayv1.GenerateResponse
	err = openaiServe(t, &fakeServer{answers: map[string]string{"/v1/chat/completions": streamed}}).
		Stream(context.Background(), req, func(ev *gatewayv1.StreamEvent) error {
			if d := ev.GetDone(); d != nil {
				done = d
			}
			return nil
		})
	if err != nil || done.GetUsage().GetCostUsd() != 0.0123 {
		t.Fatalf("streamed: %v, %v", done.GetUsage(), err)
	}
}

// streamBody is a recorded-shape chat completions stream: text, a tool call in fragments, then usage.
var streamBody = chunks(
	`{"model":"local-model","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}`+
		`]}`,
	`{"model":"local-model","choices":[{"index":0,"delta":{"content":"lo"}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_7","type":"function","`+
		`function":{"name":"search","arguments":"{\"q\":"}}]}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}`+
		`}]}}]}`,
	`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`,
	`[DONE]`,
)

// chunks writes each piece of data as a server-sent event.
func chunks(data ...string) string {
	var b strings.Builder
	for _, d := range data {
		b.WriteString("data: " + d + "\n\n")
	}
	return b.String()
}

// TestOpenaiStream folds chunks into deltas, a tool use and the whole answer with its usage.
func TestOpenaiStream(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": streamBody}}
	var deltas string
	var done *gatewayv1.GenerateResponse
	var use *gatewayv1.ToolUse
	err := openaiServe(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{}, func(
		ev *gatewayv1.StreamEvent) error {
		deltas += ev.GetTextDelta()
		if ev.GetToolUse() != nil {
			use = ev.GetToolUse()
		}
		if ev.GetDone() != nil {
			done = ev.GetDone()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["stream"] != true || f.bodies[0]["stream_options"].(map[string]any)["include_usage"] != true {
		t.Fatalf("body %v", f.bodies[0])
	}
	if deltas != "Hello" || use.GetInput().GetFields()["q"].GetStringValue() != "x" ||
		done.GetStopReason() != "tool_use" || done.GetUsage().GetOutputTokens() != 6 {
		t.Fatalf("deltas %q use %v done %v", deltas, use, done)
	}
}

// TestEmbed embeds with the configured model when the spec names a chat model, keeping the server's order.
func TestEmbed(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/embeddings": `{"object":"list","model":"embedder","data":[
		{"object":"embedding","index":1,"embedding":[0,1]},{"object":"embedding","index":0,"embedding":[1,0]}],
		"usage":{"prompt_tokens":4,"total_tokens":4}}`}}
	p := openaiServe(t, f)
	p.cfg.Models = nil
	p.cfg.EmbedModel = "embedder"
	out, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a", "b"},
		Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["model"] != "embedder" || out.GetVectors()[0].GetValues()[0] != 1 ||
		out.GetUsage().GetInputTokens() != 4 {
		t.Fatalf("%v %v", f.bodies[0], out)
	}
}

// TestRateLimited is transient with the server's Retry-After.
func TestRateLimited(t *testing.T) {
	f := &fakeServer{status: 429, answers: map[string]string{}}
	_, err := openaiServe(t, f).Generate(context.Background(), &gatewayv1.GenerateRequest{})
	var tr *llmgateway.Transient
	if !errors.As(err, &tr) || tr.RetryAfter != 3*time.Second {
		t.Fatalf("%v", err)
	}
}

// TestEmbedIgnoresChatEntries embeds with the embedding model when the map sends chat calls to another one.
func TestEmbedIgnoresChatEntries(t *testing.T) {
	for _, models := range []llmgateway.ModelMap{{"claude-haiku-5-5": "gpt-4o-mini"}, {"*": "gpt-4o-mini"}} {
		f := &fakeServer{answers: map[string]string{"/v1/embeddings": `{"data":[{"index":0,"embedding":[1]}]}`}}
		p := openaiServe(t, f)
		p.cfg.Models, p.cfg.EmbedModel = models, "embedder"
		_, err := p.Embed(context.Background(), &gatewayv1.EmbedRequest{Texts: []string{"a"},
			Model: &commonv1.ModelSpec{Model: "claude-haiku-5-5"}})
		if err != nil || f.bodies[0]["model"] != "embedder" {
			t.Errorf("%s: %v %v", models, f.bodies[0], err)
		}
	}
}

// TestStreamCut fails for a stream that ends early or carries an error, and says what it has cost by then.
func TestStreamCut(t *testing.T) {
	const half = `{"model":"local-model","choices":[{"delta":{"content":"half an ans"}}]}`
	const usage = `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`
	cases := []struct {
		name      string
		body      string
		transient bool
		in, out   int32
	}{
		{"cut", chunks(half), true, 2, 3},
		{"cut after the usage", chunks(half, usage), true, 12, 6},
		{"error", chunks(half, `{"error":{"message":"overloaded","code":502}}`), true, 2, 3},
		{"error as text", chunks(half, `{"error":"overloaded"}`), true, 2, 3},
		{"refused", chunks(half, `{"error":{"message":"bad","type":"invalid_request_error"}}`), false, 2, 3},
		{"unreadable", chunks(half, `{`), false, 2, 3},
		{"error at once", chunks(`{"error":{"message":"overloaded"}}`), true, 0, 0},
		{"nothing", "", true, 0, 0},
	}
	req := &gatewayv1.GenerateRequest{System: "Be brief"}
	for _, c := range cases {
		f := &fakeServer{answers: map[string]string{"/v1/chat/completions": c.body}}
		err := openaiServe(t, f).Stream(context.Background(), req, porttest.NoAnswer(t))
		var tr *llmgateway.Transient
		if err == nil || errors.As(err, &tr) != c.transient {
			t.Errorf("%s: %v", c.name, err)
		}
		u := porttest.Used(err)
		if u.GetInputTokens() != c.in || u.GetOutputTokens() != c.out || (c.in > 0) != (u.GetCostUsd() > 0) {
			t.Errorf("%s: usage %v", c.name, u)
		}
	}
}

// TestStreamWithoutDone accepts a stream that gave a finish reason and then just ended.
func TestStreamWithoutDone(t *testing.T) {
	f := &fakeServer{answers: map[string]string{"/v1/chat/completions": chunks(
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"error":null}`)}}
	err := openaiServe(t, f).Stream(context.Background(), &gatewayv1.GenerateRequest{},
		func(*gatewayv1.StreamEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}

// asker is an authorizer that lets somebody do everything but manage settings.
type asker struct{}

// Check refuses one action.
func (asker) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	return action != access.SettingsManage, "only asking", nil
}

// choosing serves a gateway with two providers whose settings are own, to somebody who may ask and not manage.
func choosing(t *testing.T, own *settingsv1.LLM) llmgatewayv1connect.LLMGatewayServiceClient {
	t.Helper()
	d, err := Build(t.Context(), Options{Models: config.Models{Routes: map[string][]string{"generate": {"anthropic",
		"router"}}, Prices: map[string][2]float64{"big/one": {3, 9}}, Providers: []config.Provider{
		{Kind: config.Anthropic, URL: "http://127.0.0.1:1", Key: "k"},
		{Name: "router", Kind: config.OpenAI, URL: "http://127.0.0.1:1", EmbedModel: "vectors",
			Models: map[string]string{"big": "big/one", "vectors": "vectors", "fast": "small/one"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	was := kset.Current()
	kset.Install(&kset.Resolver{Deployment: &settingsv1.Settings{Llm: own}})
	kset.InstallLLM(d.Gateway)
	t.Cleanup(func() {
		kset.Install(was)
		kset.InstallLLM(nil)
		llmgateway.SetScopeModels(nil, nil)
	})
	srv := rpc.NewServer(nil)
	srv.Authorize(asker{})
	srv.Mount(d.Mount)
	hs := httptest.NewServer(srv.Mux)
	t.Cleanup(hs.Close)
	return llmgatewayv1connect.NewLLMGatewayServiceClient(hs.Client(), hs.URL, rpc.ClientOptions()...)
}

// ids are the models that a step offers, as their providers call them.
func ids(ctx context.Context, t *testing.T, c llmgatewayv1connect.LLMGatewayServiceClient, step string) string {
	t.Helper()
	got, err := c.Models(ctx, connect.NewRequest(&gatewayv1.ModelsRequest{Steps: []string{step}}))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range got.Msg.GetSteps()[0].GetChoices() {
		out = append(out, x.Provider+":"+x.Id)
	}
	return strings.Join(out, " ")
}

// TestModelsOnOffer lists every model of the route with the standard one first, and only what the settings list when
// they do.
func TestModelsOnOffer(t *testing.T) {
	c := choosing(t, &settingsv1.LLM{})
	got := ids(t.Context(), t, c, "answer")
	if !strings.HasPrefix(got, "anthropic:claude-haiku-5-5 ") || !strings.Contains(got, "anthropic:claude-opus-5-6") ||
		!strings.HasSuffix(got, " router:big/one") || strings.Contains(got, "vectors") ||
		strings.Contains(got, "small/one") {
		t.Errorf("all: %s", got)
	}
	all, err := c.Models(t.Context(), connect.NewRequest(&gatewayv1.ModelsRequest{}))
	if err != nil || len(all.Msg.GetSteps()) != len(kset.Steps()) {
		t.Fatalf("%d steps, %v", len(all.Msg.GetSteps()), err)
	}
	last := all.Msg.GetSteps()[0].GetChoices()
	if x := last[len(last)-1]; x.Model != "big" || x.InputUsd != 3 || x.OutputUsd != 9 {
		t.Errorf("the price: %v", x)
	}
	_, err = c.Models(t.Context(), connect.NewRequest(&gatewayv1.ModelsRequest{Steps: []string{"typo"}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("an unknown step: %v", err)
	}
	c = choosing(t, &settingsv1.LLM{Choices: []*commonv1.ModelSpec{{Provider: "router", Model: "big"},
		{Model: "claude-opus-5-6"}, {Provider: "nobody", Model: "x"}}})
	if got := ids(t.Context(), t, c, "answer"); got !=
		"anthropic:claude-haiku-5-5 router:big/one anthropic:claude-opus-5-6" {
		t.Errorf("listed: %s", got)
	}
	c = choosing(t, &settingsv1.LLM{Off: new(true)})
	if got := ids(t.Context(), t, c, "answer"); got != "" {
		t.Errorf("models are off, and there is %s", got)
	}
}

// TestWhoMayChoose lets somebody without the right to manage settings pick what is on offer, and nothing else.
func TestWhoMayChoose(t *testing.T) {
	c := choosing(t, &settingsv1.LLM{Choices: []*commonv1.ModelSpec{{Provider: "router", Model: "big"}}})
	for name, x := range map[string]struct {
		models *commonv1.Models
		ok     bool
	}{
		"one on offer":     {pick("answer", &commonv1.ModelSpec{Provider: "router", Model: "big"}), true},
		"by its own name":  {pick("answer", &commonv1.ModelSpec{Provider: "router", Model: "big/one"}), true},
		"the standard":     {pick("answer", &commonv1.ModelSpec{Model: "claude-haiku-5-5"}), true},
		"for every step":   {&commonv1.Models{All: &commonv1.ModelSpec{Provider: "router", Model: "big"}}, true},
		"another one":      {pick("answer", &commonv1.ModelSpec{Model: "claude-fable-5-2"}), false},
		"another provider": {pick("answer", &commonv1.ModelSpec{Provider: "router"}), false},
		"no such provider": {pick("answer", &commonv1.ModelSpec{Provider: "nobody", Model: "big"}), false},
		"how it runs": {pick("answer", &commonv1.ModelSpec{Provider: "router", Model: "big", MaxTokens: 90000}),
			false},
	} {
		ctx := kset.WithPicked(t.Context(), x.models)
		_, err := c.Providers(ctx, connect.NewRequest(&gatewayv1.ProvidersRequest{}))
		if x.ok && err != nil || !x.ok && connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	mine := kset.WithPicked(t.Context(), pick("answer", &commonv1.ModelSpec{Provider: "router", Model: "big"}))
	if got := ids(mine, t, c, "answer"); !strings.HasPrefix(got, "anthropic:claude-haiku-5-5") {
		t.Errorf("what a request picked became the standard: %s", got)
	}
}

// pick is a choice for one step.
func pick(step string, spec *commonv1.ModelSpec) *commonv1.Models {
	return &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{step: spec}}
}
