// The spend ledger behind the budget hook and the Spend call: in memory for a single process, or in the database so a
// cap holds across runs and processes, as the Python ledger file did. Spend is kept per scope. For the Spend report a
// run id of "" means all of the scope's spend, for the budget cap it means this month's calls that named no run.

package llmgateway

import (
	"context"
	"embed"
	"io/fs"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// Schema is the domain's Postgres schema.
const Schema = "llm"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the domain's SQL migrations, apply store.Migrations() with them, for scope_wall.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Ledger is a spend ledger that can also report spend.
type Ledger interface {
	port.Ledger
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

// MemoryLedger keeps spend in memory.
type MemoryLedger struct {
	mu      sync.Mutex
	entries []entry
}

// Spent returns a run's spend in the context's scope, that of this month's calls without a run when runID is "".
func (m *MemoryLedger) Spent(ctx context.Context, runID string) (float64, error) {
	s := scopeOf(ctx, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	total, since := 0.0, capStart(runID, time.Now())
	for _, e := range m.entries {
		if e.scope == s && e.run == runID && !e.at.Before(since) {
			total += e.cost
		}
	}
	return total, nil
}

// Add records a call's cost.
func (m *MemoryLedger) Add(ctx context.Context, call *port.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, entry{at: time.Now(), scope: scopeOf(ctx, call.Context), run: call.Context.GetRunId(),
		step: call.Context.GetStep(), model: call.Model, cost: call.Usage.GetCostUsd(),
		in: int64(call.Usage.GetInputTokens()), out: int64(call.Usage.GetOutputTokens())})
	return nil
}

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (m *MemoryLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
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
func (m *MemoryLedger) Totals(ctx context.Context) (Totals, error) {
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

// DBLedger keeps spend in the domain's database.
type DBLedger struct {
	DB db.DB
}

// ofRun filters the calls of a run, all of the scope's when runID is "".
func ofRun(runID string) expr.Expr {
	if runID == "" {
		return nil
	}
	return expr.Eq("run_id", runID)
}

// Spent returns a run's spend in the context's scope, that of this month's calls without a run when runID is "".
func (l DBLedger) Spent(ctx context.Context, runID string) (float64, error) {
	var total float64
	counts := expr.Eq("run_id", runID)
	if since := capStart(runID, time.Now()); !since.IsZero() {
		counts = expr.And(counts, expr.Ge("at", since))
	}
	err := l.DB.InTx(ctx, scopeOf(ctx, nil), func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, spend, counts, nil, db.Agg{Fn: "sum", Col: "cost_usd"})
		if err == nil {
			total = got[0].Aggs[0].(float64)
		}
		return err
	})
	return total, err
}

// Add records a call.
func (l DBLedger) Add(ctx context.Context, call *port.Call) error {
	u, cc := call.Usage, call.Context
	r := db.Row{"at": time.Now(), "run_id": cc.GetRunId(), "step": cc.GetStep(), "provider": call.Provider,
		"model": call.Model, "input_tokens": u.GetInputTokens(), "output_tokens": u.GetOutputTokens(),
		"cache_read_tokens": u.GetCacheReadTokens(), "cache_write_tokens": u.GetCacheWriteTokens(),
		"cost_usd": u.GetCostUsd()}
	return l.DB.InTx(ctx, scopeOf(ctx, cc), func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, spend, spend.Names()[1:], []db.Row{r})
		return err
	})
}

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (l DBLedger) Spend(ctx context.Context, runID string) (*gatewayv1.SpendResponse, error) {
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
func (l DBLedger) Totals(ctx context.Context) (Totals, error) {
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
	port.Ledger
	failed atomic.Int64
}

// Add records a call's cost, also when the caller has gone away by now, and reports it for the tenant. Every call is
// paid by the platform until a tenant can bring a key of its own.
func (l *softLedger) Add(ctx context.Context, call *port.Call) error {
	if cost := call.Usage.GetCostUsd(); cost > 0 {
		telemetry.Count("argus.tenant.llm_cost_usd", cost, map[string]string{"payer": "platform",
			"tenant": scopeOf(ctx, call.Context).Tenant})
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := l.Ledger.Add(write, call); err != nil {
		slog.ErrorContext(ctx, "the cost of a model call is missing from the spend ledger", "error", err,
			"failures", l.failed.Add(1), "step", call.Context.GetStep(), "run", call.Context.GetRunId(),
			"model", call.Model, "cost_usd", call.Usage.GetCostUsd())
	}
	return nil
}
