// Runs: one per match. A run is kept as the change it started from and what each of its steps did, so it can go on
// from there on any machine, and a person can see what it did.

package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// JobKind is the kind of the jobs that take runs on.
const JobKind = "rules.run"

// The states of a run. A held run belongs to a paused rule and goes on when the rule is published again. A stale run
// ended because its change is not true any more.
const (
	RunWaiting  = "waiting"
	RunHeld     = "held"
	RunAsks     = "asks"
	RunFailed   = "failed"
	RunFinished = "finished"
	RunStale    = "stale"
	RunStopped  = "stopped"
)

// open are the states of runs that are not over.
var open = []string{RunWaiting, RunHeld, RunAsks}

// jobTries is how often a job is tried again when the service itself fails, as when a database is away.
const jobTries = 25

// Run is a run as people see it.
type Run struct {
	ID      string         `json:"id"`
	Rule    string         `json:"rule"`
	Version int            `json:"version"`
	State   string         `json:"state"`
	About   string         `json:"about"`
	Event   map[string]any `json:"event"`
	// Step is the step a run asks about, failed at or waits in.
	Step      string      `json:"step"`
	Fault     *flow.Error `json:"fault"`
	Due       time.Time   `json:"due"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`

	turn   int64
	tries  int64
	begins time.Time
	change json.RawMessage
}

// runOf reads a row.
func runOf(row store.Row) (Run, error) {
	out := Run{ID: store.Str(row, "id"), Rule: store.Str(row, "rule_id"), Version: int(store.Int(row, "rule_version")),
		State: store.Str(row, "state"), About: store.Str(row, "about"), Step: store.Str(row, "step"),
		Due: timeOf(row, "due"), CreatedAt: timeOf(row, "created_at"), UpdatedAt: timeOf(row, "updated_at"),
		turn: store.Int(row, "turn"), tries: store.Int(row, "tries"), begins: timeOf(row, "begins")}
	var err error
	if row["change"] != nil {
		out.change, err = json.Marshal(row["change"])
	}
	return out, errors.Join(err, into(row, "event", &out.Event), into(row, "fault", &out.Fault))
}

// RunFilter picks runs.
type RunFilter struct {
	Rule   string
	State  string
	Before string
	Limit  int
}

// Runs lists runs, the newest first. Before is the id of the last run of the page before.
func (r *Rules) Runs(ctx context.Context, f RunFilter) ([]Run, error) {
	r.catchUp(ctx)
	var parts []expr.Expr
	if f.Rule != "" {
		parts = append(parts, expr.Eq("rule_id", f.Rule))
	}
	if f.State != "" {
		parts = append(parts, expr.Eq("state", f.State))
	}
	if f.Before != "" {
		row, err := r.st.Get(ctx, runsTable, f.Before)
		if err != nil || row == nil {
			return []Run{}, err
		}
		at := store.Str(row, "created_at")
		parts = append(parts, expr.Or(expr.Lt("created_at", at),
			expr.And(expr.Eq("created_at", at), expr.Lt("id", f.Before))))
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: expr.And(parts...), Limit: f.Limit,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]Run, len(rows))
	for i, row := range rows {
		if out[i], err = runOf(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Run reads a run with what its steps did.
func (r *Rules) Run(ctx context.Context, id string) (Run, []flow.Entry, error) {
	row, err := r.st.Get(ctx, runsTable, id)
	if err != nil {
		return Run{}, nil, err
	}
	if row == nil {
		return Run{}, nil, fault.NotFound("there is no run %s", id)
	}
	run, err := runOf(row)
	if err != nil {
		return Run{}, nil, err
	}
	es, err := journal{st: r.st, run: id}.Entries(ctx)
	return run, es, err
}

// journal keeps the entries of a run in the database.
type journal struct {
	st  *store.Store
	run string
}

var _ flow.Journal = journal{}

// Entries lists the entries in the order they were first written.
func (j journal) Entries(ctx context.Context) ([]flow.Entry, error) {
	rows, err := j.st.Rows(ctx, stepsTable, store.Query{Where: expr.Eq("run_id", j.run),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]flow.Entry, len(rows))
	for i, row := range rows {
		if err := into(row, "entry", &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// id names an entry.
func (j journal) id(key string) string {
	return j.run + key
}

// Put writes an entry over the one with the same key.
func (j journal) Put(ctx context.Context, e flow.Entry) error {
	n, err := j.st.Update(ctx, stepsTable, expr.Eq("id", j.id(e.Key)), "", store.Row{"entry": e})
	if err != nil || n > 0 {
		return err
	}
	_, err = j.st.Insert(ctx, stepsTable, store.Row{"id": j.id(e.Key), "run_id": j.run, "entry": e,
		"created_at": store.Now()})
	return err
}

// Drop forgets an entry.
func (j journal) Drop(ctx context.Context, key string) error {
	_, err := j.st.Delete(ctx, stepsTable, expr.Eq("id", j.id(key)))
	return err
}

// Follow takes the matches of the scope and makes a run of each. It can stop anywhere and be called at the same time
// from several places: a run is named after its match, and its job has a key, so neither is made twice.
func (r *Rules) Follow(ctx context.Context) (_ int, err error) {
	ctx, done := telemetry.Work(ctx, "rules", "match")
	defer func() { done(err) }()
	g, err := r.graph(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for {
		ms, err := g.Matches(ctx, 100)
		if err != nil || len(ms) == 0 {
			return total, err
		}
		for _, m := range ms {
			if err := r.begin(ctx, m); err != nil {
				return total, err
			}
			if err := g.Take(ctx, m.ID); err != nil {
				return total, err
			}
			total++
		}
	}
}

// begin makes the run of a match. The run of a paused rule is held, and that of a deleted one is not made.
func (r *Rules) begin(ctx context.Context, m Match) error {
	id := "run_" + m.ID
	row, err := r.st.Get(ctx, runsTable, id)
	if err != nil {
		return err
	}
	if row != nil {
		if store.Str(row, "state") != RunWaiting {
			return nil
		}
		return r.enqueue(ctx, id, 1, m.Due)
	}
	rule, err := r.row(ctx, m.Rule)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state := RunWaiting
	if rule.State != Live {
		state = RunHeld
	} else if calm, err := r.calm(ctx, rule, m); err != nil {
		return err
	} else if !calm {
		state = RunHeld
	}
	if m.Fault != "" {
		state = RunFailed
	}
	if err := r.insertRun(ctx, id, state, m); err != nil {
		return err
	}
	switch state {
	case RunWaiting:
		return r.enqueue(ctx, id, 1, m.Due)
	case RunHeld:
		return r.recheck(ctx, m.Rule)
	}
	return nil
}

// recheck releases what was just held when the rule went live in the meantime.
func (r *Rules) recheck(ctx context.Context, rule string) error {
	now, err := r.row(ctx, rule)
	if errors.Is(err, fault.ErrNotFound) || err == nil && now.State != Live {
		return nil
	}
	if err != nil {
		return err
	}
	return r.release(ctx, rule, false)
}

// atFilter is where a run stopped whose condition could not be worked out.
const atFilter = "/schedule/on"

// insertRun writes a new run. Its clock begins when its change is due. When somebody else took the match at the same
// moment, the run is there already.
func (r *Rules) insertRun(ctx context.Context, id, state string, m Match) error {
	subject, _ := m.Data["subject"].(map[string]any)
	about, _ := subject["name"].(string)
	now := store.Now()
	row := store.Row{"id": id, "rule_id": m.Rule, "rule_version": m.Version, "state": state, "about": about,
		"change": m.Change, "event": m.Data, "turn": 1, "tries": 0, "step": "", "fault": nil,
		"due":    bitemporal.Micros(m.Due),
		"begins": max(now, bitemporal.Micros(m.Due)), "created_at": now, "updated_at": now}
	if m.Fault != "" {
		row["step"] = atFilter
		row["fault"] = flow.Fault("expression", 400, "The condition could not be worked out", m.Fault)
	}
	_, err := r.st.Insert(ctx, runsTable, row)
	if err == nil {
		came(state, 1)
		return nil
	}
	if there, again := r.st.Get(ctx, runsTable, id); again == nil && there != nil {
		return nil
	}
	return err
}

// calm tells whether a rule may start another run. One that starts more than Options.PerHour in an hour is
// paused, since something is wrong with it, or with what is being loaded. What held already when a person published the
// rule does not count, and publishing it again starts a new count.
func (r *Rules) calm(ctx context.Context, rule Rule, m Match) (bool, error) {
	if m.Holds {
		return true, nil
	}
	since := r.o.Now().Add(-time.Hour)
	if rule.since.After(since) {
		since = rule.since
	}
	n, err := r.st.Count(ctx, runsTable, expr.And(expr.Eq("rule_id", rule.ID),
		expr.Ge("created_at", bitemporal.Micros(since))))
	if err != nil || n < r.perHour {
		return err == nil, err
	}
	slog.WarnContext(ctx, "a rule was paused, it started too often", "rule", rule.ID, "runs", n)
	return false, r.halt(ctx, rule.ID, fmt.Sprintf("It started %d times within an hour. Its runs are held.", n))
}

// halt pauses a rule that is live, on the service's own account.
func (r *Rules) halt(ctx context.Context, id, why string) error {
	_, err := r.Pause(ctx, itself, id, why)
	if errors.Is(err, fault.ErrConflict) || errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	return err
}

// ticket is what the job of a run carries. The turn counts how often the run was taken on, so a job that comes late
// changes nothing.
type ticket struct {
	Run  string `json:"run"`
	Turn int64  `json:"turn"`
}

// jobKey is the key of the one job that takes a run on at a turn.
func jobKey(run string, turn int64) string {
	return fmt.Sprintf("%s:%d", run, turn)
}

// enqueue makes the job that takes a run on at a time.
func (r *Rules) enqueue(ctx context.Context, run string, turn int64, at time.Time) error {
	b, err := json.Marshal(ticket{Run: run, Turn: turn})
	if err != nil {
		return err
	}
	return jobs.Once(ctx, r.o.Jobs, r.st.Scope(), jobs.Job{Kind: JobKind, Payload: b, RunAfter: at,
		DedupeKey: jobKey(run, turn), MaxAttempts: jobTries})
}

// giveUp marks a run failed whose job will not be tried again, so that a person can let it go on. The step stays empty,
// since nothing that the run did is to be done again.
func (r *Rules) giveUp(ctx context.Context, run Run, why string) error {
	return r.end(ctx, run, store.Row{"state": RunFailed, "step": "", "fault": flow.Fault("runtime",
		http.StatusInternalServerError, "The run could not go on, however often it was tried", why)})
}

// revive looks after the runs that should have gone on by now and whose job is dead, as when the database was away for
// as long as a job is tried.
func (r *Rules) revive(ctx context.Context) error {
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: expr.And(expr.Eq("state", RunWaiting),
		expr.Lt("due", bitemporal.Micros(r.o.Now())))})
	if err != nil {
		return err
	}
	for _, row := range rows {
		run, err := runOf(row)
		if err != nil {
			return err
		}
		id, err := r.o.Jobs.Find(ctx, r.st.Scope(), JobKind, jobKey(run.ID, run.turn))
		if errors.Is(err, jobs.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		j, err := r.o.Jobs.Get(ctx, r.st.Scope().Tenant, id)
		if err != nil {
			return err
		}
		if j.State != jobs.Dead {
			continue
		}
		if err := r.giveUp(ctx, run, j.LastError); err != nil {
			return err
		}
	}
	return nil
}

// next makes the job of the next turn and then moves the run on. When the second step is missed, the job of this turn
// comes back and does the same again.
func (r *Rules) next(ctx context.Context, run Run, at time.Time, vals store.Row) (bool, error) {
	return r.to(ctx, run, run.turn+1, at, vals)
}

// to makes the job of a later turn and moves the run there.
func (r *Rules) to(ctx context.Context, run Run, turn int64, at time.Time, vals store.Row) (bool, error) {
	if err := r.enqueue(ctx, run.ID, turn, at); err != nil {
		return false, err
	}
	vals["turn"], vals["due"], vals["state"] = turn, bitemporal.Micros(at), RunWaiting
	return r.moved(ctx, run, vals)
}

// moved changes a run that is still as it was read, and tells whether it was. So a person who stops a run wins over
// the turn that is on its way.
func (r *Rules) moved(ctx context.Context, run Run, vals store.Row) (bool, error) {
	vals["updated_at"] = store.Now()
	n, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("id", run.ID), expr.Eq("turn", run.turn),
		expr.Eq("state", run.State)), "", vals)
	if err == nil {
		came(store.Str(vals, "state"), n)
	}
	return n > 0, err
}

// released is how many turns release moves a run on.
const released = 2

// release lets the held runs of a rule go on, or ends them. It skips a turn, since the job of the next one may be made
// already when the rule was paused in the middle of a turn.
func (r *Rules) release(ctx context.Context, rule string, drop bool) error {
	where := expr.And(expr.Eq("rule_id", rule), expr.Eq("state", RunHeld))
	if drop {
		n, err := r.st.Update(ctx, runsTable, where, "", store.Row{"state": RunStopped, "updated_at": store.Now()})
		if err == nil {
			came(RunStopped, n)
		}
		return err
	}
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Where: where, Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return err
	}
	for _, row := range rows {
		run, err := runOf(row)
		if err != nil {
			return err
		}
		at := r.o.Now()
		if run.Due.After(at) {
			at = run.Due
		}
		if _, err := r.to(ctx, run, run.turn+released, at, store.Row{"tries": 0}); err != nil {
			return err
		}
	}
	return nil
}

// The answers to a run that asks whether a call was carried out, and to one that failed.
const (
	AnswerSent  = "sent"
	AnswerAgain = "again"
	AnswerStop  = "stop"
)

// Answer goes on with a run that asks or failed: the call it stopped at was carried out, or it is to be made again, or
// the run is over.
func (r *Rules) Answer(ctx context.Context, by, id, answer string) (Run, []flow.Entry, error) {
	run, es, err := r.Run(ctx, id)
	if err != nil {
		return Run{}, nil, err
	}
	if err := r.answer(ctx, run, es, answer); err != nil {
		return Run{}, nil, err
	}
	if err := r.note(ctx, "rule:"+run.Rule, "answered", by, id+": "+answer); err != nil {
		return Run{}, nil, err
	}
	return r.Run(ctx, id)
}

// repeatable tells whether the call that a run stopped at can be made again.
func (r Run) repeatable() bool {
	return (r.State == RunAsks || r.State == RunFailed) && r.change != nil && r.Step != atFilter
}

// answer carries an answer out.
func (r *Rules) answer(ctx context.Context, run Run, es []flow.Entry, answer string) error {
	j := journal{st: r.st, run: run.ID}
	at := slices.IndexFunc(es, func(e flow.Entry) bool { return e.Key == run.Step })
	var ok bool
	var err error
	switch {
	case answer == AnswerStop && slices.Contains(open, run.State):
		ok, err = r.moved(ctx, run, store.Row{"state": RunStopped})
	case answer == AnswerSent && run.State == RunAsks && at >= 0:
		e := es[at]
		e.Status, e.Fault = flow.Done, nil
		ok, err = r.after(ctx, run, j.Put(ctx, e))
	case answer == AnswerAgain && run.repeatable():
		ok, err = r.after(ctx, run, j.Drop(ctx, run.Step))
	case answer == AnswerAgain && run.State == RunFailed:
		return fault.Conflict("the condition of this run could not be worked out, there is nothing to run again")
	default:
		return fault.Conflict("a run that is %s cannot be answered with %s", run.State, answer)
	}
	if err == nil && !ok {
		return fault.Conflict("the run went on in the meantime, look at it again")
	}
	return err
}

// after moves a run on once its journal says what a person answered, unless that could not be written.
func (r *Rules) after(ctx context.Context, run Run, wrote error) (bool, error) {
	if wrote != nil {
		return false, wrote
	}
	return r.next(ctx, run, r.o.Now(), store.Row{"step": "", "fault": nil, "tries": 0})
}

// trim deletes the runs of a rule that ended long ago.
func (r *Rules) trim(ctx context.Context, rule string) error {
	rows, err := r.st.Rows(ctx, runsTable, store.Query{Cols: []string{"id"}, Limit: 200, Where: expr.And(
		expr.Eq("rule_id", rule), expr.Lt("updated_at", bitemporal.Micros(r.o.Now().Add(-r.keep))),
		expr.In("state", RunFinished, RunStale, RunStopped, RunFailed))})
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = store.Str(row, "id")
	}
	if _, err := r.st.Delete(ctx, stepsTable, expr.In("run_id", ids...)); err != nil {
		return err
	}
	_, err = r.st.Delete(ctx, runsTable, expr.In("id", ids...))
	return err
}
