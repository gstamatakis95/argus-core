// Running a rule. Run goes through the steps until the rule is done, has to wait, or cannot go on without a person.

package flow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

// maxVisits is how many steps one run can take, so that a rule that goes in circles ends.
const maxVisits = 300

// Outcome says how a run stands.
type Outcome string

// The outcomes. Asleep runs go on at Until, Later ones when the queue tries again.
const (
	Finished Outcome = "finished"
	Asleep   Outcome = "asleep"
	Later    Outcome = "later"
	Asks     Outcome = "asks"
	Broken   Outcome = "failed"
)

// Result is how a run stands after Run.
type Result struct {
	Outcome Outcome
	Output  any
	Until   time.Time
	// Key is the entry of the journal the run stopped at, when it asks, failed or tries again later.
	Key   string
	Fault *Error
}

// Request is one call of a tool. Key is the same each time the same call is made again, so the other side can tell.
type Request struct {
	Run  string
	Key  string
	Tool string
	With map[string]any
}

// Host makes the calls of a run. A failed call is an *Error. Any other error stops the run where it is, and it goes on
// from there the next time.
type Host interface {
	Repeatable(tool string) bool
	// Ready is asked right before a call, and its error stops the run before anything is written or sent.
	Ready(ctx context.Context) error
	Call(ctx context.Context, r Request) (any, error)
}

// Start is what a run starts from.
type Start struct {
	ID    string
	At    time.Time
	Event map[string]any
}

// run is one run of a rule.
type run struct {
	id      string
	host    Host
	journal Journal
	now     Clock
	entries map[string]Entry
	visits  map[string]int
	count   int
	// clock is the time as the rule sees it: that of the last thing that happened. It is the same when run again.
	clock   time.Time
	context any
	flow    map[string]any
	errors  map[string]any
}

// asleep stops a run until a moment.
type asleep struct {
	key   string
	until time.Time
}

// Error says until when the run waits.
func (a *asleep) Error() string {
	return "waits until " + a.until.Format(time.RFC3339)
}

// asks stops a run until a person has answered.
type asks struct {
	key   string
	fault *Error
}

// Error says what is asked.
func (a *asks) Error() string {
	return "nobody knows whether this call was carried out"
}

// failure is a failed step with the entry it failed at.
type failure struct {
	fault *Error
	key   string
}

// Error says what failed.
func (f *failure) Error() string {
	return f.fault.Error()
}

// Run takes a checked rule as far as it goes.
func Run(ctx context.Context, rule *Rule, s Start, j Journal, h Host, now Clock) (Result, error) {
	es, err := j.Entries(ctx)
	if err != nil {
		return Result{}, err
	}
	input := []any{s.Event}
	r := &run{id: s.ID, host: h, journal: j, now: now, entries: map[string]Entry{}, visits: map[string]int{},
		clock: s.At, context: map[string]any{}, errors: map[string]any{}, flow: map[string]any{"id": s.ID,
			"input": input, "startedAt": map[string]any{"iso8601": s.At.UTC().Format(time.RFC3339)}}}
	for _, e := range es {
		r.entries[e.Key] = e
	}
	in, err := r.from(ctx, rule, input)
	if err != nil {
		return r.stopped(ctx, err)
	}
	out, _, err := r.list(ctx, rule.Do, in)
	if err != nil {
		return r.stopped(ctx, err)
	}
	return Result{Outcome: Finished, Output: out}, nil
}

// from forms the input of the first step.
func (r *run) from(ctx context.Context, rule *Rule, input []any) (any, error) {
	if rule.From == nil {
		return input, nil
	}
	return r.value(ctx, rule.From, "/input/from", input, nil)
}

// stopped says how a run stands that did not reach its end.
func (r *run) stopped(ctx context.Context, err error) (Result, error) {
	var sleep *asleep
	var ask *asks
	var fail *failure
	switch {
	case errors.As(err, &sleep):
		return Result{Outcome: Asleep, Until: sleep.until, Key: sleep.key}, nil
	case errors.As(err, &ask):
		return Result{Outcome: Asks, Key: ask.key, Fault: ask.fault}, nil
	case errors.As(err, &fail):
		if fail.fault.Later {
			return Result{Outcome: Later, Key: fail.key, Fault: fail.fault}, r.journal.Drop(ctx, fail.key)
		}
		return Result{Outcome: Broken, Key: fail.key, Fault: fail.fault}, nil
	}
	return Result{}, err
}

// value works out a value with its expressions.
func (r *run) value(ctx context.Context, v *Value, path string, in any, more map[string]any) (any, error) {
	vars := map[string]any{"$context": r.context, "$workflow": r.flow}
	for k, x := range r.errors {
		vars["$"+k] = x
	}
	maps.Copy(vars, more)
	out, err := v.resolve(func(e *jq.Expr) (any, error) { return e.Run(ctx, in, vars, r.clock) })
	if err == nil {
		err = jq.Fits(out)
	}
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f := expressionFault(err)
	f.Instance = path
	return nil, &failure{fault: f}
}

// resolve builds the value, with every expression worked out.
func (v *Value) resolve(eval func(*jq.Expr) (any, error)) (any, error) {
	switch {
	case v.src != "":
		if v.expr == nil {
			return nil, errors.New("the rule was not checked")
		}
		return eval(v.expr)
	case v.fields != nil:
		out := make(map[string]any, len(v.fields))
		for k, x := range v.fields {
			y, err := x.resolve(eval)
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	case v.list != nil:
		out := make([]any, len(v.list))
		for i, x := range v.list {
			y, err := x.resolve(eval)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	}
	return v.lit, nil
}

// true works out a condition.
func (r *run) true(ctx context.Context, v *Value, path string, in any, more map[string]any) (bool, error) {
	out, err := r.value(ctx, v, path, in, more)
	return jq.True(out), err
}

// list runs a list of steps. It returns end when the whole rule ends here.
func (r *run) list(ctx context.Context, steps []*Step, in any) (any, bool, error) {
	for i := 0; i < len(steps); {
		out, then, err := r.step(ctx, steps[i], in)
		if err != nil {
			return nil, false, err
		}
		in = out
		switch then {
		case thenEnd:
			return in, true, nil
		case thenExit:
			return in, false, nil
		case "", thenContinue:
			i++
		default:
			i = slices.IndexFunc(steps, func(s *Step) bool { return s.Name == then })
		}
	}
	return in, false, nil
}

// step runs one step and says where the rule goes next.
func (r *run) step(ctx context.Context, s *Step, raw any) (any, string, error) {
	if r.count++; r.count > maxVisits {
		f := Fault("runtime", 500, "The rule goes in circles", fmt.Sprintf("it took more than %d steps", maxVisits))
		return nil, "", &failure{fault: f}
	}
	if s.If != nil {
		if ok, err := r.true(ctx, s.If, s.Path+"/if", raw, nil); err != nil || !ok {
			return raw, "", err
		}
	}
	in := raw
	if s.In != nil {
		var err error
		if in, err = r.value(ctx, s.In, s.Path+"/input", raw, nil); err != nil {
			return nil, "", err
		}
	}
	out, then, err := r.work(ctx, s, in)
	if err != nil || then == thenEnd {
		return out, then, err
	}
	out, err = r.after(ctx, s, in, out)
	return out, then, err
}

// after forms the output and the context a step leaves.
func (r *run) after(ctx context.Context, s *Step, in, out any) (any, error) {
	var err error
	more := map[string]any{"$input": in}
	if s.Out != nil {
		if out, err = r.value(ctx, s.Out, s.Path+"/output", out, more); err != nil {
			return nil, err
		}
	}
	if s.Export != nil {
		more["$output"] = out
		if r.context, err = r.value(ctx, s.Export, s.Path+"/export", out, more); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// work does what a step is for.
func (r *run) work(ctx context.Context, s *Step, in any) (any, string, error) {
	more := map[string]any{"$input": in}
	switch {
	case s.Wait != nil:
		return in, s.Then, r.wait(ctx, s.Wait, s.Path+"/wait", in, more)
	case s.Set != nil:
		out, err := r.value(ctx, s.Set, s.Path+"/set", in, more)
		return out, s.Then, err
	case s.Switch != nil:
		then, err := r.choose(ctx, s, in, more)
		return in, then, err
	case s.Do != nil:
		out, end, err := r.list(ctx, s.Do, in)
		return out, ends(end, s.Then), err
	case s.Try != nil:
		return r.try(ctx, s, in)
	}
	out, err := r.call(ctx, s, in, more)
	return out, s.Then, err
}

// ends is where a rule goes after inner steps.
func ends(end bool, then string) string {
	if end {
		return thenEnd
	}
	return then
}

// choose picks the way out of a switch.
func (r *run) choose(ctx context.Context, s *Step, in any, more map[string]any) (string, error) {
	other := s.Then
	for _, c := range s.Switch {
		if c.When == nil {
			other = c.Then
			continue
		}
		if ok, err := r.true(ctx, c.When, s.Path+"/switch", in, more); err != nil || ok {
			return c.Then, err
		}
	}
	return other, nil
}

// visit names this visit of a place in the rule.
func (r *run) visit(path string) string {
	r.visits[path]++
	if n := r.visits[path]; n > 1 {
		return fmt.Sprintf("%s#%d", path, n)
	}
	return path
}

// tick moves the clock of the rule on.
func (r *run) tick(t time.Time) {
	if t.After(r.clock) {
		r.clock = t
	}
}

// wait stops the run until a duration is over.
func (r *run) wait(ctx context.Context, v *Value, path string, in any, more map[string]any) error {
	key := r.visit(path)
	e, ok := r.entries[key]
	if !ok {
		d, err := r.value(ctx, v, path, in, more)
		if err != nil {
			return err
		}
		length, err := spanOf(d)
		if err != nil {
			f := expressionFault(err)
			f.Instance = path
			return &failure{fault: f, key: key}
		}
		return r.sleep(ctx, key, length.after(r.clock))
	}
	return r.sleep(ctx, key, e.Until)
}

// sleep stops the run until a moment, unless it has passed.
func (r *run) sleep(ctx context.Context, key string, until time.Time) error {
	if _, ok := r.entries[key]; !ok {
		e := Entry{Key: key, Status: Waiting, Until: until, At: r.now()}
		if err := r.journal.Put(ctx, e); err != nil {
			return err
		}
		r.entries[key] = e
	}
	if r.now().Before(until) {
		return &asleep{key: key, until: until}
	}
	r.tick(until)
	return nil
}

// call calls a tool, or answers from the journal when it was called before.
func (r *run) call(ctx context.Context, s *Step, in any, more map[string]any) (any, error) {
	key := r.visit(s.Path)
	twice := r.host.Repeatable(s.Call.Tool)
	if e, ok := r.entries[key]; ok {
		r.tick(e.At)
		switch e.Status {
		case Done:
			return e.Output, nil
		case Failed:
			return nil, &failure{fault: e.Fault, key: key}
		}
		if !twice {
			return nil, &asks{key: key, fault: e.Fault}
		}
	}
	given := map[string]any{}
	if s.Call.With != nil {
		v, err := r.value(ctx, s.Call.With, s.Path+"/with", in, more)
		if err != nil {
			return nil, err
		}
		given, _ = v.(map[string]any)
	}
	if err := r.host.Ready(ctx); err != nil {
		return nil, err
	}
	e := Entry{Key: key, Tool: s.Call.Tool, Status: Started, With: given, At: r.now()}
	if !twice {
		if err := r.journal.Put(ctx, e); err != nil {
			return nil, err
		}
	}
	out, err := r.host.Call(ctx, Request{Run: r.id, Key: key, Tool: s.Call.Tool, With: given})
	return r.answered(ctx, e, out, err, twice)
}

// answered writes down how a call ended.
func (r *run) answered(ctx context.Context, e Entry, out any, err error, twice bool) (any, error) {
	e.At = r.now()
	var fault *Error
	switch {
	case err == nil:
		e.Status, e.Output = Done, out
	case errors.As(err, &fault):
		f := *fault
		f.Instance = e.Key
		if f.Unsure && twice {
			f.Unsure, f.Later = false, true
		}
		e.Fault = &f
		if !f.Unsure {
			e.Status = Failed
		}
	default:
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := r.journal.Put(ctx, e); err != nil {
		return nil, err
	}
	r.entries[e.Key] = e
	r.tick(e.At)
	switch e.Status {
	case Done:
		return e.Output, nil
	case Failed:
		return nil, &failure{fault: e.Fault, key: e.Key}
	}
	return nil, &asks{key: e.Key, fault: e.Fault}
}

// try runs steps that may fail, again when the rule says so, and what the rule has for the failure.
func (r *run) try(ctx context.Context, s *Step, in any) (any, string, error) {
	t := s.Try
	for attempt := 1; ; attempt++ {
		out, end, err := r.list(ctx, t.Do, in)
		var fail *failure
		if !errors.As(err, &fail) {
			return out, ends(end, s.Then), err
		}
		was, shadows := r.errors[t.As]
		r.errors[t.As] = map[string]any{"type": fail.fault.Type, "status": fail.fault.Status, "title": fail.fault.Title,
			"detail": fail.fault.Detail, "instance": fail.fault.Instance}
		out, then, again, err := r.caught(ctx, s, in, fail, attempt)
		delete(r.errors, t.As)
		if shadows {
			r.errors[t.As] = was
		}
		if !again {
			return out, then, err
		}
	}
}

// caught handles a failure inside try. It returns again when the steps are to be run once more.
func (r *run) caught(ctx context.Context, s *Step, in any, fail *failure, attempt int) (any, string, bool, error) {
	t := s.Try
	ok, err := r.catches(ctx, s, in, fail)
	if err != nil {
		return nil, "", false, err
	}
	if !ok {
		return nil, "", false, fail
	}
	if t.Retry != nil && attempt <= t.Retry.Times {
		if err := r.pause(ctx, s, in, attempt); err != nil {
			return nil, "", false, err
		}
		return nil, "", true, nil
	}
	then := s.Then
	if t.Then != "" {
		then = t.Then
	}
	if t.Catch == nil {
		return in, then, false, nil
	}
	out, end, err := r.list(ctx, t.Catch, in)
	return out, ends(end, then), false, err
}

// catches tells whether a try is meant for a failure.
func (r *run) catches(ctx context.Context, s *Step, in any, fail *failure) (bool, error) {
	t := s.Try
	if t.Type != "" && t.Type != fail.fault.Type || t.Status != 0 && t.Status != fail.fault.Status {
		return false, nil
	}
	if t.When != nil {
		if ok, err := r.true(ctx, t.When, s.Path+"/catch/when", in, nil); err != nil || !ok {
			return false, err
		}
	}
	if t.Except != nil {
		if ok, err := r.true(ctx, t.Except, s.Path+"/catch/exceptWhen", in, nil); err != nil || ok {
			return false, err
		}
	}
	return true, nil
}

// pause waits before the steps of a try are run again.
func (r *run) pause(ctx context.Context, s *Step, in any, attempt int) error {
	t := s.Try.Retry
	if t.Delay == nil {
		return nil
	}
	path := s.Path + "/retry"
	d, err := r.value(ctx, t.Delay, path, in, nil)
	if err != nil {
		return err
	}
	length, err := spanOf(d)
	if err != nil {
		f := expressionFault(err)
		f.Instance = path
		return &failure{fault: f}
	}
	times := 1
	switch t.Backoff {
	case "linear":
		times = attempt
	case "exponential":
		times = 1 << (attempt - 1)
	}
	until, last := r.clock, r.clock.AddDate(0, 0, maxDays)
	for range min(times, 1000) {
		if until = length.after(until); until.After(last) {
			until = last
			break
		}
	}
	return r.sleep(ctx, r.visit(path), until)
}
