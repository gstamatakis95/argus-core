// The limiter behind the rate limits: it keeps in the database when the next call may be made, so the limits hold for
// all processes that share it. A limit is one row with one moment in it, however many calls there are, and a call that
// has to wait is told for how long, so nobody asks again and again.

package llmgateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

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

var _ port.Limiter = (*Limiter)(nil)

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
	rate   port.Rate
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
func pauseKey(call *port.Call) string { return key("pause", call.Provider, call.ModelID()) }

// matches tells whether a limit counts a call.
func matches(l *gatewayv1.Limit, call *port.Call) bool {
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
			rate: port.Rate(n), why: fmt.Sprintf("%s may ask %s %d times a minute", whose, target(r.limit), n)})
	}
	if n := r.limit.GetTokensPerMinute(); n > 0 {
		out = append(out, gate{name: key(kind, owner, r.limit.GetProvider(), r.limit.GetModel(), "tokens"),
			rate: port.Rate(n), tokens: true,
			why: fmt.Sprintf("%s may use %d tokens a minute of %s", whose, n, target(r.limit))})
	}
	return out
}

// gates are what a call has to pass, one after the other: the limits of its namespace, then those of its workspace, and
// last those of everybody. So a workspace that waits for its own limit does not hold up the others. The pause comes
// before the limits of everybody, which then spread the calls that waited for its end.
func (l *Limiter) gates(ctx context.Context, call *port.Call) ([]gate, error) {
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
func (l *Limiter) Take(ctx context.Context, call *port.Call, want port.Want) (port.Turn, error) {
	var at place
	if want.After != nil {
		at = want.After.State.(place)
	} else {
		gates, err := l.gates(ctx, call)
		if err != nil {
			return port.Turn{}, err
		}
		at.gates = gates
	}
	var out port.Turn
	err := l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		if len(at.gates) == 1 {
			rows, err := moments(ctx, tx, at.gates)
			if m := rows[at.gates[0].name]; err != nil || !m.paused.After(time.Now()) {
				out = port.Turn{Booked: true, State: place{gates: at.gates, shaky: m.refusals > 0}}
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
func walk(p place, rows map[string]moment, now time.Time, want port.Want) (port.Turn, map[string]moment) {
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
			at = later(m.paused, m.full)
			m.full = at.Add(probe)
			changed[g.name] = m
		}
		wait := at.Sub(now)
		if wait > want.Within || wait > 0 && g.pause && want.Moving {
			return port.Turn{Wait: wait, Why: g.why}, nil
		}
		if wait > 0 {
			p.next = i + 1
			return port.Turn{Wait: wait, Booked: true, Why: g.why, State: p}, changed
		}
	}
	return port.Turn{Booked: true, State: p}, changed
}

// later is the later of two moments.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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
func (l *Limiter) Refused(ctx context.Context, call *port.Call, after time.Duration) error {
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
		m.paused = later(m.paused, now.Add(min(after, maxPause)))
		return save(ctx, tx, map[string]moment{name: m})
	})
}

// Answered corrects the tokens of a call, and forgets the refusals before it.
func (l *Limiter) Answered(ctx context.Context, call *port.Call, more int) error {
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
				m.full = g.rate.More(later(m.full, call.Started), more)
			}
			changed[g.name] = m
		}
		return save(ctx, tx, changed)
	})
}
