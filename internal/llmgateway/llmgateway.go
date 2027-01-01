// Package llmgateway is the LLM Gateway: the argus.llmgateway.v1.LLMGatewayService handler that every other domain
// calls, on top of the port's service (ports/llmgateway) with its routes, hooks, retries and fallback. It keeps the
// spend ledger the rate limits and the providers that workspaces register. It gets the operator's providers
// ready made and knows no kind of them. Every call's settings are resolved with llmgateway.Resolve: built-in defaults
// per step, then the deployment's, the tenant's and the request's. The registered model fills in the rest.
package llmgateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Handler serves LLMGatewayService.
type Handler struct {
	Gateway  *llmgateway.Gateway
	Ledger   Ledger
	Limiter  *Limiter
	Registry *Registry
	Cap      float64
}

// The access actions of LLMGatewayService: a call names its own prompt, provider and budget, so it needs the right to
// manage settings. People who ask reach a model through the domains, which make their calls inside the process. What is
// configured and what was spent is workspace.read.

// Calls are the procedures that the domain serves, each with the right it takes.
func (h *Handler) Calls() []rpc.Mount {
	manage, see := access.SettingsManage, access.WorkspaceRead
	return []rpc.Mount{
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceGenerateProcedure, manage, h.Generate),
		rpc.Stream(llmgatewayv1connect.LLMGatewayServiceStreamProcedure, manage, h.Stream),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceEmbedProcedure, manage, h.Embed),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceDecideProcedure, manage, h.Decide),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceProvidersProcedure, see, h.Providers),
		rpc.Call(llmgatewayv1connect.LLMGatewayServicePutProviderProcedure, manage, h.PutProvider),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceDeleteProviderProcedure, manage, h.DeleteProvider),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceModelsProcedure, see, h.Models),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceSpendProcedure, see, h.Spend),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceTokensProcedure, see, h.Tokens),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceLimitsProcedure, see, h.Limits),
		rpc.Call(llmgatewayv1connect.LLMGatewayServiceSetLimitsProcedure, manage, h.SetLimits),
	}
}

// Generate answers a chat request.
func (h *Handler) Generate(ctx context.Context, m *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	req := proto.Clone(m).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Generate(ctx, req)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Stream answers a chat request as a stream of events.
func (h *Handler) Stream(ctx context.Context, m *gatewayv1.GenerateRequest,
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	req := proto.Clone(m).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	return llmgateway.CodeOf(h.Gateway.Stream(ctx, req, st.Send))
}

// Embed turns texts into vectors.
func (h *Handler) Embed(ctx context.Context, m *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	req := proto.Clone(m).(*gatewayv1.EmbedRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Embed(ctx, req)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Decide picks one of a closed set of options.
func (h *Handler) Decide(ctx context.Context, m *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	if len(m.GetOptions()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("decide needs at least one option"))
	}
	req := proto.Clone(m).(*gatewayv1.DecideRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Decide(ctx, req)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Providers lists the registered providers with their models, and the operator's routes.
func (h *Handler) Providers(ctx context.Context, m *gatewayv1.ProvidersRequest) (*gatewayv1.ProvidersResponse, error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	out, err := h.Gateway.Providers(ctx)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	if h.Registry != nil {
		if why := secrets.Usable(h.Registry.Secrets); why != nil {
			out.NoKeys = why.Error()
		}
	}
	return out, nil
}

// Models lists what a person may choose from for each step.
func (h *Handler) Models(ctx context.Context, m *gatewayv1.ModelsRequest) (*gatewayv1.ModelsResponse, error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	steps, known := m.GetSteps(), kset.Steps()
	if len(steps) == 0 {
		steps = known
	}
	out := &gatewayv1.ModelsResponse{}
	for _, step := range steps {
		if !slices.Contains(known, step) {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown step %q (known: %v)", step,
				known))
		}
		x := &gatewayv1.StepModels{Step: step, WhyNone: kset.WhyOff(ctx, step), Choices: kset.Choices(ctx, step)}
		if len(x.Choices) > 0 {
			x.Standard = x.Choices[0]
		}
		out.Steps = append(out.Steps, x)
	}
	return out, nil
}

// Spend reports the spend of a run, or of the caller's scope when no run is named.
func (h *Handler) Spend(ctx context.Context, m *gatewayv1.SpendRequest) (*gatewayv1.SpendResponse, error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	if h.Ledger == nil {
		return &gatewayv1.SpendResponse{CapUsd: h.Cap}, nil
	}
	out, err := h.Ledger.Spend(ctx, m.GetRunId())
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	out.CapUsd = h.Cap
	return out, nil
}

// Tokens reports what each step asked of models in the caller's scope.
func (h *Handler) Tokens(ctx context.Context, m *gatewayv1.TokensRequest) (*gatewayv1.TokensResponse, error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	since := capStart("", time.Now())
	if m.GetSince() != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, m.GetSince()); err != nil {
			return nil, fault.Invalid("since is an instant such as 2027-01-01T00:00:00Z, not %q", m.GetSince())
		}
	}
	out := &gatewayv1.TokensResponse{Since: since.UTC().Format(time.RFC3339)}
	if h.Ledger == nil {
		return out, nil
	}
	by, err := h.Ledger.Tokens(ctx, since)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	for _, step := range slices.Sorted(maps.Keys(by)) {
		t := by[step]
		out.Steps = append(out.Steps, &gatewayv1.StepTokens{Step: step, Calls: t.Calls, InputTokens: t.InputTokens,
			OutputTokens: t.OutputTokens})
	}
	return out, nil
}

// withScope puts the call's scope on both the context and the call context: the context's scope (set by the
// interceptor) wins, else the request's.
func withScope(ctx context.Context, cc *gatewayv1.CallContext) (context.Context, *gatewayv1.CallContext) {
	s := scopeOf(ctx, cc)
	if cc == nil {
		cc = &gatewayv1.CallContext{}
	}
	cc.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	return scope.With(ctx, s), cc
}

// The spend ledger behind the budget hook and the Spend call: in memory for a single process, or in the database so a
// cap holds across runs and processes. Spend is kept per scope. For the Spend report a run id of "" means all of the
// scope's spend, for the budget cap it means this month's calls that named no run.

// Schema is the domain's Postgres schema.
const Schema = "llm"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema, with scope_wall() before them.
func Migrations() []fs.FS {
	return []fs.FS{store.Wall(), store.Files(migrationFiles)}
}

// Ledger is a spend ledger that can also report spend.
type Ledger interface {
	llmgateway.Ledger
	Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error)
	Totals(ctx context.Context) (Totals, error)
	// Tokens sums the scope's calls since a moment by step, without their cost.
	Tokens(ctx context.Context, since time.Time) (map[string]Totals, error)
}

// Totals are the answered calls of a scope, with their tokens and cost.
type Totals struct {
	Calls        int64
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
}

// scopeOf returns the scope of a call: the context's, else the call context's, else the default.
func scopeOf(ctx context.Context, cc *gatewayv1.CallContext) scope.Scope {
	if s, ok := scope.From(ctx); ok {
		return s
	}
	if s, err := scope.New(cc.GetScope().GetTenant(), cc.GetScope().GetNamespace()); err == nil {
		return s
	}
	return scope.Default
}

// capStart is since when spend counts toward the budget cap of a run. All of a run's spend does. The calls that name no
// run never end, so for them the cap is one of each calendar month in UTC.
func capStart(runID string, now time.Time) time.Time {
	if runID != "" {
		return time.Time{}
	}
	now = now.UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// entry is one paid call in memory.
type entry struct {
	at       time.Time
	scope    scope.Scope
	run      string
	step     string
	model    string
	provider string
	cost     float64
	in       int64
	cached   int64
	out      int64
}

// memoryLedger keeps spend in memory.
type memoryLedger struct {
	mu      sync.Mutex
	entries []entry
	holds   llmgateway.Holds[runKey]
}

// runKey names a run in its scope.
type runKey struct {
	scope scope.Scope
	run   string
}

// keyOf is the run a call belongs to.
func keyOf(ctx context.Context, cc *gatewayv1.CallContext) runKey {
	return runKey{scope: scopeOf(ctx, cc), run: cc.GetRunId()}
}

// Spent returns a run's spend in the context's scope, that of this month's calls without a run when runID is "".
func (m *memoryLedger) Spent(ctx context.Context, runID string) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spent(runKey{scope: scopeOf(ctx, nil), run: runID}), nil
}

// spent sums what counts toward the cap of a run. The caller holds the lock.
func (m *memoryLedger) spent(k runKey) float64 {
	total, since := 0.0, capStart(k.run, time.Now())
	for _, e := range m.entries {
		if e.scope == k.scope && e.run == k.run && !e.at.Before(since) {
			total += e.cost
		}
	}
	return total
}

// Reserve sets a call's share aside when it fits.
func (m *memoryLedger) Reserve(ctx context.Context, call *llmgateway.Call, usd, limit float64) (llmgateway.Room,
	error) {
	k := keyOf(ctx, call.Context)
	m.mu.Lock()
	defer m.mu.Unlock()
	room := llmgateway.Room{Spent: m.spent(k), Held: m.holds.Sum(k)}.Fits(usd, limit)
	if room.OK && usd > 0 {
		call.Hold = m.holds.Take(k, usd)
	}
	return room, nil
}

// Release ends a call's hold.
func (m *memoryLedger) Release(ctx context.Context, call *llmgateway.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds.End(keyOf(ctx, call.Context), call.Hold)
	return nil
}

// Add records a call's cost and ends its hold.
func (m *memoryLedger) Add(ctx context.Context, call *llmgateway.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, entry{at: time.Now(), scope: scopeOf(ctx, call.Context), run: call.Context.GetRunId(),
		step: call.Context.GetStep(), model: call.Model, provider: call.Provider, cost: call.Usage.GetCostUsd(),
		cached: int64(call.Usage.GetCacheReadTokens() + call.Usage.GetCacheWriteTokens()),
		in:     int64(call.Usage.GetInputTokens()), out: int64(call.Usage.GetOutputTokens())})
	m.holds.End(keyOf(ctx, call.Context), call.Hold)
	return nil
}

// Spend sums a run's spend, or the scope's when runID is "", by step, by model and by provider.
func (m *memoryLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
	s := scopeOf(ctx, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{},
		ByProvider: map[string]float64{}}
	for _, e := range m.entries {
		if e.scope != s || (runID != "" && e.run != runID) {
			continue
		}
		out.TotalUsd += e.cost
		out.ByStep[e.step] += e.cost
		out.ByModel[e.model] += e.cost
		out.ByProvider[e.provider] += e.cost
	}
	return out, nil
}

// Tokens sums the scope's calls since a moment by step.
func (m *memoryLedger) Tokens(ctx context.Context, since time.Time) (map[string]Totals, error) {
	s, out := scopeOf(ctx, nil), map[string]Totals{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if e.scope == s && !e.at.Before(since) {
			t := out[e.step]
			out[e.step] = Totals{Calls: t.Calls + 1, InputTokens: t.InputTokens + e.in + e.cached,
				OutputTokens: t.OutputTokens + e.out}
		}
	}
	return out, nil
}

// Totals sums the scope's calls.
func (m *memoryLedger) Totals(ctx context.Context) (Totals, error) {
	s := scopeOf(ctx, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	var t Totals
	for _, e := range m.entries {
		if e.scope == s {
			t.Calls, t.InputTokens, t.OutputTokens = t.Calls+1, t.InputTokens+e.in, t.OutputTokens+e.out
			t.CostUSD += e.cost
		}
	}
	return t, nil
}

// spend is the ledger's table.
var spend = &db.Table{Name: "spend", Key: "id", Serial: true, Index: []string{"run_id"}, Columns: []db.Column{
	{Name: "id", Type: db.Integer}, {Name: "at", Type: db.Time}, {Name: "run_id"}, {Name: "step"}, {Name: "provider"},
	{Name: "model"}, {Name: "input_tokens", Type: db.Integer}, {Name: "output_tokens", Type: db.Integer},
	{Name: "cache_read_tokens", Type: db.Integer}, {Name: "cache_write_tokens", Type: db.Integer},
	{Name: "cost_usd", Type: db.Real}}}

// hold is the table of what calls under way may still cost.
var hold = &db.Table{Name: "hold", Key: "id", Serial: true, Index: []string{"run_id"}, Columns: []db.Column{
	{Name: "id", Type: db.Integer}, {Name: "run_id"}, {Name: "usd", Type: db.Real}, {Name: "ends_at", Type: db.Time}}}

// lease is how long a hold counts at most, by default. It only matters when a process dies in the middle of a call,
// since every other call ends its own hold.
const lease = 15 * time.Minute

// dbLedger keeps spend in the domain's database.
type dbLedger struct {
	DB db.DB
	// Lease is how long a hold counts when nobody ends it, 15 minutes when 0. It must be longer than any call takes.
	Lease time.Duration
}

// ofRun filters the calls of a run, all of the scope's when runID is "".
func ofRun(runID string) expr.Expr {
	if runID == "" {
		return nil
	}
	return expr.Eq("run_id", runID)
}

// Spent returns a run's spend in the context's scope, that of this month's calls without a run when runID is "".
func (l dbLedger) Spent(ctx context.Context, runID string) (float64, error) {
	var total float64
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		var err error
		total, err = sum(ctx, tx, spend, "cost_usd", counts(runID))
		return err
	})
	return total, err
}

// counts filters the spend that counts toward the cap of a run.
func counts(runID string) expr.Expr {
	of := expr.Eq("run_id", runID)
	if since := capStart(runID, time.Now()); !since.IsZero() {
		return expr.And(of, expr.Ge("at", since))
	}
	return of
}

// sum adds up a column of the matching rows.
func sum(ctx context.Context, tx db.Tx, t *db.Table, col string, where expr.Expr) (float64, error) {
	got, err := tx.Aggregate(ctx, t, where, nil, db.Agg{Fn: "sum", Col: col})
	if err != nil {
		return 0, err
	}
	return got[0].Aggs[0].(float64), nil
}

// Reserve sets a call's share aside when it fits. The lock of the run makes the check and the hold one step for all
// processes. The holds are read before the spend: a call that ends in between is then counted twice, which only makes
// the caller look again, and never missed.
func (l dbLedger) Reserve(ctx context.Context, call *llmgateway.Call, usd, limit float64) (llmgateway.Room, error) {
	s, run, id := scopeOf(ctx, call.Context), call.Context.GetRunId(), ""
	var room llmgateway.Room
	err := l.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		if usd > 0 {
			name := strings.Join([]string{"llm_budget", l.DB.Schema(), s.Key(), run}, "\x1f")
			if err := tx.Lock(ctx, name, false); err != nil {
				return err
			}
		}
		held, err := sum(ctx, tx, hold, "usd", expr.And(expr.Eq("run_id", run), expr.Gt("ends_at", time.Now())))
		if err != nil {
			return err
		}
		spent, err := sum(ctx, tx, spend, "cost_usd", counts(run))
		if err != nil {
			return err
		}
		if room = (llmgateway.Room{Spent: spent, Held: held}).Fits(usd, limit); !room.OK || usd <= 0 {
			return nil
		}
		id, err = l.take(ctx, tx, run, usd)
		return err
	})
	if err != nil {
		return llmgateway.Room{}, fmt.Errorf("the spend ledger cannot be used: %w", err)
	}
	call.Hold = id
	return room, nil
}

// take writes a hold and returns its id. It clears those of the run that a process left behind when it died.
func (l dbLedger) take(ctx context.Context, tx db.Tx, run string, usd float64) (string, error) {
	now, last := time.Now(), l.Lease
	if last <= 0 {
		last = lease
	}
	_, err := tx.Delete(ctx, hold, expr.And(expr.Eq("run_id", run), expr.Le("ends_at", now)))
	if err != nil {
		return "", err
	}
	got, err := tx.Insert(ctx, hold, hold.Names()[1:], []db.Row{{"run_id": run, "usd": usd, "ends_at": now.Add(last)}})
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(got[0]["id"].(int64), 10), nil
}

// Release ends a call's hold.
func (l dbLedger) Release(ctx context.Context, call *llmgateway.Call) error {
	return l.DB.InTx(ctx, scopeOf(ctx, call.Context), func(ctx context.Context, tx db.Tx) error {
		return end(ctx, tx, call.Hold)
	})
}

// end removes a hold.
func end(ctx context.Context, tx db.Tx, id string) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	_, err = tx.Delete(ctx, hold, expr.Eq("id", n))
	return err
}

// Add records a call and ends its hold.
func (l dbLedger) Add(ctx context.Context, call *llmgateway.Call) error {
	u, cc := call.Usage, call.Context
	r := db.Row{"at": time.Now(), "run_id": cc.GetRunId(), "step": cc.GetStep(), "provider": call.Provider,
		"model": call.Model, "input_tokens": u.GetInputTokens(), "output_tokens": u.GetOutputTokens(),
		"cache_read_tokens": u.GetCacheReadTokens(), "cache_write_tokens": u.GetCacheWriteTokens(),
		"cost_usd": u.GetCostUsd()}
	return l.DB.InTx(ctx, scopeOf(ctx, cc), func(ctx context.Context, tx db.Tx) error {
		if _, err := tx.Insert(ctx, spend, spend.Names()[1:], []db.Row{r}); err != nil || call.Hold == "" {
			return err
		}
		return end(ctx, tx, call.Hold)
	})
}

// Spend sums a run's spend, or the scope's when runID is "", by step, by model and by provider.
func (l dbLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{},
		ByProvider: map[string]float64{}}
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, spend, ofRun(runID), []string{"step", "model", "provider"},
			db.Agg{Fn: "sum", Col: "cost_usd"})
		for _, g := range got {
			cost := g.Aggs[0].(float64)
			out.TotalUsd += cost
			out.ByStep[g.Keys[0].(string)] += cost
			out.ByModel[g.Keys[1].(string)] += cost
			out.ByProvider[g.Keys[2].(string)] += cost
		}
		return err
	})
	return out, err
}

// Tokens sums the scope's calls since a moment by step.
func (l dbLedger) Tokens(ctx context.Context, since time.Time) (map[string]Totals, error) {
	out := map[string]Totals{}
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		sum := func(col string) db.Agg { return db.Agg{Fn: "sum", Col: col} }
		got, err := tx.Aggregate(ctx, spend, expr.Ge("at", since), []string{"step"}, db.Agg{Fn: "count"},
			sum("input_tokens"), sum("cache_read_tokens"), sum("cache_write_tokens"), sum("output_tokens"))
		for _, g := range got {
			n := func(i int) int64 { return g.Aggs[i].(int64) }
			out[g.Keys[0].(string)] = Totals{Calls: n(0), InputTokens: n(1) + n(2) + n(3), OutputTokens: n(4)}
		}
		return err
	})
	return out, err
}

// Totals sums the scope's calls.
func (l dbLedger) Totals(ctx context.Context) (Totals, error) {
	var t Totals
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, spend, nil, nil, db.Agg{Fn: "count"}, db.Agg{Fn: "sum", Col: "input_tokens"},
			db.Agg{Fn: "sum", Col: "output_tokens"}, db.Agg{Fn: "sum", Col: "cost_usd"})
		if err == nil {
			a := got[0].Aggs
			t = Totals{Calls: a[0].(int64), InputTokens: a[1].(int64), OutputTokens: a[2].(int64),
				CostUSD: a[3].(float64)}
		}
		return err
	})
	return t, err
}

// writeTimeout is how long an answer waits for its cost to be written down.
const writeTimeout = 10 * time.Second

// softLedger is the ledger of the budget hook. The call it is asked to add was answered and paid already, so a failed
// write is logged and counted, and the caller still gets the answer.
type softLedger struct {
	llmgateway.Ledger
	failed atomic.Int64
}

// Add records a call's cost, also when the caller has gone away by now, and reports it for the tenant, with who
// pays: byok when the workspace registered the provider with a key of its own, else the platform.
func (l *softLedger) Add(ctx context.Context, call *llmgateway.Call) error {
	if cost := call.Usage.GetCostUsd(); cost > 0 {
		payer := "platform"
		if call.Owner != "" {
			payer = "byok"
		}
		telemetry.Count("argus.tenant.llm_cost_usd", cost, map[string]string{"payer": payer,
			"tenant": scopeOf(ctx, call.Context).Tenant})
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := l.Ledger.Add(write, call); err != nil {
		telemetry.Count("argus.llm.ledger_errors", 1, map[string]string{"op": "add"})
		slog.ErrorContext(ctx, "the cost of a model call is missing from the spend ledger", "error", err,
			"failures", l.failed.Add(1), "step", call.Context.GetStep(), "run", call.Context.GetRunId(),
			"model", call.Model, "cost_usd", call.Usage.GetCostUsd())
	}
	return nil
}

// Release ends a call's hold, also when the caller has gone away by now. A hold that cannot be ended counts until its
// lease is over, so the cap holds and nothing else depends on it.
func (l *softLedger) Release(ctx context.Context, call *llmgateway.Call) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := l.Ledger.Release(write, call); err != nil {
		telemetry.Count("argus.llm.ledger_errors", 1, map[string]string{"op": "release"})
		slog.WarnContext(ctx, "a failed model call still counts toward the budget for a while", "error", err,
			"step", call.Context.GetStep(), "run", call.Context.GetRunId())
	}
	return nil
}

// The limiter behind the rate limits: it keeps in the database when the next call may be made, so the limits hold for
// all processes that share it. A limit is one row with one moment in it, however many calls there are, and a call that
// has to wait is told for how long, so nobody asks again and again.

const (
	// all is the namespace of the limits of a whole workspace. No namespace can have this name.
	all = "_all"
	// limitsTTL is how long the limits people set are kept in memory. Other processes see a change after that.
	limitsTTL = 5 * time.Second
	// firstPause and longestPause are the pauses of a model whose provider does not say how long to wait. They double
	// with every refusal.
	firstPause   = 5 * time.Second
	longestPause = time.Minute
	// maxPause is the longest pause a provider can ask for.
	maxPause = 15 * time.Minute
	// probe is the time between two calls that waited for the end of a pause.
	probe = time.Second
	// stale is after what time a row that nobody uses is deleted.
	stale = 24 * time.Hour
)

// everybody is the scope of the turns, which all workspaces share.
var everybody = scope.Scope{Tenant: all, Namespace: all}

// turn is the table of the moments. See the migration for what they mean.
var turn = &db.Table{Name: "turn", Key: "name", Columns: []db.Column{{Name: "name"}, {Name: "full_at", Type: db.Time},
	{Name: "paused_until", Type: db.Time}, {Name: "refusals", Type: db.Integer}}}

// Limiter keeps the limits and gives calls their turns.
type Limiter struct {
	DB db.DB
	// Fixed are the limits of the operator.
	Fixed []rule

	mu    sync.Mutex
	saved map[scope.Scope]savedRules
}

var _ llmgateway.Limiter = (*Limiter)(nil)

// savedRules are the limits of a scope and when they were read.
type savedRules struct {
	rules []rule
	at    time.Time
}

// rule is one limit and whose calls it counts together. Registered is that of a provider or of one of its models, which
// counts everybody who uses its key, and owner the workspace that registered it, empty for the operator.
type rule struct {
	limit      *gatewayv1.Limit
	reach      gatewayv1.Reach
	fixed      bool
	registered bool
	owner      string
}

// registered are the limits of a provider as it is registered: of all its models together, and of some of them.
func registered(p *gatewayv1.ProviderInfo, owner string, models []*gatewayv1.Model) []rule {
	reach := gatewayv1.Reach_REACH_EVERYBODY
	if owner != "" {
		reach = gatewayv1.Reach_REACH_WORKSPACE
	}
	var out []rule
	add := func(model string, requests, tokens int32) {
		if requests > 0 || tokens > 0 {
			out = append(out, rule{fixed: true, registered: true, reach: reach, owner: owner, limit: &gatewayv1.Limit{
				Provider: p.GetName(), Model: model, RequestsPerMinute: requests, TokensPerMinute: tokens}})
		}
	}
	for _, m := range models {
		add(llmgateway.NameOf(m), m.GetRequestsPerMinute(), m.GetTokensPerMinute())
	}
	add("", p.GetRequestsPerMinute(), p.GetTokensPerMinute())
	return out
}

// gate is one number of a limit, or the pause of a model, that a call has to pass.
type gate struct {
	name   string
	why    string
	rate   llmgateway.Rate
	tokens bool
	pause  bool
	// moves is the limit of a registered provider: a call goes to the next one rather than wait for it.
	moves bool
}

// size is how much of the gate's rate a call takes.
func (g gate) size(tokens int) int {
	if g.tokens {
		return tokens
	}
	return 1
}

// place is how far a call has come: the gates on its way, the next one, and whether its model was refused lately.
type place struct {
	gates []gate
	next  int
	shaky bool
}

// moment is a row of the table turn.
type moment struct {
	full, paused time.Time
	refusals     int64
}

// key joins the parts of a name.
func key(parts ...string) string { return strings.Join(parts, "\x1f") }

// pauseKey names the row that says until when a model of a provider pauses. Another provider of the same kind goes on.
func pauseKey(call *llmgateway.Call) string {
	return key("pause", call.Provider, call.ModelID(), call.Owner)
}

// matches tells whether a limit counts a call.
func matches(l *gatewayv1.Limit, call *llmgateway.Call) bool {
	return (l.GetProvider() == "" || l.GetProvider() == call.Provider) &&
		(l.GetModel() == "" || l.GetModel() == call.ModelID() || l.GetModel() == call.Model)
}

// target names what a limit is about.
func target(l *gatewayv1.Limit) string {
	switch {
	case l.GetModel() != "" && l.GetProvider() != "":
		return l.GetModel() + " on " + l.GetProvider()
	case l.GetModel() != "":
		return l.GetModel()
	case l.GetProvider() != "":
		return "all models on " + l.GetProvider()
	}
	return "all models"
}

// gatesOf are the numbers of a limit in a scope.
func (r rule) gatesOf(s scope.Scope) []gate {
	owner, whose := "", "everybody"
	switch r.reach {
	case gatewayv1.Reach_REACH_WORKSPACE:
		owner, whose = s.Tenant, "this workspace"
	case gatewayv1.Reach_REACH_NAMESPACE:
		owner, whose = s.Key(), "this namespace"
	}
	kind := r.reach.String()
	switch {
	case r.registered:
		kind, owner = "registered", r.owner
	case r.fixed:
		kind = "fixed " + kind
	}
	var out []gate
	if n := r.limit.GetRequestsPerMinute(); n > 0 {
		out = append(out, gate{name: key(kind, owner, r.limit.GetProvider(), r.limit.GetModel(), "requests"),
			rate: llmgateway.Rate(n), moves: r.registered,
			why: fmt.Sprintf("%s may ask %s %d times a minute", whose, target(r.limit), n)})
	}
	if n := r.limit.GetTokensPerMinute(); n > 0 {
		out = append(out, gate{name: key(kind, owner, r.limit.GetProvider(), r.limit.GetModel(), "tokens"),
			rate: llmgateway.Rate(n), tokens: true, moves: r.registered,
			why: fmt.Sprintf("%s may use %d tokens a minute of %s", whose, n, target(r.limit))})
	}
	return out
}

// gates are what a call has to pass, one after the other: the limits of its namespace, then those of its workspace, and
// last those of the registered provider and model. So a workspace that waits for its own limit does not hold up the
// others. The pause comes before the limits of the provider, which then spread the calls that waited for its end.
func (l *Limiter) gates(ctx context.Context, call *llmgateway.Call) ([]gate, error) {
	s := scopeOf(ctx, call.Context)
	rules, err := l.rules(ctx, s)
	if err != nil {
		return nil, err
	}
	var out, wide []gate
	for _, reach := range []gatewayv1.Reach{gatewayv1.Reach_REACH_NAMESPACE, gatewayv1.Reach_REACH_WORKSPACE} {
		for _, r := range rules {
			switch {
			case r.reach != reach || !matches(r.limit, call):
			case r.limit.GetModel() == "":
				wide = append(wide, r.gatesOf(s)...)
			default:
				out = append(out, r.gatesOf(s)...)
			}
		}
		out, wide = append(out, wide...), nil
	}
	out = append(out, gate{name: pauseKey(call), pause: true,
		why: call.Provider + " gets too many calls to " + call.ModelID()})
	for _, r := range registered(call.About, call.Owner, []*gatewayv1.Model{call.Settings}) {
		out = append(out, r.gatesOf(s)...)
	}
	return out, nil
}

// Take books the next turn of a call at the gates it has not passed yet, up to the first where it has to wait.
func (l *Limiter) Take(ctx context.Context, call *llmgateway.Call, want llmgateway.Want) (llmgateway.Turn, error) {
	var at place
	if want.After != nil {
		at = want.After.State.(place)
	} else {
		gates, err := l.gates(ctx, call)
		if err != nil {
			return llmgateway.Turn{}, err
		}
		at.gates = gates
	}
	var out llmgateway.Turn
	err := l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		if len(at.gates) == 1 {
			rows, err := moments(ctx, tx, at.gates)
			if m := rows[at.gates[0].name]; err != nil || !m.paused.After(time.Now()) {
				out = llmgateway.Turn{Booked: true, State: place{gates: at.gates, shaky: m.refusals > 0}}
				return err
			}
		}
		if err := l.lock(ctx, tx); err != nil {
			return err
		}
		rows, err := moments(ctx, tx, at.gates)
		if err != nil {
			return err
		}
		var changed map[string]moment
		out, changed = walk(at, rows, time.Now(), want)
		return save(ctx, tx, changed)
	})
	out.Tokens = want.Tokens
	return out, err
}

// lock makes reading and booking one step for all processes.
func (l *Limiter) lock(ctx context.Context, tx db.Tx) error {
	return tx.Lock(ctx, key("llm_turns", l.DB.Schema()), false)
}

// walk goes from gate to gate and books each, until the call has to wait. It returns what to store, which is nothing
// when the wait is too long. A call that waited at a limit looks for a pause again, which may have begun by then.
func walk(p place, rows map[string]moment, now time.Time, want llmgateway.Want) (llmgateway.Turn, map[string]moment) {
	changed := map[string]moment{}
	for i, g := range p.gates {
		m := rows[g.name]
		p.shaky = p.shaky || m.refusals > 0
		if i < p.next && (!g.pause || !m.paused.After(now)) {
			continue
		}
		at := now
		if !g.pause {
			n := g.size(want.Tokens)
			at = g.rate.Next(m.full, now, n)
			m.full = g.rate.Book(m.full, at, n)
			changed[g.name] = m
		} else if m.paused.After(now) {
			at = basic.Later(m.paused, m.full)
			m.full = at.Add(probe)
			changed[g.name] = m
		}
		wait := at.Sub(now)
		if wait > want.Within || wait > 0 && (g.pause || g.moves) && want.Moving {
			return llmgateway.Turn{Wait: wait, Why: g.why}, nil
		}
		if wait > 0 {
			p.next = i + 1
			return llmgateway.Turn{Wait: wait, Booked: true, Why: g.why, State: p}, changed
		}
	}
	return llmgateway.Turn{Booked: true, State: p}, changed
}

// moments reads the rows of some gates by name.
func moments(ctx context.Context, tx db.Tx, gates []gate) (map[string]moment, error) {
	names := make([]string, len(gates))
	for i, g := range gates {
		names[i] = g.name
	}
	rows, err := tx.Select(ctx, turn, db.Query{Where: expr.In("name", names...)})
	out := make(map[string]moment, len(rows))
	for _, r := range rows {
		out[r["name"].(string)] = momentOf(r)
	}
	return out, err
}

// momentOf reads one row.
func momentOf(r db.Row) moment {
	return moment{full: r["full_at"].(time.Time), paused: r["paused_until"].(time.Time),
		refusals: r["refusals"].(int64)}
}

// save stores moments. A name that is new also clears out those nobody has used for a day.
func save(ctx context.Context, tx db.Tx, changed map[string]moment) error {
	for name, m := range changed {
		vals := db.Row{"full_at": m.full, "paused_until": m.paused, "refusals": m.refusals}
		n, err := tx.Set(ctx, turn, expr.Eq("name", name), vals)
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		old := time.Now().Add(-stale)
		if _, err := tx.Delete(ctx, turn, expr.And(expr.Lt("full_at", old), expr.Lt("paused_until", old))); err != nil {
			return err
		}
		vals["name"] = name
		if _, err := tx.Insert(ctx, turn, turn.Names(), []db.Row{vals}); err != nil {
			return err
		}
	}
	return nil
}

// Refused pauses the model of a call. Calls that were under way together are refused together, so one that finds the
// model paused already only makes the pause longer when the provider asked for that.
func (l *Limiter) Refused(ctx context.Context, call *llmgateway.Call, after time.Duration) error {
	name := pauseKey(call)
	return l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		if err := l.lock(ctx, tx); err != nil {
			return err
		}
		rows, err := moments(ctx, tx, []gate{{name: name}})
		if err != nil {
			return err
		}
		m, now := rows[name], time.Now()
		if !m.paused.After(now) {
			m.refusals++
			if after <= 0 {
				after = min(firstPause<<min(m.refusals-1, 10), longestPause)
			}
		}
		m.paused = basic.Later(m.paused, now.Add(min(after, maxPause)))
		return save(ctx, tx, map[string]moment{name: m})
	})
}

// Answered corrects the tokens of a call, and forgets the refusals before it.
func (l *Limiter) Answered(ctx context.Context, call *llmgateway.Call, more int) error {
	p := call.Turn.State.(place)
	var touched []gate
	for _, g := range p.gates {
		if g.tokens && more != 0 || g.pause && p.shaky {
			touched = append(touched, g)
		}
	}
	if len(touched) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		if err := l.lock(ctx, tx); err != nil {
			return err
		}
		rows, err := moments(ctx, tx, touched)
		if err != nil {
			return err
		}
		changed := map[string]moment{}
		for _, g := range touched {
			m, ok := rows[g.name]
			if !ok {
				continue
			}
			if g.pause {
				m.refusals = 0
			} else {
				m.full = g.rate.More(basic.Later(m.full, call.Started), more)
			}
			changed[g.name] = m
		}
		return save(ctx, tx, changed)
	})
}

// The limits that people set for a workspace or a namespace, next to those of the operator, and the calls that read
// and set them.

// rateLimit is the table of the limits people set.
var rateLimit = &db.Table{Name: "rate_limit", Key: "id", Serial: true, Columns: []db.Column{
	{Name: "id", Type: db.Integer}, {Name: "provider"}, {Name: "model"},
	{Name: "requests_per_minute", Type: db.Integer}, {Name: "tokens_per_minute", Type: db.Integer}, {Name: "set_by"},
	{Name: "set_at", Type: db.Time}}}

// maxLimits is how many limits a workspace or a namespace can have.
const maxLimits = 100

// fixedRules are the limits of the config, which hold for each workspace.
func fixedRules(in []config.Limit, known func(string) bool) ([]rule, error) {
	var limits []*gatewayv1.Limit
	var out []rule
	for _, c := range in {
		l := &gatewayv1.Limit{Provider: c.Provider, Model: c.Model, RequestsPerMinute: c.RequestsPerMinute,
			TokensPerMinute: c.TokensPerMinute}
		limits = append(limits, l)
		out = append(out, rule{fixed: true, reach: gatewayv1.Reach_REACH_WORKSPACE, limit: l})
	}
	if err := checkLimits(limits, known); err != nil {
		return nil, fmt.Errorf("models.limits: %w", err)
	}
	return out, nil
}

// checkLimits refuses limits that cannot work: without a number, for a provider that does not exist, or twice for the
// same calls.
func checkLimits(limits []*gatewayv1.Limit, known func(provider string) bool) error {
	seen := map[string]bool{}
	for _, l := range limits {
		k := key(l.GetProvider(), l.GetModel())
		switch {
		case l.GetRequestsPerMinute() < 0 || l.GetTokensPerMinute() < 0:
			return fmt.Errorf("the limit for %s must not be negative", target(l))
		case l.GetRequestsPerMinute() == 0 && l.GetTokensPerMinute() == 0:
			return fmt.Errorf("the limit for %s needs requests_per_minute or tokens_per_minute", target(l))
		case l.GetProvider() != "" && !known(l.GetProvider()):
			return fmt.Errorf("there is no model provider %q", l.GetProvider())
		case seen[k]:
			return fmt.Errorf("there are two limits for %s", target(l))
		}
		seen[k] = true
	}
	return nil
}

// rules are the limits that hold in a scope: the operator's, the workspace's and the namespace's.
func (l *Limiter) rules(ctx context.Context, s scope.Scope) ([]rule, error) {
	l.mu.Lock()
	had, ok := l.saved[s]
	l.mu.Unlock()
	if ok && time.Since(had.at) < limitsTTL {
		return had.rules, nil
	}
	out := slices.Clone(l.Fixed)
	for _, reach := range []gatewayv1.Reach{gatewayv1.Reach_REACH_WORKSPACE, gatewayv1.Reach_REACH_NAMESPACE} {
		limits, err := l.read(ctx, home(s, reach))
		if err != nil {
			return nil, err
		}
		for _, x := range limits {
			out = append(out, rule{limit: x, reach: reach})
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.saved == nil {
		l.saved = map[scope.Scope]savedRules{}
	}
	l.saved[s] = savedRules{rules: out, at: time.Now()}
	return out, nil
}

// home is the scope that the limits of a reach are kept in.
func home(s scope.Scope, reach gatewayv1.Reach) scope.Scope {
	if reach == gatewayv1.Reach_REACH_WORKSPACE {
		s.Namespace = all
	}
	return s
}

// read returns the stored limits of one scope, in the order they were given.
func (l *Limiter) read(ctx context.Context, at scope.Scope) ([]*gatewayv1.Limit, error) {
	var out []*gatewayv1.Limit
	err := l.DB.InTx(ctx, at, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, rateLimit, db.Query{Order: []expr.Order{expr.Asc("id")}})
		for _, r := range rows {
			out = append(out, &gatewayv1.Limit{Provider: r["provider"].(string), Model: r["model"].(string),
				RequestsPerMinute: int32(r["requests_per_minute"].(int64)),
				TokensPerMinute:   int32(r["tokens_per_minute"].(int64))})
		}
		return err
	})
	return out, err
}

// Set replaces the limits of a workspace or a namespace.
func (l *Limiter) Set(ctx context.Context, s scope.Scope, reach gatewayv1.Reach, limits []*gatewayv1.Limit,
	by string) error {
	at := home(s, reach)
	rows := make([]db.Row, len(limits))
	for i, x := range limits {
		rows[i] = db.Row{"provider": x.GetProvider(), "model": x.GetModel(), "set_by": by, "set_at": time.Now(),
			"requests_per_minute": x.GetRequestsPerMinute(), "tokens_per_minute": x.GetTokensPerMinute()}
	}
	err := l.DB.InTx(ctx, at, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, key("llm_limits", l.DB.Schema(), at.Key()), false); err != nil {
			return err
		}
		if _, err := tx.Delete(ctx, rateLimit, nil); err != nil || len(rows) == 0 {
			return err
		}
		_, err := tx.Insert(ctx, rateLimit, rateLimit.Names()[1:], rows)
		return err
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.saved = nil
	return err
}

// Show lists the limits that hold in a scope, those of its providers among them, with how long a call would wait for
// each, and the models that pause.
func (l *Limiter) Show(ctx context.Context, s scope.Scope, providers []*gatewayv1.ProviderInfo) (
	*gatewayv1.LimitsResponse, error) {
	rules, err := l.rules(ctx, s)
	if err != nil {
		return nil, err
	}
	rules = slices.Clone(rules)
	for _, p := range providers {
		owner := ""
		if p.GetOwn() {
			owner = s.Tenant
		}
		rules = append(rules, registered(p, owner, p.GetModels())...)
	}
	var rows []db.Row
	err = l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, turn, db.Query{Order: []expr.Order{expr.Asc("name")}})
		return err
	})
	now, busy, out := time.Now(), map[string]moment{}, &gatewayv1.LimitsResponse{}
	for _, r := range rows {
		name, m := r["name"].(string), momentOf(r)
		busy[name] = m
		if parts := strings.Split(name, "\x1f"); parts[0] == "pause" && len(parts) == 4 && m.paused.After(now) &&
			(parts[3] == "" || parts[3] == s.Tenant) {
			out.Pauses = append(out.Pauses, &gatewayv1.Pause{Provider: parts[1], Model: parts[2],
				Seconds: m.paused.Sub(now).Seconds()})
		}
	}
	for _, r := range rules {
		x := &gatewayv1.LimitState{Limit: r.limit, Reach: r.reach, Fixed: r.fixed}
		for _, g := range r.gatesOf(s) {
			x.WaitSeconds = max(x.WaitSeconds, g.rate.Next(busy[g.name].full, now, 1).Sub(now).Seconds())
		}
		out.Limits = append(out.Limits, x)
	}
	return out, err
}

// Limits lists the limits that hold in the caller's scope.
func (h *Handler) Limits(ctx context.Context, m *gatewayv1.LimitsRequest) (*gatewayv1.LimitsResponse, error) {
	if h.Limiter == nil {
		return &gatewayv1.LimitsResponse{}, nil
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	about, err := h.Gateway.Providers(ctx)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	out, err := h.Limiter.Show(ctx, scopeOf(ctx, cc), about.GetProviders())
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// SetLimits replaces the limits of the caller's workspace or namespace. Whoever manages the settings of one namespace
// only cannot set those of the workspace.
func (h *Handler) SetLimits(ctx context.Context, m *gatewayv1.SetLimitsRequest) (*gatewayv1.LimitsResponse, error) {
	if h.Limiter == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("this gateway keeps no limits"))
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: m.GetScope()})
	s, reach := scopeOf(ctx, cc), cmp.Or(m.GetReach(), gatewayv1.Reach_REACH_WORKSPACE)
	switch reach {
	case gatewayv1.Reach_REACH_NAMESPACE:
	case gatewayv1.Reach_REACH_WORKSPACE:
		if err := mayManage(ctx, s.Tenant); err != nil {
			return nil, err
		}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("what everybody together may ask is a limit of the provider or the model, "+
				"where that is registered"))
	}
	limits := m.GetLimits()
	about, err := h.Gateway.Providers(ctx)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	err = checkLimits(limits, func(name string) bool {
		return slices.ContainsFunc(about.GetProviders(), func(p *gatewayv1.ProviderInfo) bool {
			return p.GetName() == name
		})
	})
	if err == nil && len(limits) > maxLimits {
		err = fmt.Errorf("at most %d limits", maxLimits)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	by, _ := access.PrincipalOf(ctx)
	if err := h.Limiter.Set(ctx, s, reach, limits, by.Subject); err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return h.Limits(ctx, &gatewayv1.LimitsRequest{Scope: m.GetScope()})
}

// The providers that a workspace registers itself, while Argus runs: which kind, where, with what key, and the models
// it may use with their settings. The operator registers others for everybody in argus.yaml. The key goes to the secret
// store and is read right before a call. Nobody can read it back.

// providerTable holds the registrations.
var providerTable = &db.Table{Name: "provider", Key: "name", Columns: []db.Column{{Name: "name"},
	{Name: "info", Type: db.JSON}, {Name: "set_by"}, {Name: "set_at", Type: db.Time}}}

// maxProviders is how many providers a workspace can register.
const maxProviders = 100

// OpenFunc makes a provider of a registration that somebody typed in. It refuses one that cannot work.
type OpenFunc func(ctx context.Context, info *gatewayv1.ProviderInfo, key func(context.Context) (string, error)) (
	llmgateway.Provider, error)

// Registry keeps the providers of the workspaces.
type Registry struct {
	DB   db.DB
	Open OpenFunc
	// Secrets keeps the keys. Without it only providers that need none can be registered.
	Secrets secrets.Store

	mu    sync.Mutex
	known map[string]savedProviders
}

// savedProviders are the providers of a workspace and when they were read.
type savedProviders struct {
	list []llmgateway.Provider
	at   time.Time
}

// workspace is the scope that the registrations of a tenant are kept in.
func workspace(tenant string) scope.Scope { return scope.Scope{Tenant: tenant, Namespace: all} }

// secretName is where the key of a provider is kept.
func secretName(provider string) string { return "llm/" + provider }

// errNoSecrets is returned when a key is to be kept and there is no place for it.
var errNoSecrets = errors.New("keys cannot be kept here")

// key reads the key of a provider.
func (r *Registry) key(tenant, provider string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if r.Secrets == nil {
			return "", errNoSecrets
		}
		v, err := r.Secrets.Get(ctx, workspace(tenant), secretName(provider))
		if err != nil {
			return "", fmt.Errorf("the key of %s cannot be read: %w", provider, err)
		}
		return v, nil
	}
}

// read returns the registrations of a workspace by name.
func (r *Registry) read(ctx context.Context, tenant string) ([]*gatewayv1.ProviderInfo, error) {
	var out []*gatewayv1.ProviderInfo
	err := r.DB.InTx(ctx, workspace(tenant), func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, providerTable, db.Query{Order: []expr.Order{expr.Asc("name")}})
		if err != nil {
			return err
		}
		for _, row := range rows {
			b, err := json.Marshal(row["info"])
			if err != nil {
				return err
			}
			info := &gatewayv1.ProviderInfo{}
			if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, info); err != nil {
				return fmt.Errorf("the provider %v cannot be read: %w", row["name"], err)
			}
			info.ChangedBy = row["set_by"].(string)
			info.ChangedAt = row["set_at"].(time.Time).UTC().Format(time.RFC3339)
			out = append(out, info)
		}
		return nil
	})
	return out, err
}

// Of are the providers of a workspace, ready for calls. Other processes see a change after limitsTTL. A registration
// that no longer works is left out and logged, so that it stops no other.
func (r *Registry) Of(ctx context.Context, tenant string) ([]llmgateway.Provider, error) {
	r.mu.Lock()
	had, ok := r.known[tenant]
	r.mu.Unlock()
	if ok && time.Since(had.at) < limitsTTL {
		return had.list, nil
	}
	at := time.Now()
	infos, err := r.read(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var out []llmgateway.Provider
	for _, info := range infos {
		var key func(context.Context) (string, error)
		if info.GetHasKey() {
			key = r.key(tenant, info.GetName())
		}
		p, err := r.Open(ctx, info, key)
		if err != nil {
			slog.ErrorContext(ctx, "a registered model provider cannot be used", "provider", info.GetName(), "err", err)
			continue
		}
		out = append(out, p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil {
		r.known = map[string]savedProviders{}
	}
	r.known[tenant] = savedProviders{list: out, at: at}
	return out, nil
}

// forget makes the next call read the registrations again.
func (r *Registry) forget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known = nil
}

// Put registers a provider, or changes the one of that name. A nil key leaves the one there is, as long as the kind and
// the address stay the same: whoever changes where the key is sent has to know it.
func (r *Registry) Put(ctx context.Context, tenant, by string, in *gatewayv1.ProviderInfo, key *string) error {
	infos, err := r.read(ctx, tenant)
	if err != nil {
		return err
	}
	had := &gatewayv1.ProviderInfo{}
	called := func(p *gatewayv1.ProviderInfo) bool { return p.GetName() == in.GetName() }
	if i := slices.IndexFunc(infos, called); i >= 0 {
		had = infos[i]
	} else if len(infos) >= maxProviders {
		return fmt.Errorf("a workspace can have %d providers at most", maxProviders)
	}
	in = &gatewayv1.ProviderInfo{Name: in.GetName(), Kind: in.GetKind(), Url: in.GetUrl(), Models: in.GetModels(),
		RequestsPerMinute: in.GetRequestsPerMinute(), TokensPerMinute: in.GetTokensPerMinute(),
		MaxTokensField: in.GetMaxTokensField()}
	stays := func(p *gatewayv1.ProviderInfo) bool {
		return key == nil && had.GetHasKey() && p.GetKind() == had.GetKind() && p.GetUrl() == had.GetUrl()
	}
	read := func(ctx context.Context) (string, error) {
		if stays(in) {
			return r.key(tenant, in.GetName())(ctx)
		}
		return basic.Deref(key), nil
	}
	p, err := r.Open(ctx, in, read)
	if err != nil {
		return err
	}
	info := proto.CloneOf(p.Info())
	info.HasKey = stays(info) || basic.Deref(key) != ""
	if slices.ContainsFunc(info.GetModels(), (*gatewayv1.Model).GetEmbeds) {
		return errors.New("a workspace cannot register a model that makes vectors, since all vectors have to be of " +
			"one model. The operator registers that one in argus.yaml")
	}
	if err := r.keep(ctx, tenant, info, key, stays(info)); err != nil {
		return err
	}
	b, err := protojson.Marshal(info)
	if err != nil {
		return err
	}
	var kept map[string]any
	if err := json.Unmarshal(b, &kept); err != nil {
		return err
	}
	defer r.forget()
	return r.save(ctx, tenant, info.GetName(), db.Row{"info": kept, "set_by": by, "set_at": time.Now()})
}

// keep stores or deletes the key of a provider that is saved.
func (r *Registry) keep(ctx context.Context, tenant string, info *gatewayv1.ProviderInfo, key *string,
	stays bool) error {
	switch {
	case stays:
		return nil
	case info.HasKey && r.Secrets == nil:
		return errNoSecrets
	case info.HasKey:
		return r.Secrets.Put(ctx, workspace(tenant), secretName(info.GetName()), *key)
	case r.Secrets == nil:
		return nil
	}
	return r.Secrets.Delete(ctx, workspace(tenant), secretName(info.GetName()))
}

// save writes one registration.
func (r *Registry) save(ctx context.Context, tenant, name string, row db.Row) error {
	return r.DB.InTx(ctx, workspace(tenant), func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, key("llm_providers", r.DB.Schema(), tenant), false); err != nil {
			return err
		}
		n, err := tx.Set(ctx, providerTable, expr.Eq("name", name), row)
		if err != nil || n > 0 {
			return err
		}
		row["name"] = name
		_, err = tx.Insert(ctx, providerTable, providerTable.Names(), []db.Row{row})
		return err
	})
}

// Delete takes a provider away, with its key. It tells whether there was one.
func (r *Registry) Delete(ctx context.Context, tenant, name string) (bool, error) {
	had := false
	err := r.DB.InTx(ctx, workspace(tenant), func(ctx context.Context, tx db.Tx) error {
		gone, err := tx.Delete(ctx, providerTable, expr.Eq("name", name))
		had = len(gone) > 0
		return err
	})
	r.forget()
	if err != nil || !had || r.Secrets == nil {
		return had, err
	}
	return true, r.Secrets.Delete(ctx, workspace(tenant), secretName(name))
}

// mayRegister refuses whoever may not manage the settings of the whole workspace, and returns the workspace and who it
// is.
func (h *Handler) mayRegister(ctx context.Context, sc *commonv1.Scope) (context.Context, string, string, error) {
	if h.Registry == nil {
		return ctx, "", "", connect.NewError(connect.CodeUnimplemented,
			errors.New("no provider can be registered here"))
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: sc})
	tenant := scopeOf(ctx, cc).Tenant
	by, _ := access.PrincipalOf(ctx)
	return ctx, tenant, by.Subject, mayManage(ctx, tenant)
}

// mayManage refuses whoever may not manage the settings of a workspace, but of a namespace of it at most.
func mayManage(ctx context.Context, tenant string) error {
	ok, why, err := access.May(ctx, access.SettingsManage, access.Resource{Tenant: tenant})
	if err != nil {
		return llmgateway.CodeOf(err)
	}
	if !ok {
		return connect.NewError(connect.CodePermissionDenied, errors.New(cmp.Or(why, "not allowed")))
	}
	return nil
}

// PutProvider registers a provider for the caller's workspace, or changes one of it.
func (h *Handler) PutProvider(ctx context.Context, m *gatewayv1.PutProviderRequest) (*gatewayv1.ProvidersResponse,
	error) {
	ctx, tenant, by, err := h.mayRegister(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	name := m.GetProvider().GetName()
	if h.Gateway.Has(name) {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(
			"the operator has a provider called %s, choose another name", name))
	}
	if err := h.Registry.Put(ctx, tenant, by, m.GetProvider(), m.Key); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	slog.InfoContext(ctx, "a model provider was registered", "provider", name, "kind", m.GetProvider().GetKind(),
		"tenant", tenant, "by", by)
	return h.Providers(ctx, &gatewayv1.ProvidersRequest{Scope: m.GetScope()})
}

// DeleteProvider takes a provider of the caller's workspace away.
func (h *Handler) DeleteProvider(ctx context.Context, m *gatewayv1.DeleteProviderRequest) (
	*gatewayv1.ProvidersResponse, error) {
	ctx, tenant, by, err := h.mayRegister(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	had, err := h.Registry.Delete(ctx, tenant, m.GetName())
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	if !had {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf(
			"this workspace has registered no provider called %q", m.GetName()))
	}
	slog.InfoContext(ctx, "a model provider was taken away", "provider", m.GetName(), "tenant", tenant, "by", by)
	return h.Providers(ctx, &gatewayv1.ProvidersRequest{Scope: m.GetScope()})
}

// Building the domain from its config: which providers are registered, the routes, the hooks and the ledger.

// Options are what the domain is built with.
type Options struct {
	Models    config.Models         // the routes, the limits and the budget
	Providers []llmgateway.Provider // those of the operator, whoever made them
	Open      OpenFunc              // makes those that a workspace registers. Without it none can
	DB        db.DB
}

// Domain is the built domain.
type Domain struct {
	Gateway  *llmgateway.Gateway
	Ledger   Ledger
	Limiter  *Limiter
	Registry *Registry
	Handler  *Handler
}

// KeepKeys says where the keys of the providers go that workspaces register. It is called before anybody can.
func (d *Domain) KeepKeys(s secrets.Store) {
	if d.Registry != nil {
		d.Registry.Secrets = s
	}
}

// Build registers the providers, the routes of the config and the hooks (telemetry, rate limits, retries with
// backoff, the budget cap), after the settings guard that refuses steps a namespace or request turns off. With a
// database the ledger and the limits are in it, else in memory.
func Build(ctx context.Context, o Options) (*Domain, error) {
	s := llmgateway.New(o.Models.Routes)
	for _, p := range o.Providers {
		if name := p.Info().GetName(); s.Has(name) {
			return nil, fmt.Errorf("two model providers are called %q, give one another name", name)
		}
		s.Register(p)
	}
	fixed, err := fixedRules(o.Models.Limits, s.Has)
	if err != nil {
		return nil, err
	}
	var ledger Ledger = &memoryLedger{}
	limiter := &Limiter{DB: o.DB, Fixed: fixed}
	if o.DB != nil {
		if err := o.DB.Migrate(ctx, Migrations()...); err != nil {
			return nil, err
		}
		ledger = dbLedger{DB: o.DB, Lease: max(lease, llmgateway.Timeout+lease/3)}
	} else {
		limiter.DB = mem.Open("memory://llm-"+rand.Text(), Schema)
	}
	budget := cmp.Or(o.Models.BudgetUSD, defaultCap)
	s.Use(kset.Guard{}, llmgateway.Telemetry{}, llmgateway.Limits{Limiter: limiter},
		llmgateway.Backoff{Base: time.Second, Max: 5},
		llmgateway.Budget{Ledger: &softLedger{Ledger: ledger}, DefaultCap: budget})
	var registry *Registry
	if o.Open != nil {
		registry = &Registry{DB: limiter.DB, Open: o.Open}
		s.OwnWith(registry.Of)
	}
	return &Domain{Gateway: s, Ledger: ledger, Limiter: limiter, Registry: registry,
		Handler: &Handler{Gateway: s, Ledger: ledger, Limiter: limiter, Registry: registry, Cap: budget}}, nil
}

// defaultCap is what a run may spend in dollars when nothing else is said.
const defaultCap = 10

// Erase deletes the rate limits of a namespace. What was spent stays, since the bill for it does.
func (d *Domain) Erase(ctx context.Context, s scope.Scope) error {
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, s, gatewayv1.Reach_REACH_NAMESPACE, nil, "")
}

// EraseTenant deletes the rate limits of a workspace, and the providers it registered with their keys.
func (d *Domain) EraseTenant(ctx context.Context, tenant string) error {
	if d.Registry != nil {
		infos, err := d.Registry.read(ctx, tenant)
		if err != nil {
			return err
		}
		for _, p := range infos {
			if _, err := d.Registry.Delete(ctx, tenant, p.GetName()); err != nil {
				return err
			}
		}
	}
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, scope.Scope{Tenant: tenant}, gatewayv1.Reach_REACH_WORKSPACE, nil, "")
}
