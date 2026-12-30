// The spend ledger behind the budget hook and the Spend call: in memory for a single process, or in the database so a
// cap holds across runs and processes. Spend is kept per scope. For the Spend report a run id of "" means all of the
// scope's spend, for the budget cap it means this month's calls that named no run.

package llmgateway

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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

// memoryLedger keeps spend in memory.
type memoryLedger struct {
	mu      sync.Mutex
	entries []entry
	holds   port.Holds[runKey]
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
func (m *memoryLedger) Reserve(ctx context.Context, call *port.Call, usd, limit float64) (port.Room, error) {
	k := keyOf(ctx, call.Context)
	m.mu.Lock()
	defer m.mu.Unlock()
	room := port.Room{Spent: m.spent(k), Held: m.holds.Sum(k)}.Fits(usd, limit)
	if room.OK && usd > 0 {
		call.Hold = m.holds.Take(k, usd)
	}
	return room, nil
}

// Release ends a call's hold.
func (m *memoryLedger) Release(ctx context.Context, call *port.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds.End(keyOf(ctx, call.Context), call.Hold)
	return nil
}

// Add records a call's cost and ends its hold.
func (m *memoryLedger) Add(ctx context.Context, call *port.Call) error {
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
func (l dbLedger) Reserve(ctx context.Context, call *port.Call, usd, limit float64) (port.Room, error) {
	s, run, id := scopeOf(ctx, call.Context), call.Context.GetRunId(), ""
	var room port.Room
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
		if room = (port.Room{Spent: spent, Held: held}).Fits(usd, limit); !room.OK || usd <= 0 {
			return nil
		}
		id, err = l.take(ctx, tx, run, usd)
		return err
	})
	if err != nil {
		return port.Room{}, fmt.Errorf("the spend ledger cannot be used: %w", err)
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
func (l dbLedger) Release(ctx context.Context, call *port.Call) error {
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
func (l dbLedger) Add(ctx context.Context, call *port.Call) error {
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
		telemetry.Count("argus.llm.ledger_errors", 1, map[string]string{"op": "add"})
		slog.ErrorContext(ctx, "the cost of a model call is missing from the spend ledger", "error", err,
			"failures", l.failed.Add(1), "step", call.Context.GetStep(), "run", call.Context.GetRunId(),
			"model", call.Model, "cost_usd", call.Usage.GetCostUsd())
	}
	return nil
}

// Release ends a call's hold, also when the caller has gone away by now. A hold that cannot be ended counts until its
// lease is over, so the cap holds and nothing else depends on it.
func (l *softLedger) Release(ctx context.Context, call *port.Call) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := l.Ledger.Release(write, call); err != nil {
		telemetry.Count("argus.llm.ledger_errors", 1, map[string]string{"op": "release"})
		slog.WarnContext(ctx, "a failed model call still counts toward the budget for a while", "error", err,
			"step", call.Context.GetStep(), "run", call.Context.GetRunId())
	}
	return nil
}
