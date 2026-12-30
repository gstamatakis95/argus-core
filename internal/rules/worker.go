// Taking a run on. The job of a run asks first whether the change still stands, then goes through the steps until the
// run ends or waits. A run that waits has no job running, only one that starts at its time.

package rules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// maxLater is how often a call that did not go through is made again before the run fails.
	maxLater = 8
	// firstLater is the first wait, which doubles each time up to an hour.
	firstLater = 30 * time.Second
)

// host makes the calls of a run.
type host struct {
	actions []action.Action
	// dry is set for a trial: what does more than read is not carried out.
	dry bool
	// misfit is set once a call had arguments its action does not take.
	misfit error
	// ready tells right before a call why it must not be made any more. A trial has none.
	ready func(ctx context.Context) error
}

// Why a call is not made any more: a person stopped the run, or the rule was paused.
var (
	errOver = errors.New("the run was stopped")
	errHeld = errors.New("the rule was paused")
)

var _ flow.Host = (*host)(nil)

// find returns an action by name.
func (h *host) find(name string) (action.Action, bool) {
	i := slices.IndexFunc(h.actions, func(a action.Action) bool { return a.Name == name })
	if i < 0 {
		return action.Action{}, false
	}
	return h.actions[i], true
}

// Ready asks whether the run may still act.
func (h *host) Ready(ctx context.Context) error {
	if h.ready == nil {
		return nil
	}
	return h.ready(ctx)
}

// Repeatable tells whether an action may be carried out twice.
func (h *host) Repeatable(name string) bool {
	a, ok := h.find(name)
	return ok && a.Repeatable
}

// Call carries an action out. The real arguments are checked right before, so nothing is sent that does not fit.
func (h *host) Call(ctx context.Context, q flow.Request) (any, error) {
	a, ok := h.find(q.Tool)
	if !ok {
		h.misfit = errors.New(q.Tool + " is not connected any more")
		return nil, flow.Fault("configuration", http.StatusNotFound, "There is no such action", q.Tool)
	}
	if err := flow.Fits(a.Input, q.With); err != nil {
		h.misfit = err
		return nil, flow.Fault("validation", http.StatusBadRequest, "The arguments do not fit, nothing was sent",
			err.Error())
	}
	if h.dry && !a.Reads {
		return flow.Sample(a.Output(nil)), nil
	}
	if h.dry {
		return a.Do(ctx, q)
	}
	start := time.Now()
	out, err := a.Do(ctx, q)
	acted(q.Tool, start, err)
	return out, err
}

// Handle is the handler of the jobs of runs. While the settings of the scope cannot be read a run does not go on, since
// its steps would do without the models the namespace wants. The job is tried again. So is a job that release queued
// when it comes before release moved the held run. Dropped, it could not be made again, since its key is used. When the
// last try fails, so does the run.
func (r *Rules) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var t ticket
	if err := json.Unmarshal(j.Payload, &t); err != nil {
		return nil, jobs.Fatal(err)
	}
	b, err := r.For(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	run, err := b.arrived(ctx, t)
	if err != nil || run.ID == "" {
		return nil, err
	}
	err = b.take(ctx, run, t.Turn)
	if err != nil && j.Attempts >= max(1, j.MaxAttempts) && t.Turn == run.turn {
		err = errors.Join(err, b.giveUp(ctx, run, err.Error()))
	}
	return nil, err
}

// take does one turn of a run, when it is still to be done.
func (r *Rules) take(ctx context.Context, run Run, turn int64) error {
	switch {
	case turn < run.turn || slices.Contains([]string{RunStopped, RunFinished, RunStale}, run.State):
		return nil
	case run.State == RunHeld && turn < run.turn+released:
		return nil
	case turn > run.turn:
		return errors.New("the run has not come to this turn yet")
	case run.State != RunWaiting:
		return nil
	}
	ctx = r.in(ctx)
	if err := kset.Known(ctx); err != nil {
		return err
	}
	return r.turn(ctx, run)
}

// A job is made just before its run moves to the turn of the job, so a quick worker looks again this often, this far
// apart. A person who asked to try again then does not wait for the queue to bring the job back.
const (
	looks = 10
	apart = 100 * time.Millisecond
)

// arrived reads the run of a job, and gives it a moment to come to the turn of the job. A run that is gone has no id.
func (r *Rules) arrived(ctx context.Context, t ticket) (Run, error) {
	for look := 1; ; look++ {
		row, err := r.st.Get(ctx, runsTable, t.Run)
		if err != nil || row == nil {
			return Run{}, err
		}
		run, err := runOf(row)
		if err != nil || t.Turn <= run.turn || look == looks {
			return run, err
		}
		select {
		case <-ctx.Done():
			return Run{}, ctx.Err()
		case <-time.After(apart):
		}
	}
}

// turn takes a run on, unless its rule is paused or its change is not true any more.
func (r *Rules) turn(ctx context.Context, run Run) (err error) {
	ctx, done := telemetry.Work(ctx, "rules", "turn")
	defer func() { done(err) }()
	rule, err := r.row(ctx, run.Rule)
	switch {
	case errors.Is(err, fault.ErrNotFound):
		return r.end(ctx, run, store.Row{"state": RunStopped})
	case err != nil:
		return err
	case rule.State != Live:
		return r.hold(ctx, run)
	}
	g, err := r.graph(ctx)
	if err != nil {
		return err
	}
	stands, err := g.Stands(ctx, run.change)
	if err != nil {
		return err
	}
	if !stands {
		return r.end(ctx, run, store.Row{"state": RunStale, "step": ""})
	}
	return r.goOn(ctx, rule, run)
}

// end writes the last word of a turn. When a person was faster, theirs stays.
func (r *Rules) end(ctx context.Context, run Run, vals store.Row) error {
	_, err := r.moved(ctx, run, vals)
	return err
}

// hold keeps a run until its rule is published again.
func (r *Rules) hold(ctx context.Context, run Run) error {
	if err := r.end(ctx, run, store.Row{"state": RunHeld}); err != nil {
		return err
	}
	return r.recheck(ctx, run.Rule)
}

// may tells whether a run may still act: it was not stopped, and its rule is live.
func (r *Rules) may(ctx context.Context, run Run) error {
	row, err := r.st.Get(ctx, runsTable, run.ID)
	if err != nil {
		return err
	}
	if row == nil || store.Str(row, "state") != RunWaiting || store.Int(row, "turn") != run.turn {
		return errOver
	}
	rule, err := r.row(ctx, run.Rule)
	switch {
	case errors.Is(err, fault.ErrNotFound):
		return errOver
	case err == nil && rule.State != Live:
		return errHeld
	}
	return err
}

// goOn runs the steps of a run with the version of the rule it started with.
func (r *Rules) goOn(ctx context.Context, rule Rule, run Run) error {
	row, err := r.st.Get(ctx, versionsTable, versionID(run.Rule, run.Version))
	if err != nil {
		return err
	}
	w, as, err := r.world(ctx)
	if err != nil {
		return err
	}
	checked, problems := inspect(store.Str(row, "source"), w)
	if len(problems) > 0 {
		return r.misfit(ctx, rule, run, problems)
	}
	h := &host{actions: as, ready: func(ctx context.Context) error { return r.may(ctx, run) }}
	res, err := flow.Run(ctx, checked, flow.Start{ID: run.ID, At: run.begins, Event: run.Event},
		journal{st: r.st, run: run.ID}, h, r.o.Now)
	switch {
	case errors.Is(err, errOver):
		return nil
	case errors.Is(err, errHeld):
		return r.hold(ctx, run)
	case err != nil:
		return err
	}
	if err := r.settle(context.WithoutCancel(ctx), run, res); err != nil {
		return err
	}
	if h.misfit != nil && rule.Version == run.Version {
		return r.halt(ctx, run.Rule, "A call did not fit its action: "+h.misfit.Error())
	}
	return r.trim(ctx, run.Rule)
}

// misfit stops a run whose rule does not fit the graph or the actions any more. The rule is paused and the run waits
// for the repair. A run of an earlier version fails instead, since the rule has been changed after it.
func (r *Rules) misfit(ctx context.Context, rule Rule, run Run, problems flow.Problems) error {
	if rule.Version != run.Version {
		return r.end(ctx, run, store.Row{"state": RunFailed, "fault": flow.Fault("configuration",
			http.StatusConflict, "The version this run started with no longer fits", problems.Error())})
	}
	if err := r.end(ctx, run, store.Row{"state": RunHeld}); err != nil {
		return err
	}
	return r.halt(ctx, run.Rule, "It no longer fits: "+problems.Error())
}

// settle writes how a run stands.
func (r *Rules) settle(ctx context.Context, run Run, res flow.Result) error {
	vals := store.Row{"step": res.Key, "fault": nil, "tries": 0}
	if res.Fault != nil {
		vals["fault"] = res.Fault
	}
	switch res.Outcome {
	case flow.Asleep:
		_, err := r.next(ctx, run, res.Until, vals)
		return err
	case flow.Later:
		tries := int64(1)
		if res.Key == run.Step {
			tries = run.tries + 1
		}
		if tries > maxLater {
			vals["state"] = RunFailed
			return r.end(ctx, run, vals)
		}
		vals["tries"] = tries
		_, err := r.next(ctx, run, r.o.Now().Add(min(firstLater<<(tries-1), time.Hour)), vals)
		return err
	case flow.Asks:
		vals["state"] = RunAsks
	case flow.Broken:
		vals["state"] = RunFailed
	default:
		vals["state"], vals["step"] = RunFinished, ""
	}
	return r.end(ctx, run, vals)
}
