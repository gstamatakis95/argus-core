// The budget cap. Before a call is made, the ledger sets aside the most it can cost, and only if that still fits under
// the cap next to what was spent and what other calls have set aside. When the call ends, its real cost takes the place
// of what was set aside. So calls that run at the same time cannot pass the cap together.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Ledger keeps what each run has spent on models, and what its calls under way may still cost.
type Ledger interface {
	// Spent returns a run's spend, without what is set aside.
	Spent(ctx context.Context, runID string) (float64, error)
	// Reserve sets usd aside for a call if the room of its run Fits it, and puts the name of the hold on the call. The
	// check and the hold are one step, for every process that shares the ledger. A call that may cost nothing needs no
	// hold.
	Reserve(ctx context.Context, call *Call, usd, limit float64) (Room, error)
	// Add records a call's cost and ends its hold, both or neither.
	Add(ctx context.Context, call *Call) error
	// Release ends the hold of a call that cost nothing.
	Release(ctx context.Context, call *Call) error
}

// Room is what a run had used of its cap when a call asked for its share.
type Room struct {
	Spent float64
	Held  float64
	OK    bool
}

// rounding is how far a sum of costs may be off.
const rounding = 1e-9

// Fits says whether a call that may cost usd stays within a limit, and returns the room with the answer in OK. Once the
// limit is spent, free calls are refused as well.
func (r Room) Fits(usd, limit float64) Room {
	r.OK = r.Spent < limit && (usd <= 0 || r.Spent+r.Held+usd <= limit+rounding)
	return r
}

// ErrBudget is returned when a call could go over the run's budget.
var ErrBudget = errors.New("llm: the budget cap is reached")

const (
	// budgetWait is how long a call waits for others of its run to end, when it would fit without them.
	budgetWait = 2 * time.Minute
	// firstLook and longestLook are the waits between two looks at the ledger, which double from one to the other.
	firstLook   = 50 * time.Millisecond
	longestLook = 2 * time.Second
)

// Budget refuses the calls of a run that could take it over its cap, and records the cost of every call that was paid,
// also of one that broke off or whose answer was refused. Use it as the last hook that can refuse a call.
type Budget struct {
	Ledger     Ledger
	DefaultCap float64
	// Wait is how long a call waits for others of its run to end when only they stand in its way, 2 minutes when 0.
	Wait time.Duration
}

// Name names the hook.
func (Budget) Name() string { return "budget" }

// BeforeRequest sets aside the most a call can cost. A call that does not fit waits while others of its run are under
// way, since most cost less than was set aside for them. It is refused when it would not fit after them either.
func (b Budget) BeforeRequest(ctx context.Context, call *Call) error {
	limit := call.Context.GetBudgetUsd()
	if limit <= 0 {
		limit = b.DefaultCap
	}
	if limit <= 0 {
		return nil
	}
	usd := 0.0
	if call.Response == nil {
		usd = call.AtMost()
	}
	wait := b.Wait
	if wait <= 0 {
		wait = budgetWait
	}
	end := time.Now().Add(wait)
	for look := firstLook; ; look = min(2*look, longestLook) {
		room, err := b.Ledger.Reserve(ctx, call, usd, limit)
		if err != nil || room.OK {
			return err
		}
		alone := Room{Spent: room.Spent}.Fits(usd, limit)
		if !alone.OK || !time.Now().Before(end) {
			return refused(call, room, usd, limit)
		}
		if err := basic.Sleep(ctx, look); err != nil {
			return err
		}
	}
}

// refused counts a refusal and words it.
func refused(call *Call, room Room, usd, limit float64) error {
	telemetry.Count("argus.llm.budget_exceeded", 1, map[string]string{"step": call.Context.GetStep()})
	if room.Spent >= limit {
		return fmt.Errorf("%w: spent $%.4g of $%.4g", ErrBudget, room.Spent, limit)
	}
	return fmt.Errorf("%w: spent $%.4g of $%.4g, calls under way may cost $%.4g and this one up to $%.4g", ErrBudget,
		room.Spent, limit, room.Held, usd)
}

// AfterAttempt puts the real cost in the place of what was set aside, or gives it back when nothing was paid.
func (b Budget) AfterAttempt(ctx context.Context, call *Call) error {
	var err error
	switch {
	case call.Response != nil || call.Usage != nil:
		err = b.Ledger.Add(ctx, call)
	case call.Hold != "":
		err = b.Ledger.Release(ctx, call)
	}
	call.Hold = ""
	return err
}

// Holds are the sums set aside in memory, for ledgers that keep them there. The owner guards it with its lock.
type Holds[K comparable] struct {
	last int64
	by   map[K]map[string]float64
}

// Sum is what is set aside under a key.
func (h *Holds[K]) Sum(key K) float64 {
	total := 0.0
	for _, usd := range h.by[key] {
		total += usd
	}
	return total
}

// Take sets a sum aside and returns its name.
func (h *Holds[K]) Take(key K, usd float64) string {
	if h.by == nil {
		h.by = map[K]map[string]float64{}
	}
	if h.by[key] == nil {
		h.by[key] = map[string]float64{}
	}
	h.last++
	id := strconv.FormatInt(h.last, 10)
	h.by[key][id] = usd
	return id
}

// End gives back what a name stands for.
func (h *Holds[K]) End(key K, id string) {
	delete(h.by[key], id)
	if len(h.by[key]) == 0 {
		delete(h.by, key)
	}
}

// MemoryLedger is a ledger in memory, for tests and one-off runs.
type MemoryLedger struct {
	mu     sync.Mutex
	byRun  map[string]float64
	byStep map[string]float64
	holds  Holds[string]
}

// Spent returns a run's spend.
func (m *MemoryLedger) Spent(_ context.Context, runID string) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byRun[runID], nil
}

// Reserve sets a call's share aside when it fits.
func (m *MemoryLedger) Reserve(_ context.Context, call *Call, usd, limit float64) (Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := call.Context.GetRunId()
	room := Room{Spent: m.byRun[run], Held: m.holds.Sum(run)}.Fits(usd, limit)
	if room.OK && usd > 0 {
		call.Hold = m.holds.Take(run, usd)
	}
	return room, nil
}

// Add records a call's cost and ends its hold.
func (m *MemoryLedger) Add(_ context.Context, call *Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byRun == nil {
		m.byRun, m.byStep = map[string]float64{}, map[string]float64{}
	}
	cost, run := call.Usage.GetCostUsd(), call.Context.GetRunId()
	m.byRun[run] += cost
	m.byStep[call.Context.GetStep()] += cost
	m.holds.End(run, call.Hold)
	return nil
}

// Release ends a call's hold.
func (m *MemoryLedger) Release(_ context.Context, call *Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds.End(call.Context.GetRunId(), call.Hold)
	return nil
}

// Totals returns the spend by step.
func (m *MemoryLedger) Totals() *gatewayv1.SpendResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}}
	for k, v := range m.byStep {
		out.ByStep[k] = v
		out.TotalUsd += v
	}
	return out
}
