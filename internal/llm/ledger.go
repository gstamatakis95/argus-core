// The spend ledger behind the budget hook and the Spend call: in memory for a single process, or in Postgres so a
// cap holds across runs and processes, as the Python ledger file did. Spend is kept per scope; a run id of ""
// means all of the scope's spend.

package llm

import (
	"context"
	"embed"
	"io/fs"
	"sync"

	"github.com/jackc/pgx/v5"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	port "github.com/gstamatakis95/argus-core/ports/llm"
)

// Schema is the domain's Postgres schema.
const Schema = "llm"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the domain's SQL migrations; apply store.Migrations() with them, for scope_wall.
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
	Spend(ctx context.Context, runID string) (*llmv1.SpendResponse, error)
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
func scopeOf(ctx context.Context, cc *llmv1.CallContext) scope.Scope {
	if s, ok := scope.From(ctx); ok {
		return s
	}
	if s, err := scope.New(cc.GetScope().GetTenant(), cc.GetScope().GetNamespace()); err == nil {
		return s
	}
	return scope.Default
}

// entry is one answered call in memory.
type entry struct {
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

// Spent returns a run's spend in the context's scope.
func (m *MemoryLedger) Spent(ctx context.Context, runID string) (float64, error) {
	r, err := m.Spend(ctx, runID)
	return r.GetTotalUsd(), err
}

// Add records a call's cost.
func (m *MemoryLedger) Add(ctx context.Context, call *port.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, entry{scope: scopeOf(ctx, call.Context), run: call.Context.GetRunId(),
		step: call.Context.GetStep(), model: call.Model, cost: call.Usage.GetCostUsd(),
		in: int64(call.Usage.GetInputTokens()), out: int64(call.Usage.GetOutputTokens())})
	return nil
}

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (m *MemoryLedger) Spend(ctx context.Context, runID string) (*llmv1.SpendResponse, error) {
	s := scopeOf(ctx, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &llmv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{}}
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

// PGLedger keeps spend in the domain's Postgres schema.
type PGLedger struct {
	DB *db.DB
}

// Spent returns a run's spend in the context's scope.
func (l PGLedger) Spent(ctx context.Context, runID string) (float64, error) {
	var total float64
	s := scopeOf(ctx, nil)
	err := l.DB.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(sum(cost_usd), 0) FROM spend
			WHERE tenant = $1 AND namespace = $2 AND ($3 = '' OR run_id = $3)`, s.Tenant, s.Namespace,
			runID).Scan(&total)
	})
	return total, err
}

// Add records a call.
func (l PGLedger) Add(ctx context.Context, call *port.Call) error {
	u, cc := call.Usage, call.Context
	s := scopeOf(ctx, cc)
	return l.DB.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO spend (tenant, namespace, run_id, step, provider, model, input_tokens,
			output_tokens, cache_read_tokens, cache_write_tokens, cost_usd)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, s.Tenant, s.Namespace, cc.GetRunId(),
			cc.GetStep(), call.Provider, call.Model, u.GetInputTokens(), u.GetOutputTokens(), u.GetCacheReadTokens(),
			u.GetCacheWriteTokens(), u.GetCostUsd())
		return err
	})
}

// Spend sums a run's spend, or the scope's when runID is "", by step and by model.
func (l PGLedger) Spend(ctx context.Context, runID string) (*llmv1.SpendResponse, error) {
	out := &llmv1.SpendResponse{ByStep: map[string]float64{}, ByModel: map[string]float64{}}
	s := scopeOf(ctx, nil)
	err := l.DB.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT step, model, sum(cost_usd) FROM spend
			WHERE tenant = $1 AND namespace = $2 AND ($3 = '' OR run_id = $3) GROUP BY step, model`, s.Tenant,
			s.Namespace, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var step, model string
			var cost float64
			if err := rows.Scan(&step, &model, &cost); err != nil {
				return err
			}
			out.TotalUsd += cost
			out.ByStep[step] += cost
			out.ByModel[model] += cost
		}
		return rows.Err()
	})
	return out, err
}

// Totals sums the scope's calls.
func (l PGLedger) Totals(ctx context.Context) (Totals, error) {
	var t Totals
	s := scopeOf(ctx, nil)
	err := l.DB.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0),
			coalesce(sum(cost_usd), 0) FROM spend WHERE tenant = $1 AND namespace = $2`, s.Tenant,
			s.Namespace).Scan(&t.Calls, &t.InputTokens, &t.OutputTokens, &t.CostUSD)
	})
	return t, err
}
