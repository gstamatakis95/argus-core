// Package llmgateway is the LLM Gateway: the argus.llmgateway.v1.LLMGatewayService handler that every other domain
// calls, on top of the port's service (ports/llm) with its routes, hooks, retries and fallback. It registers the
// typed provider adapters the settings configure (anthropic, openai-compatible, the offline hash embedder,
// the generic JSON-over- HTTP example) and any out-of-process plug-ins, keeps the spend ledger, and helps write
// plug-ins in Go (providerServer). Every call's model settings are resolved with llmgateway.Resolve: built-in
// defaults per step, then the deployment's, the tenant's and the request's.
package llmgateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Handler serves LLMGatewayService.
type Handler struct {
	Gateway *llmgateway.Gateway
	Ledger  Ledger
	Limiter *Limiter
	Cap     float64
}

var _ llmgatewayv1connect.LLMGatewayServiceHandler = (*Handler)(nil)

// Generate answers a chat request.
func (h *Handler) Generate(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest]) (
	*connect.Response[gatewayv1.GenerateResponse], error) {
	req := proto.Clone(r.Msg).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Generate(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Stream answers a chat request as a stream of events.
func (h *Handler) Stream(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest],
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	req := proto.Clone(r.Msg).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	return codeOf(h.Gateway.Stream(ctx, req, st.Send))
}

// Embed turns texts into vectors.
func (h *Handler) Embed(ctx context.Context, r *connect.Request[gatewayv1.EmbedRequest]) (
	*connect.Response[gatewayv1.EmbedResponse], error) {
	req := proto.Clone(r.Msg).(*gatewayv1.EmbedRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Embed(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Decide picks one of a closed set of options.
func (h *Handler) Decide(ctx context.Context, r *connect.Request[gatewayv1.DecideRequest]) (
	*connect.Response[gatewayv1.DecideResponse], error) {
	if len(r.Msg.GetOptions()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("decide needs at least one option"))
	}
	req := proto.Clone(r.Msg).(*gatewayv1.DecideRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Decide(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Providers lists the registered providers and the static routes.
func (h *Handler) Providers(context.Context, *connect.Request[gatewayv1.ProvidersRequest]) (
	*connect.Response[gatewayv1.ProvidersResponse], error) {
	return connect.NewResponse(h.Gateway.Providers()), nil
}

// Models lists what a person may choose from for each step.
func (h *Handler) Models(ctx context.Context, r *connect.Request[gatewayv1.ModelsRequest]) (
	*connect.Response[gatewayv1.ModelsResponse], error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	steps, known := r.Msg.GetSteps(), kset.Steps()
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
	return connect.NewResponse(out), nil
}

// Spend reports the spend of a run, or of the caller's scope when no run is named.
func (h *Handler) Spend(ctx context.Context, r *connect.Request[gatewayv1.SpendRequest]) (
	*connect.Response[gatewayv1.SpendResponse], error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	if h.Ledger == nil {
		return connect.NewResponse(&gatewayv1.SpendResponse{CapUsd: h.Cap}), nil
	}
	out, err := h.Ledger.Spend(ctx, r.Msg.GetRunId())
	if err != nil {
		return nil, codeOf(err)
	}
	out.CapUsd = h.Cap
	return connect.NewResponse(out), nil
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

// codeOf gives an error its Connect code: no provider is unavailable, a budget cap and a rate limit are
// resource exhausted, and a transient upstream error is unavailable.
func codeOf(err error) error {
	var ce *connect.Error
	var tr *llmgateway.Transient
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, llmgateway.ErrNoProvider):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, llmgateway.ErrBudget), errors.Is(err, llmgateway.ErrLimited):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.As(err, &tr):
		return connect.NewError(connect.CodeUnavailable, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeUnknown, err)
}

// The access actions of LLMGatewayService: a call names its own prompt, provider and budget, so it needs the right to
// manage settings. People who ask reach a model through the domains, which make their calls inside the process. What is
// configured and what was spent is workspace.read.

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		llmgatewayv1connect.LLMGatewayServiceGenerateProcedure:  access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceStreamProcedure:    access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceEmbedProcedure:     access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceDecideProcedure:    access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceProvidersProcedure: access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceModelsProcedure:    access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceSpendProcedure:     access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceLimitsProcedure:    access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceSetLimitsProcedure: access.SettingsManage,
	})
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
	at    time.Time
	scope scope.Scope
	run   string
	step  string
	model string
	cost  float64
	in    int64
	out   int64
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
		step: call.Context.GetStep(), model: call.Model, cost: call.Usage.GetCostUsd(),
		in: int64(call.Usage.GetInputTokens()), out: int64(call.Usage.GetOutputTokens())})
	m.holds.End(keyOf(ctx, call.Context), call.Hold)
	return nil
}

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (m *memoryLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
	s := scopeOf(ctx, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{}}
	for _, e := range m.entries {
		if e.scope != s || (runID != "" && e.run != runID) {
			continue
		}
		out.TotalUsd += e.cost
		out.ByStep[e.step] += e.cost
		out.ByModel[e.model] += e.cost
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

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (l dbLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{}}
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, spend, ofRun(runID), []string{"step", "model"},
			db.Agg{Fn: "sum", Col: "cost_usd"})
		for _, g := range got {
			cost := g.Aggs[0].(float64)
			out.TotalUsd += cost
			out.ByStep[g.Keys[0].(string)] += cost
			out.ByModel[g.Keys[1].(string)] += cost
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

// Add records a call's cost, also when the caller has gone away by now, and reports it for the tenant. Every call is
// paid by the platform until a tenant can bring a key of its own.
func (l *softLedger) Add(ctx context.Context, call *llmgateway.Call) error {
	if cost := call.Usage.GetCostUsd(); cost > 0 {
		telemetry.Count("argus.tenant.llm_cost_usd", cost, map[string]string{"payer": "platform",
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

// rule is one limit and whose calls it counts together.
type rule struct {
	limit *gatewayv1.Limit
	reach gatewayv1.Reach
	fixed bool
}

// gate is one number of a limit, or the pause of a model, that a call has to pass.
type gate struct {
	name   string
	why    string
	rate   llmgateway.Rate
	tokens bool
	pause  bool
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

// pauseKey names the row that says until when a model pauses.
func pauseKey(call *llmgateway.Call) string { return key("pause", call.Provider, call.ModelID()) }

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
	if r.fixed {
		kind = "fixed " + kind
	}
	var out []gate
	if n := r.limit.GetRequestsPerMinute(); n > 0 {
		out = append(out, gate{name: key(kind, owner, r.limit.GetProvider(), r.limit.GetModel(), "requests"),
			rate: llmgateway.Rate(n), why: fmt.Sprintf("%s may ask %s %d times a minute", whose, target(r.limit), n)})
	}
	if n := r.limit.GetTokensPerMinute(); n > 0 {
		out = append(out, gate{name: key(kind, owner, r.limit.GetProvider(), r.limit.GetModel(), "tokens"),
			rate: llmgateway.Rate(n), tokens: true,
			why: fmt.Sprintf("%s may use %d tokens a minute of %s", whose, n, target(r.limit))})
	}
	return out
}

// gates are what a call has to pass, one after the other: the limits of its namespace, then those of its workspace, and
// last those of everybody. So a workspace that waits for its own limit does not hold up the others. The pause comes
// before the limits of everybody, which then spread the calls that waited for its end.
func (l *Limiter) gates(ctx context.Context, call *llmgateway.Call) ([]gate, error) {
	s := scopeOf(ctx, call.Context)
	rules, err := l.rules(ctx, s)
	if err != nil {
		return nil, err
	}
	by := map[gatewayv1.Reach][2][]gate{}
	for _, r := range rules {
		if matches(r.limit, call) {
			pair, wide := by[r.reach], 0
			if r.limit.GetModel() == "" {
				wide = 1
			}
			pair[wide] = append(pair[wide], r.gatesOf(s)...)
			by[r.reach] = pair
		}
	}
	var out []gate
	for _, reach := range []gatewayv1.Reach{gatewayv1.Reach_REACH_NAMESPACE, gatewayv1.Reach_REACH_WORKSPACE,
		gatewayv1.Reach_REACH_EVERYBODY} {
		if reach == gatewayv1.Reach_REACH_EVERYBODY {
			out = append(out, gate{name: pauseKey(call), pause: true,
				why: call.Provider + " gets too many calls to " + call.ModelID()})
		}
		out = append(append(out, by[reach][0]...), by[reach][1]...)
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
		if wait > want.Within || wait > 0 && g.pause && want.Moving {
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

// fixedRules are the limits of the config.
func fixedRules(in []config.Limit, known func(string) bool) ([]rule, error) {
	by := map[gatewayv1.Reach][]*gatewayv1.Limit{}
	var out []rule
	for _, c := range in {
		r := rule{fixed: true, reach: gatewayv1.Reach_REACH_EVERYBODY, limit: &gatewayv1.Limit{Provider: c.Provider,
			Model: c.Model, RequestsPerMinute: c.RequestsPerMinute, TokensPerMinute: c.TokensPerMinute}}
		if c.EachWorkspace {
			r.reach = gatewayv1.Reach_REACH_WORKSPACE
		}
		by[r.reach] = append(by[r.reach], r.limit)
		out = append(out, r)
	}
	for _, limits := range by {
		if err := checkLimits(limits, known); err != nil {
			return nil, fmt.Errorf("models.limits: %w", err)
		}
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

// Show lists the limits that hold in a scope with how long a call would wait for each, and the models that pause.
func (l *Limiter) Show(ctx context.Context, s scope.Scope) (*gatewayv1.LimitsResponse, error) {
	rules, err := l.rules(ctx, s)
	if err != nil {
		return nil, err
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
		if parts := strings.Split(name, "\x1f"); parts[0] == "pause" && m.paused.After(now) {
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
func (h *Handler) Limits(ctx context.Context, r *connect.Request[gatewayv1.LimitsRequest]) (
	*connect.Response[gatewayv1.LimitsResponse], error) {
	if h.Limiter == nil {
		return connect.NewResponse(&gatewayv1.LimitsResponse{}), nil
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	out, err := h.Limiter.Show(ctx, scopeOf(ctx, cc))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// SetLimits replaces the limits of the caller's workspace or namespace. Whoever manages the settings of one namespace
// only cannot set those of the workspace.
func (h *Handler) SetLimits(ctx context.Context, r *connect.Request[gatewayv1.SetLimitsRequest]) (
	*connect.Response[gatewayv1.LimitsResponse], error) {
	if h.Limiter == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("this gateway keeps no limits"))
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	s, reach := scopeOf(ctx, cc), cmp.Or(r.Msg.GetReach(), gatewayv1.Reach_REACH_WORKSPACE)
	switch reach {
	case gatewayv1.Reach_REACH_NAMESPACE:
	case gatewayv1.Reach_REACH_WORKSPACE:
		ok, why, err := access.May(ctx, access.SettingsManage, access.Resource{Tenant: s.Tenant})
		if err != nil {
			return nil, codeOf(err)
		}
		if !ok {
			return nil, connect.NewError(connect.CodePermissionDenied, errors.New(cmp.Or(why, "not allowed")))
		}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("the limits of everybody are in argus.yaml, under models.limits"))
	}
	limits := r.Msg.GetLimits()
	err := checkLimits(limits, h.Gateway.Has)
	if err == nil && len(limits) > maxLimits {
		err = fmt.Errorf("at most %d limits", maxLimits)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	by, _ := access.PrincipalOf(ctx)
	if err := h.Limiter.Set(ctx, s, reach, limits, by.Subject); err != nil {
		return nil, codeOf(err)
	}
	return h.Limits(ctx, connect.NewRequest(&gatewayv1.LimitsRequest{Scope: r.Msg.GetScope()}))
}

// Writing out-of-process plug-ins in Go: providerServer serves any provider value (the same capability interfaces
// the typed adapters implement) as argus.llmgateway.v1.ProviderService, so a plug-in is its provider plus
// ServeProvider.

// providerServer serves one provider as ProviderService.
type providerServer struct {
	Provider llmgateway.Provider
}

var _ llmgatewayv1connect.ProviderServiceHandler = providerServer{}

// errNotServed is returned for a capability the provider does not implement.
var errNotServed = connect.NewError(connect.CodeUnimplemented, errors.New("the provider does not offer this"))

// Describe says what the provider is and which capabilities it serves.
func (s providerServer) Describe(context.Context, *connect.Request[gatewayv1.DescribeRequest]) (
	*connect.Response[gatewayv1.ProviderInfo], error) {
	info := s.Provider.Info()
	out := &gatewayv1.ProviderInfo{Name: info.GetName(), Models: info.GetModels(), Version: info.GetVersion()}
	for _, c := range []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
		gatewayv1.Capability_CAPABILITY_EMBED,
		gatewayv1.Capability_CAPABILITY_DECIDE} {
		if llmgateway.Supports(s.Provider, c) {
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	return connect.NewResponse(out), nil
}

// Generate answers a chat request.
func (s providerServer) Generate(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest]) (
	*connect.Response[gatewayv1.GenerateResponse], error) {
	g, ok := s.Provider.(llmgateway.Generator)
	if !ok {
		return nil, errNotServed
	}
	out, err := g.Generate(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Stream answers a chat request as events. A provider that cannot stream answers once.
func (s providerServer) Stream(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest],
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	if sp, ok := s.Provider.(llmgateway.Streamer); ok {
		return withUsage(sp.Stream(ctx, r.Msg, st.Send))
	}
	g, ok := s.Provider.(llmgateway.Generator)
	if !ok {
		return errNotServed
	}
	out, err := g.Generate(ctx, r.Msg)
	if err != nil {
		return codeOf(err)
	}
	return st.Send(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: out}})
}

// withUsage gives the error of a stream its code. What a broken stream has used goes with it as a detail, where Plugin
// finds it.
func withUsage(err error) error {
	out := codeOf(err)
	var broken *llmgateway.BrokenStream
	if !errors.As(err, &broken) || broken.Usage == nil {
		return out
	}
	var coded *connect.Error
	if !errors.As(out, &coded) {
		return out
	}
	if d, err := connect.NewErrorDetail(broken.Usage); err == nil {
		coded.AddDetail(d)
	}
	return coded
}

// Embed turns texts into vectors.
func (s providerServer) Embed(ctx context.Context, r *connect.Request[gatewayv1.EmbedRequest]) (
	*connect.Response[gatewayv1.EmbedResponse], error) {
	e, ok := s.Provider.(llmgateway.Embedder)
	if !ok {
		return nil, errNotServed
	}
	out, err := e.Embed(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Decide picks one of a closed set of options.
func (s providerServer) Decide(ctx context.Context, r *connect.Request[gatewayv1.DecideRequest]) (
	*connect.Response[gatewayv1.DecideResponse], error) {
	d, ok := s.Provider.(llmgateway.Decider)
	if !ok {
		return nil, errNotServed
	}
	out, err := d.Decide(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// ProviderHandler returns the path and HTTP handler that serve a provider as ProviderService.
func ProviderHandler(p llmgateway.Provider, opts ...connect.HandlerOption) (string, http.Handler) {
	return llmgatewayv1connect.NewProviderServiceHandler(providerServer{Provider: p}, opts...)
}

// ServeProvider serves a provider as a plug-in on addr (gRPC, gRPC-Web and Connect, HTTP/1.1 and cleartext HTTP/2)
// until ctx ends.
func ServeProvider(ctx context.Context, addr string, p llmgateway.Provider) error {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) { return ProviderHandler(p, opts...) })
	return srv.Serve(ctx, addr)
}

// Building the domain from its config: which providers are registered, the routes, the hooks and the ledger.

// Options are what the domain is built with.
type Options struct {
	Models     config.Models
	Own        []llmgateway.Provider // those of the host, next to the ones that Models names
	DB         db.DB
	HTTPClient connect.HTTPClient
}

// Domain is the built domain.
type Domain struct {
	Gateway *llmgateway.Gateway
	Ledger  Ledger
	Limiter *Limiter
	Handler *Handler
}

// Build registers the providers of the config, its routes and the hooks (telemetry, rate limits, retries with
// backoff, the budget cap), after the settings guard that refuses steps a namespace or request turns off. With a
// database the ledger and the limits are in it, else in memory.
func Build(ctx context.Context, o Options) (*Domain, error) {
	s := llmgateway.New(o.Models.Routes)
	if err := register(ctx, s, o); err != nil {
		return nil, err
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
	prices := llmgateway.ClaudePrices.With(o.Models.Prices)
	s.PriceWith(func(model string, u *gatewayv1.Usage) {
		prices.Cost(llmgateway.ClaudeAliases.Lookup(model), u, false)
	})
	return &Domain{Gateway: s, Ledger: ledger, Limiter: limiter,
		Handler: &Handler{Gateway: s, Ledger: ledger, Limiter: limiter, Cap: budget}}, nil
}

// defaultCap is what a run may spend in dollars when nothing else is said.
const defaultCap = 10

// register adds the offline embedder, which is always there, every provider of the config and those of the host.
func register(ctx context.Context, s *llmgateway.Gateway, o Options) error {
	s.Register(NewHash(0))
	for _, c := range o.Models.Providers {
		p, err := provider(ctx, c, o)
		if err != nil {
			return fmt.Errorf("model provider %s: %w", cmp.Or(c.Name, c.Kind), err)
		}
		s.Register(p)
	}
	for _, p := range o.Own {
		if name := p.Info().GetName(); s.Has(name) {
			return fmt.Errorf("two model providers are called %q, give one another name", name)
		}
		s.Register(p)
	}
	return nil
}

// provider makes one provider.
func provider(ctx context.Context, c config.Provider, o Options) (llmgateway.Provider, error) {
	claude := llmgateway.ClaudePrices.With(o.Models.Prices)
	switch c.Kind {
	case config.Anthropic:
		a := AnthropicConfig{BaseURL: c.URL, APIKey: c.Key, Models: c.Models, Prices: claude, Fallbacks: true}
		if c.Bearer {
			a.APIKey, a.AuthToken = "", c.Key
		}
		return NewAnthropic(a), nil
	case config.OpenAI:
		return NewOpenAI(OpenAIConfig{Name: c.Name, BaseURL: c.URL, APIKey: c.Key, Models: c.Models,
			EmbedModel: c.EmbedModel, MaxTokensField: c.MaxTokensField, SendEffort: !c.NoEffort,
			Prices: llmgateway.Prices{}.With(o.Models.Prices)}), nil
	case config.HTTP:
		return NewHTTPJSON(cmp.Or(c.Name, config.HTTP), c.URL, c.Key), nil
	case config.Plugin:
		client := o.HTTPClient
		if client == nil {
			client = rpc.HTTPClient()
		}
		return llmgateway.DialPlugin(ctx, client, c.URL, rpc.ClientOptions()...)
	}
	return nil, fmt.Errorf("unknown kind %q", c.Kind)
}

// Mount serves the domain's handler, for rpc.Server.Mount.
func (d *Domain) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return llmgatewayv1connect.NewLLMGatewayServiceHandler(d.Handler, opts...)
}

// Erase deletes the rate limits of a namespace. What was spent stays, since the bill for it does.
func (d *Domain) Erase(ctx context.Context, s scope.Scope) error {
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, s, gatewayv1.Reach_REACH_NAMESPACE, nil, "")
}

// EraseTenant deletes the rate limits of a workspace.
func (d *Domain) EraseTenant(ctx context.Context, tenant string) error {
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, scope.Scope{Tenant: tenant}, gatewayv1.Reach_REACH_WORKSPACE, nil, "")
}

// Anthropic is the provider adapter for the Anthropic Messages API: system prompt with prompt caching,
// messages, tools, structured output (output_config.format), effort (output_config.effort), a thinking budget,
// server-sent event streaming, usage with cache tokens, cost from the price table, and the server-side refusal fallback
// on the models that support it. It decides through structured generate.

// AnthropicName is the provider's name in routes.
const AnthropicName = "anthropic"

// fallbackBeta is the beta that turns on the server-side refusal fallback.
const fallbackBeta = "server-side-fallback-2026-07-01"

// fallbackModels are the models a refusal is re-run for on a fallback model inside the same request.
var fallbackModels = []string{"claude-opus-5-5", "claude-fable-5-2"}

// AnthropicConfig is the adapter's settings.
type AnthropicConfig struct {
	BaseURL   string
	APIKey    string
	AuthToken string
	Version   string
	Headers   map[string]string
	Models    llmgateway.ModelMap
	Prices    llmgateway.Prices
	Fallbacks bool
	Client    *http.Client
}

// Anthropic calls the Messages API.
type Anthropic struct {
	cfg  AnthropicConfig
	http llmgateway.HTTP
}

// NewAnthropic makes the provider.
func NewAnthropic(cfg AnthropicConfig) *Anthropic {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.anthropic.com"
	}
	if cfg.Version == "" {
		cfg.Version = "2023-06-01"
	}
	if cfg.Prices == nil {
		cfg.Prices = llmgateway.ClaudePrices
	}
	cfg.Models = llmgateway.ClaudeAliases.With(cfg.Models)
	p := &Anthropic{cfg: cfg}
	p.http = llmgateway.HTTP{BaseURL: strings.TrimRight(cfg.BaseURL, "/"), Client: cfg.Client, Headers: p.headers}
	return p
}

// Info describes the provider.
func (p *Anthropic) Info() *gatewayv1.ProviderInfo {
	own := slices.DeleteFunc(llmgateway.SortedKeys(p.cfg.Prices), func(m string) bool {
		return !strings.HasPrefix(m, "claude-")
	})
	return &gatewayv1.ProviderInfo{Name: AnthropicName, Version: p.cfg.Version, Models: own,
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// Price fills in the cost of a usage at the price of the model a request names.
func (p *Anthropic) Price(c gatewayv1.Capability, model string, u *gatewayv1.Usage) {
	p.cfg.Prices.Cost(p.ModelID(c, model), u, true)
}

// ModelID is the id the API knows the model of a request by.
func (p *Anthropic) ModelID(_ gatewayv1.Capability, model string) string {
	return p.cfg.Models.Lookup(model)
}

// headers are the auth and version headers of every request, betas travel in the request context.
func (p *Anthropic) headers(ctx context.Context) (map[string]string, error) {
	h := map[string]string{"anthropic-version": p.cfg.Version}
	maps.Copy(h, p.cfg.Headers)
	if p.cfg.APIKey != "" {
		h["x-api-key"] = p.cfg.APIKey
	} else if p.cfg.AuthToken != "" {
		h["Authorization"] = "Bearer " + p.cfg.AuthToken
	}
	if betas, ok := ctx.Value(betaKey{}).([]string); ok && len(betas) > 0 {
		h["anthropic-beta"] = strings.Join(betas, ",")
	}
	return h, nil
}

type betaKey struct{}

// Generate answers a chat request.
func (p *Anthropic) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	body, betas := p.request(req, false)
	var msg message
	if err := p.http.PostJSON(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body, &msg); err != nil {
		return nil, err
	}
	return p.response(req, &msg), nil
}

// Decide picks one option through a structured generate call.
func (p *Anthropic) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return llmgateway.DecideVia(ctx, p, req)
}

// request builds the Messages API body of a chat request, and the betas it needs.
func (p *Anthropic) request(req *gatewayv1.GenerateRequest, stream bool) (map[string]any, []string) {
	spec := req.GetModel()
	model := p.cfg.Models.Lookup(spec.GetModel())
	opts := llmgateway.OptionsOf(spec, req.GetOptions())
	body := map[string]any{"model": model, "max_tokens": llmgateway.MaxTokens(req, 4096),
		"messages": messages(req.GetMessages())}
	if stream {
		body["stream"] = true
	}
	if req.GetSystem() != "" {
		body["system"] = []any{map[string]any{"type": "text", "text": req.GetSystem(),
			"cache_control": map[string]any{"type": "ephemeral"}}}
	}
	if len(req.GetTools()) > 0 {
		body["tools"] = tools(req.GetTools())
	}
	if oc := outputConfig(spec, req); len(oc) > 0 {
		body["output_config"] = oc
	}
	if th := thinking(spec, opts); th != nil {
		body["thinking"] = th
	}
	if t, ok := llmgateway.Temperature(req); ok {
		body["temperature"] = t
	}
	if len(req.GetStop()) > 0 {
		body["stop_sequences"] = req.GetStop()
	}
	for _, k := range []string{"speed", "inference_geo"} {
		if v := opts[k]; v != "" {
			body[k] = v
		}
	}
	var betas []string
	if p.fallback(model, opts) {
		body["fallbacks"] = "default"
		betas = append(betas, fallbackBeta)
	}
	if b := opts["anthropic_beta"]; b != "" {
		betas = append(betas, strings.Split(b, ",")...)
	}
	return body, betas
}

// fallback tells whether a request opts into the server-side refusal fallback: on by default for the models that
// support it, off with the option fallbacks=off.
func (p *Anthropic) fallback(model string, opts map[string]string) bool {
	if !p.cfg.Fallbacks || opts["fallbacks"] == "off" {
		return false
	}
	for _, m := range fallbackModels {
		if strings.Contains(model, m) {
			return true
		}
	}
	return false
}

// outputConfig carries the effort and the structured output format.
func outputConfig(spec *commonv1.ModelSpec, req *gatewayv1.GenerateRequest) map[string]any {
	oc := map[string]any{}
	if spec.GetEffort() != "" {
		oc["effort"] = spec.GetEffort()
	}
	if s := req.GetOutputSchema(); s != nil {
		oc["format"] = map[string]any{"type": "json_schema", "schema": s.AsMap()}
	}
	return oc
}

// thinking is the thinking setting: a fixed budget when the spec gives one (older models), adaptive when the
// options ask for it, else left to the model's default.
func thinking(spec *commonv1.ModelSpec, opts map[string]string) map[string]any {
	var out map[string]any
	switch {
	case spec.GetThinkingBudgetTokens() > 0:
		out = map[string]any{"type": "enabled", "budget_tokens": spec.GetThinkingBudgetTokens()}
	case opts["thinking"] != "":
		out = map[string]any{"type": opts["thinking"]}
	default:
		return nil
	}
	if d := opts["thinking_display"]; d != "" {
		out["display"] = d
	}
	return out
}

// messages turns the conversation into Messages API messages.
func messages(in []*gatewayv1.Message) []any {
	out := make([]any, 0, len(in))
	for _, m := range in {
		blocks := make([]any, 0, len(m.GetContent()))
		for _, part := range m.GetContent() {
			if b := block(part); b != nil {
				blocks = append(blocks, b)
			}
		}
		out = append(out, map[string]any{"role": m.GetRole(), "content": blocks})
	}
	return out
}

// block turns one content part into a content block.
func block(part *gatewayv1.ContentPart) map[string]any {
	var b map[string]any
	switch x := part.GetPart().(type) {
	case *gatewayv1.ContentPart_Text:
		b = map[string]any{"type": "text", "text": x.Text}
	case *gatewayv1.ContentPart_ToolUse:
		input := llmgateway.StructMap(x.ToolUse.GetInput())
		if input == nil {
			input = map[string]any{}
		}
		b = map[string]any{"type": "tool_use", "id": x.ToolUse.GetId(), "name": x.ToolUse.GetName(), "input": input}
	case *gatewayv1.ContentPart_ToolResult:
		b = map[string]any{"type": "tool_result", "tool_use_id": x.ToolResult.GetToolUseId(),
			"content": x.ToolResult.GetContent(), "is_error": x.ToolResult.GetIsError()}
	case *gatewayv1.ContentPart_ImagePng:
		b = map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png",
			"data": base64.StdEncoding.EncodeToString(x.ImagePng)}}
	default:
		return nil
	}
	if part.GetCache() {
		b["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	return b
}

// tools turns tool definitions into the API's.
func tools(in []*gatewayv1.Tool) []any {
	out := make([]any, 0, len(in))
	for _, t := range in {
		schema := llmgateway.StructMap(t.GetInputSchema())
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{"name": t.GetName(), "description": t.GetDescription(),
			"input_schema": schema})
	}
	return out
}

// message is the API's answer.
type message struct {
	Model      string         `json:"model"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      usage          `json:"usage"`
}

// contentBlock is one block of an answer.
type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

// usage is the API's token counts.
type usage struct {
	InputTokens              int32 `json:"input_tokens"`
	OutputTokens             int32 `json:"output_tokens"`
	CacheReadInputTokens     int32 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int32 `json:"cache_creation_input_tokens"`
}

// response turns an answer into a GenerateResponse with its cost.
func (p *Anthropic) response(req *gatewayv1.GenerateRequest, m *message) *gatewayv1.GenerateResponse {
	out := &gatewayv1.GenerateResponse{Model: m.Model, Provider: AnthropicName, StopReason: m.StopReason,
		Usage: &gatewayv1.Usage{InputTokens: m.Usage.InputTokens, OutputTokens: m.Usage.OutputTokens,
			CacheReadTokens: m.Usage.CacheReadInputTokens, CacheWriteTokens: m.Usage.CacheCreationInputTokens}}
	if out.Model == "" {
		out.Model = p.cfg.Models.Lookup(req.GetModel().GetModel())
	}
	p.cfg.Prices.Cost(out.GetModel(), out.Usage, true)
	for _, b := range m.Content {
		switch b.Type {
		case "text":
			out.Content = append(out.Content, llmgateway.TextPart(b.Text))
		case "tool_use":
			out.Content = append(out.Content, llmgateway.ToolUsePart(b.ID, b.Name, llmgateway.JSONStruct(b.Input)))
		}
	}
	if req.GetOutputSchema() != nil && m.StopReason != "refusal" && m.StopReason != "max_tokens" {
		out.Structured = firstJSON(m.Content)
	}
	return out
}

// firstJSON parses the first text block as the structured answer. An answer that is not JSON gives nil.
func firstJSON(blocks []contentBlock) *structpb.Struct {
	for _, b := range blocks {
		if b.Type == "text" {
			return llmgateway.JSONStruct([]byte(b.Text))
		}
	}
	return nil
}

// Streaming: the Messages API's server-sent events are folded into the same answer Generate returns, and text
// deltas and finished tool uses are passed on as they arrive.

// Stream answers a chat request as a stream of events. The last carries the whole answer.
func (p *Anthropic) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	body, betas := p.request(req, true)
	r, err := p.http.PostStream(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	f := &folder{emit: emit}
	err = llmgateway.ReadSSE(r, f.event)
	if err == nil && !f.done {
		err = &llmgateway.Transient{Err: errors.New("the stream ended before message_stop")}
	}
	f.msg.Content = f.blocks
	resp := p.response(req, &f.msg)
	if err != nil {
		return llmgateway.Broken(req, resp.GetUsage(), f.uncounted(), func(u *gatewayv1.Usage) {
			p.cfg.Prices.Cost(resp.GetModel(), u, true)
		}, err)
	}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: resp}})
}

// folder builds the answer from the events of a stream.
type folder struct {
	emit   func(*gatewayv1.StreamEvent) error
	msg    message
	blocks []contentBlock
	inputs map[int][]byte
	done   bool
}

// uncounted is the generated text that the API has not counted. The count of message_start is a first guess, the one of
// message_delta, which comes with the stop reason, covers everything.
func (f *folder) uncounted() string {
	if f.msg.StopReason != "" {
		return ""
	}
	var out strings.Builder
	for i, b := range f.blocks {
		out.WriteString(b.Text + b.Name + string(f.inputs[i]))
	}
	return out.String()
}

// streamEvent is one event's data.
type streamEvent struct {
	Type         string       `json:"type"`
	Index        int          `json:"index"`
	Message      message      `json:"message"`
	ContentBlock contentBlock `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage usage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// event folds one event in.
func (f *folder) event(ev llmgateway.Event) (bool, error) {
	var e streamEvent
	if err := json.Unmarshal([]byte(ev.Data), &e); err != nil {
		return false, fmt.Errorf("anthropic: unreadable stream event: %w", err)
	}
	switch e.Type {
	case "message_start":
		f.msg = e.Message
	case "content_block_start":
		f.start(e)
	case "content_block_delta":
		return false, f.delta(e)
	case "content_block_stop":
		return false, f.stop(e.Index)
	case "message_delta":
		f.msg.StopReason = e.Delta.StopReason
		mergeUsage(&f.msg.Usage, e.Usage)
	case "message_stop":
		f.done = true
		return true, nil
	case "error":
		return false, streamError(e.Error.Type, e.Error.Message)
	}
	return false, nil
}

// start opens a content block.
func (f *folder) start(e streamEvent) {
	for len(f.blocks) <= e.Index {
		f.blocks = append(f.blocks, contentBlock{})
	}
	f.blocks[e.Index] = e.ContentBlock
}

// delta adds to an open block and passes text on.
func (f *folder) delta(e streamEvent) error {
	if e.Index >= len(f.blocks) {
		return nil
	}
	switch e.Delta.Type {
	case "text_delta":
		f.blocks[e.Index].Text += e.Delta.Text
		return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: e.Delta.Text}})
	case "input_json_delta":
		if f.inputs == nil {
			f.inputs = map[int][]byte{}
		}
		f.inputs[e.Index] = append(f.inputs[e.Index], e.Delta.PartialJSON...)
	}
	return nil
}

// stop closes a block. A finished tool use is passed on.
func (f *folder) stop(i int) error {
	if i >= len(f.blocks) || f.blocks[i].Type != "tool_use" {
		return nil
	}
	b := &f.blocks[i]
	if raw := f.inputs[i]; len(raw) > 0 {
		b.Input = raw
	}
	use := &gatewayv1.ToolUse{Id: b.ID, Name: b.Name, Input: llmgateway.JSONStruct(b.Input)}
	return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_ToolUse{ToolUse: use}})
}

// mergeUsage takes the counts a message_delta reports over those of message_start.
func mergeUsage(dst *usage, src usage) {
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
}

// streamError turns an error event into an error, overload and rate limits are transient.
func streamError(kind, msg string) error {
	err := fmt.Errorf("anthropic: %s: %s", kind, msg)
	switch kind {
	case "overloaded_error", "rate_limit_error", "api_error":
		return &llmgateway.Transient{Err: err, Limited: kind == "rate_limit_error"}
	}
	return err
}

// Openai is the provider adapter for any server that speaks the OpenAI chat completions and embeddings
// API: messages, tools (function calling), structured output (response_format json_schema), reasoning effort,
// streaming with usage, and embeddings. Base URL, key and model ids come from settings, so the same adapter serves
// hosted APIs, gateways and local servers. It decides through structured generate.

// OpenAIName is the provider's default name in routes.
const OpenAIName = "openai"

// OpenAIConfig is the adapter's settings.
type OpenAIConfig struct {
	Name           string
	BaseURL        string
	APIKey         string
	Models         llmgateway.ModelMap
	EmbedModel     string
	MaxTokensField string
	SendEffort     bool
	Prices         llmgateway.Prices
	Client         *http.Client
}

// OpenAI calls an OpenAI-compatible server.
type OpenAI struct {
	cfg  OpenAIConfig
	http llmgateway.HTTP
}

// NewOpenAI makes the provider.
func NewOpenAI(cfg OpenAIConfig) *OpenAI {
	if cfg.Name == "" {
		cfg.Name = OpenAIName
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	if cfg.MaxTokensField == "" {
		cfg.MaxTokensField = "max_tokens"
	}
	if cfg.EmbedModel == "" {
		cfg.EmbedModel = "text-embedding-3-small"
	}
	p := &OpenAI{cfg: cfg}
	p.http = llmgateway.HTTP{BaseURL: strings.TrimRight(cfg.BaseURL, "/"), Client: cfg.Client, Headers: p.headers}
	return p
}

// Info describes the provider.
func (p *OpenAI) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: p.cfg.Name, Models: llmgateway.SortedKeys(p.cfg.Models),
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_EMBED,
			gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// Price fills in the cost of a usage at the price of the model a request names.
func (p *OpenAI) Price(c gatewayv1.Capability, model string, u *gatewayv1.Usage) {
	p.cfg.Prices.Cost(p.ModelID(c, model), u, false)
}

// ModelID is the id the server knows the model of a request by.
func (p *OpenAI) ModelID(c gatewayv1.Capability, model string) string {
	if c == gatewayv1.Capability_CAPABILITY_EMBED {
		return llmgateway.EmbedModel(model, p.cfg.EmbedModel, p.cfg.Models)
	}
	return p.cfg.Models.Lookup(model)
}

// headers carry the key.
func (p *OpenAI) headers(context.Context) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, nil
	}
	return map[string]string{"Authorization": "Bearer " + p.cfg.APIKey}, nil
}

// Generate answers a chat request.
func (p *OpenAI) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	var out completion
	if err := p.http.PostJSON(ctx, "/chat/completions", p.request(req, false), &out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, bodyError(out.Error)
	}
	if len(out.Choices) == 0 {
		return nil, &llmgateway.Transient{Err: errNoChoice}
	}
	c := out.Choices[0]
	return p.response(req, out.Model, c.Message.Content, c.Message.ToolCalls, c.FinishReason, out.Usage), nil
}

// Decide picks one option through a structured generate call.
func (p *OpenAI) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return llmgateway.DecideVia(ctx, p, req)
}

// request builds the chat completions body.
func (p *OpenAI) request(req *gatewayv1.GenerateRequest, stream bool) map[string]any {
	spec := req.GetModel()
	opts := llmgateway.OptionsOf(spec, req.GetOptions())
	body := map[string]any{"model": p.cfg.Models.Lookup(spec.GetModel()), "messages": openaiMessages(req)}
	if n := llmgateway.MaxTokens(req, 0); n > 0 {
		body[p.cfg.MaxTokensField] = n
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.GetTools()) > 0 {
		body["tools"] = openaiTools(req.GetTools())
	}
	if s := req.GetOutputSchema(); s != nil {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "output", "schema": s.AsMap(), "strict": opts["strict"] != "false"}}
	}
	if p.cfg.SendEffort && spec.GetEffort() != "" && opts["reasoning_effort"] != "off" {
		body["reasoning_effort"] = spec.GetEffort()
	}
	if t, ok := llmgateway.Temperature(req); ok {
		body["temperature"] = t
	}
	if len(req.GetStop()) > 0 {
		body["stop"] = req.GetStop()
	}
	return body
}

// openaiMessages turns the system prompt and the conversation into chat messages, tool results become tool messages.
func openaiMessages(req *gatewayv1.GenerateRequest) []any {
	var out []any
	if req.GetSystem() != "" {
		out = append(out, map[string]any{"role": "system", "content": req.GetSystem()})
	}
	for _, m := range req.GetMessages() {
		var parts, calls []any
		for _, part := range m.GetContent() {
			switch x := part.GetPart().(type) {
			case *gatewayv1.ContentPart_Text:
				parts = append(parts, map[string]any{"type": "text", "text": x.Text})
			case *gatewayv1.ContentPart_ImagePng:
				url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(x.ImagePng)
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
			case *gatewayv1.ContentPart_ToolUse:
				calls = append(calls, toolCall(x.ToolUse))
			case *gatewayv1.ContentPart_ToolResult:
				out = append(out, map[string]any{"role": "tool", "tool_call_id": x.ToolResult.GetToolUseId(),
					"content": x.ToolResult.GetContent()})
			}
		}
		if len(parts) == 0 && len(calls) == 0 {
			continue
		}
		msg := map[string]any{"role": m.GetRole(), "content": content(parts)}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		out = append(out, msg)
	}
	return out
}

// content sends text-only content as a plain string, which every compatible server reads.
func content(parts []any) any {
	var b strings.Builder
	for _, p := range parts {
		m := p.(map[string]any)
		if m["type"] != "text" {
			return parts
		}
		b.WriteString(m["text"].(string))
	}
	return b.String()
}

// toolCall turns a tool use of an earlier turn into a tool call.
func toolCall(u *gatewayv1.ToolUse) map[string]any {
	args, _ := json.Marshal(llmgateway.StructMap(u.GetInput()))
	if u.GetInput() == nil {
		args = []byte("{}")
	}
	return map[string]any{"id": u.GetId(), "type": "function",
		"function": map[string]any{"name": u.GetName(), "arguments": string(args)}}
}

// openaiTools turns tool definitions into functions.
func openaiTools(in []*gatewayv1.Tool) []any {
	out := make([]any, 0, len(in))
	for _, t := range in {
		params := llmgateway.StructMap(t.GetInputSchema())
		if params == nil {
			params = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.GetName(), "description": t.GetDescription(), "parameters": params}})
	}
	return out
}

// completion is a chat completions answer.
type completion struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []wireCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error any        `json:"error"`
}

// wireCall is a tool call as the API sends it.
type wireCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// wireUsage is the API's token counts, cached prompt tokens are part of the prompt tokens. Cost is what the call was
// charged in dollars, which some servers (OpenRouter) add.
type wireUsage struct {
	Cost                float64 `json:"cost"`
	PromptTokens        int32   `json:"prompt_tokens"`
	CompletionTokens    int32   `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int32 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// stopReasons maps finish reasons onto the contract's stop reasons.
var stopReasons = map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use",
	"function_call": "tool_use", "content_filter": "refusal"}

// response builds a GenerateResponse.
func (p *OpenAI) response(req *gatewayv1.GenerateRequest, model, text string, calls []wireCall, finish string,
	u *wireUsage) *gatewayv1.GenerateResponse {
	if model == "" {
		model = p.cfg.Models.Lookup(req.GetModel().GetModel())
	}
	out := &gatewayv1.GenerateResponse{Model: model, Provider: p.cfg.Name, StopReason: finish,
		Usage: &gatewayv1.Usage{}}
	if r, ok := stopReasons[finish]; ok {
		out.StopReason = r
	}
	if u != nil {
		cached := u.PromptTokensDetails.CachedTokens
		out.Usage = &gatewayv1.Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached,
			OutputTokens: u.CompletionTokens}
	}
	p.cfg.Prices.Cost(model, out.Usage, false)
	if u != nil && u.Cost > 0 {
		out.Usage.CostUsd = u.Cost
	}
	if text != "" {
		out.Content = append(out.Content, llmgateway.TextPart(text))
	}
	for _, c := range calls {
		out.Content = append(out.Content, llmgateway.ToolUsePart(c.ID, c.Function.Name, args(c.Function.Arguments)))
	}
	if req.GetOutputSchema() != nil && out.StopReason == "end_turn" {
		out.Structured = llmgateway.JSONStruct([]byte(text))
	}
	return out
}

// args parses a tool call's arguments.
func args(s string) *structpb.Struct {
	if st := llmgateway.JSONStruct([]byte(s)); st != nil {
		return st
	}
	return &structpb.Struct{}
}

// Embeddings and streaming for the OpenAI-compatible adapter.

// errNoChoice is returned for an answer without choices.
var errNoChoice = errors.New("openai: the answer has no choices")

// errCut is returned for a stream that ended before the answer was finished.
var errCut = errors.New("openai: the stream ended before the answer was finished")

// Embed turns texts into vectors with the embeddings endpoint.
func (p *OpenAI) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	model := llmgateway.EmbedModel(req.GetModel().GetModel(), p.cfg.EmbedModel, p.cfg.Models)
	body := map[string]any{"model": model, "input": req.GetTexts(), "encoding_format": "float"}
	var out struct {
		Model string `json:"model"`
		Data  []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int32 `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/embeddings", body, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(req.GetTexts()) {
		return nil, fmt.Errorf("openai: %d vectors for %d texts", len(out.Data), len(req.GetTexts()))
	}
	vecs := make([]*gatewayv1.Vector, len(out.Data))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, fmt.Errorf("openai: vector index %d out of range", d.Index)
		}
		vecs[d.Index] = &gatewayv1.Vector{Values: d.Embedding}
	}
	if out.Model == "" {
		out.Model = model
	}
	u := &gatewayv1.Usage{InputTokens: out.Usage.PromptTokens}
	p.cfg.Prices.Cost(out.Model, u, false)
	return &gatewayv1.EmbedResponse{Vectors: vecs, Model: out.Model, Provider: p.cfg.Name, Usage: u}, nil
}

// chunk is one streamed chat completion chunk.
type chunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content   string     `json:"content"`
			ToolCalls []wireCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error any        `json:"error"`
}

// Stream answers a chat request as events: text deltas as they come, tool uses and the whole answer at the end.
func (p *OpenAI) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	r, err := p.http.PostStream(ctx, "/chat/completions", p.request(req, true))
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	acc := &accumulator{emit: emit}
	err = llmgateway.ReadSSE(r, acc.event)
	if err == nil && !acc.done && acc.finish == "" {
		err = &llmgateway.Transient{Err: errCut}
	}
	resp := p.response(req, acc.model, acc.text, acc.calls, acc.finish, acc.usage)
	if err == nil {
		err = emitToolUses(resp, emit)
	}
	if err != nil {
		return llmgateway.Broken(req, resp.GetUsage(), acc.uncounted(), func(u *gatewayv1.Usage) {
			p.cfg.Prices.Cost(resp.GetModel(), u, false)
		}, err)
	}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: resp}})
}

// emitToolUses passes on the tool uses of an answer.
func emitToolUses(resp *gatewayv1.GenerateResponse, emit func(*gatewayv1.StreamEvent) error) error {
	for _, part := range resp.GetContent() {
		if use := part.GetToolUse(); use != nil {
			if err := emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_ToolUse{ToolUse: use}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// accumulator folds stream chunks into one answer.
type accumulator struct {
	emit   func(*gatewayv1.StreamEvent) error
	model  string
	text   string
	finish string
	calls  []wireCall
	usage  *wireUsage
	done   bool
}

// uncounted is the generated text that the server has not counted, none once it has sent the usage.
func (a *accumulator) uncounted() string {
	if a.usage != nil {
		return ""
	}
	var out strings.Builder
	out.WriteString(a.text)
	for _, c := range a.calls {
		out.WriteString(c.Function.Name + c.Function.Arguments)
	}
	return out.String()
}

// bodyError turns the error that a server sends inside an answer or a stream into a Go error. The server had accepted
// the request by then, so it is transient unless the server blames the request. OpenRouter says there too that a
// provider behind it gets too many calls.
func bodyError(e any) error {
	msg, kind, code := fmt.Sprint(e), "", ""
	if m, ok := e.(map[string]any); ok {
		kind, _ = m["type"].(string)
		code = fmt.Sprint(m["code"])
		if s, ok := m["message"].(string); ok {
			msg = s
		}
	}
	err := fmt.Errorf("openai: the server failed: %s", msg)
	if kind == "invalid_request_error" {
		return err
	}
	return &llmgateway.Transient{Err: err, Limited: code == "429" || code == "rate_limit_exceeded"}
}

// event folds one chunk in.
func (a *accumulator) event(ev llmgateway.Event) (bool, error) {
	if ev.Data == "[DONE]" {
		a.done = true
		return true, nil
	}
	var c chunk
	if err := json.Unmarshal([]byte(ev.Data), &c); err != nil {
		return false, fmt.Errorf("openai: unreadable stream chunk: %w", err)
	}
	if c.Error != nil {
		return false, bodyError(c.Error)
	}
	if c.Model != "" {
		a.model = c.Model
	}
	if c.Usage != nil {
		a.usage = c.Usage
	}
	for _, ch := range c.Choices {
		if ch.FinishReason != "" {
			a.finish = ch.FinishReason
		}
		a.addCalls(ch.Delta.ToolCalls)
		if ch.Delta.Content == "" {
			continue
		}
		a.text += ch.Delta.Content
		delta := &gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: ch.Delta.Content}}
		if err := a.emit(delta); err != nil {
			return false, err
		}
	}
	return false, nil
}

// addCalls merges tool call fragments by their index.
func (a *accumulator) addCalls(parts []wireCall) {
	for _, d := range parts {
		for len(a.calls) <= d.Index {
			a.calls = append(a.calls, wireCall{Index: len(a.calls)})
		}
		c := &a.calls[d.Index]
		if d.ID != "" {
			c.ID = d.ID
		}
		c.Function.Name += d.Function.Name
		c.Function.Arguments += d.Function.Arguments
	}
}

// Httpjson is the example of a provider that speaks plain JSON over HTTP, written on the shared helper in
// about a hundred lines: POST /chat, /embed and /decide on one base URL with a bearer token. Copy it to add an
// upstream, the helper already marks 429 and 5xx answers transient with their Retry-After.

// HTTPJSON calls a JSON-over-HTTP upstream.
type HTTPJSON struct {
	name string
	http llmgateway.HTTP
}

// NewHTTPJSON makes the provider under a name, for a base URL and an optional bearer token.
func NewHTTPJSON(name, baseURL, token string) *HTTPJSON {
	h := llmgateway.HTTP{BaseURL: strings.TrimRight(baseURL, "/"),
		Headers: func(context.Context) (map[string]string, error) {
			if token == "" {
				return nil, nil
			}
			return map[string]string{"Authorization": "Bearer " + token}, nil
		}}
	return &HTTPJSON{name: name, http: h}
}

// Info describes the provider.
func (p *HTTPJSON) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: p.name,
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_EMBED, gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// httpjsonWireUsage is the upstream's token counts and cost.
type httpjsonWireUsage struct {
	InputTokens  int32   `json:"input_tokens"`
	OutputTokens int32   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// usage converts the upstream's usage.
func (u httpjsonWireUsage) usage() *gatewayv1.Usage {
	return &gatewayv1.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CostUsd: u.CostUSD}
}

// wireMessage is one turn as the upstream reads it.
type wireMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Generate posts {model, effort, system, messages, max_tokens, schema} to /chat.
func (p *HTTPJSON) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	msgs := make([]wireMessage, 0, len(req.GetMessages()))
	for _, m := range req.GetMessages() {
		msgs = append(msgs, wireMessage{Role: m.GetRole(), Text: llmgateway.TextOf(m.GetContent())})
	}
	in := map[string]any{"model": req.GetModel().GetModel(), "effort": req.GetModel().GetEffort(),
		"system": req.GetSystem(), "messages": msgs, "max_tokens": llmgateway.MaxTokens(req, 0),
		"schema": llmgateway.StructMap(req.GetOutputSchema())}
	var out struct {
		Text       string            `json:"text"`
		Structured map[string]any    `json:"structured"`
		StopReason string            `json:"stop_reason"`
		Model      string            `json:"model"`
		Usage      httpjsonWireUsage `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/chat", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(out.Text)},
		Model:      out.Model,
		StopReason: out.StopReason, Provider: p.name, Usage: out.Usage.usage()}
	if out.Structured != nil {
		resp.Structured = llmgateway.MapStruct(out.Structured)
	}
	return resp, nil
}

// Embed posts {model, texts, purpose} to /embed.
func (p *HTTPJSON) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "texts": req.GetTexts(), "purpose": req.GetPurpose()}
	var out struct {
		Vectors [][]float32       `json:"vectors"`
		Model   string            `json:"model"`
		Usage   httpjsonWireUsage `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/embed", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.EmbedResponse{Model: out.Model, Provider: p.name, Usage: out.Usage.usage()}
	for _, v := range out.Vectors {
		resp.Vectors = append(resp.Vectors, &gatewayv1.Vector{Values: v})
	}
	return resp, nil
}

// Decide posts {model, question, options, options_help, input} to /decide.
func (p *HTTPJSON) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "question": req.GetQuestion(),
		"options": req.GetOptions(), "options_help": req.GetOptionsHelp(), "input": req.GetInput()}
	var out struct {
		Choice    string             `json:"choice"`
		Scores    map[string]float64 `json:"scores"`
		Rationale string             `json:"rationale"`
		Usage     httpjsonWireUsage  `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/decide", in, &out); err != nil {
		return nil, err
	}
	return &gatewayv1.DecideResponse{Choice: out.Choice, Scores: out.Scores, Rationale: out.Rationale,
		Provider: p.name, Usage: out.Usage.usage()}, nil
}

// Hash is the offline embedding provider: the pinned hashing embedder of internal/kit/textutil, served as
// provider "hash" so that core embeds with no model, no network and no key. It captures lexical similarity only.

// HashName is the provider's name in routes.
const HashName = llmgateway.HashProvider

// Hash embeds with the hashing embedder.
type Hash struct {
	emb *textutil.LabelEmbedder
}

// NewHash makes the provider with dim dimensions.
func NewHash(dim int) *Hash {
	if dim <= 0 {
		dim = 1024
	}
	return &Hash{emb: textutil.NewLabelEmbedder(dim)}
}

// Info describes the provider.
func (p *Hash) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: HashName, Version: p.emb.Version(), Models: []string{p.emb.Version()},
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_EMBED}}
}

// Embed returns the unit vector of every text. It costs nothing.
func (p *Hash) Embed(_ context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{Model: p.emb.Version(), Provider: HashName, Usage: &gatewayv1.Usage{}}
	for _, t := range req.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: p.emb.Embed(t)})
	}
	return out, nil
}
