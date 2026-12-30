// Tests of the rules service over the graph in memory: from writing a rule to its runs, with waits, failures,
// answers, pauses and crashes.

package rules_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/rulestest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// owner is a rule that tells about a new owner after a wait.
const owner = `document: { dsl: '1.1.0', namespace: demo, name: owner, version: '1.0.0', title: New owner }
schedule: { on: { one: { with: { type: argus.fact.replaced, class: Service, property: ownedBy } } } }
input: { from: '${ .[0] }' }
do:
  - pause: { wait: PT5M }
  - tell:
      call: tell:1.0.0@default
      with: { text: '${ "\(.subject.name): \(.after.value.name)" }' }
`

// bench is the service with a clock that the test moves.
type bench struct {
	t     *testing.T
	ctx   context.Context
	g     *rulestest.Graph
	r     *rules.Rules
	db    db.DB
	q     jobs.Store
	now   time.Time
	told  []string
	fail  error
	gone  bool
	calls int
	// during is called while a call is on its way, once.
	during func()
	// queued is called right after a job was queued, once.
	queued func()
}

// tell is an action that must not be carried out twice.
func (b *bench) tell() action.Source {
	return action.Func(func(context.Context, flow.Vocabulary) ([]action.Action, error) {
		if b.gone {
			return nil, nil
		}
		return []action.Action{{Title: "Tell", Tool: flow.Tool{Name: "tell:1.0.0@default",
			Input:  jq.Record(map[string]*jq.Type{"text": jq.StringType}),
			Output: func(map[string]*jq.Type) *jq.Type { return jq.StringType }},
			Do: func(_ context.Context, q flow.Request) (any, error) {
				b.calls++
				if f := b.during; f != nil {
					b.during = nil
					f()
				}
				if b.fail != nil {
					return nil, b.fail
				}
				b.told = append(b.told, q.With["text"].(string))
				return "ok", nil
			}}}, nil
	})
}

// queue is the queue with every job due at once, and a list of when each was to run.
type queue struct {
	jobs.Store
	at *[]time.Time
	// queued is called right after a job was queued, once.
	queued *func()
}

// Enqueue notes the time and makes the job due.
func (q queue) Enqueue(ctx context.Context, s scope.Scope, j jobs.Job) (int64, error) {
	*q.at = append(*q.at, j.RunAfter)
	j.RunAfter = time.Time{}
	id, err := q.Store.Enqueue(ctx, s, j)
	if f := *q.queued; f != nil && err == nil {
		*q.queued = nil
		f()
	}
	return id, err
}

// newBench opens the service, with its options changed.
func newBench(t *testing.T, change ...func(*rules.Options)) (*bench, *[]time.Time) {
	t.Helper()
	at := &[]time.Time{}
	b := &bench{t: t, ctx: context.Background(), g: rulestest.New(), q: jobstest.Store(t), now: time.Now().UTC()}
	o := rules.Options{
		Graphs:  func(context.Context, scope.Scope) (rules.Graph, error) { return b.g, nil },
		Jobs:    queue{Store: b.q, at: at, queued: &b.queued},
		Actions: func(action.Connections) action.Source { return b.tell() }, Secrets: &secrets.Memory{},
		Now: func() time.Time { return b.now }}
	for _, fn := range change {
		fn(&o)
	}
	b.db = dbtest.Schema(t, rules.Migrations()...)
	r, err := rules.Open(b.ctx, b.db, scope.Default, o)
	if err != nil {
		t.Fatal(err)
	}
	b.r = r
	b.g.Matched = func() {
		if _, err := r.Follow(b.ctx); err != nil {
			t.Error(err)
		}
	}
	for _, x := range [][2]string{{"Service", "Billing"}, {"Person", "Ann"}, {"Person", "Bob"}, {"Person", "Cid"}} {
		if _, err := b.g.Add(b.ctx, x[0], x[1]); err != nil {
			t.Fatal(err)
		}
	}
	b.own("Ann")
	return b, at
}

// own gives Billing an owner.
func (b *bench) own(person string) {
	b.t.Helper()
	if err := b.g.Own(b.ctx, "Billing", person); err != nil {
		b.t.Fatal(err)
	}
}

// publish saves and publishes a text.
func (b *bench) publish(src string) rules.Rule {
	b.t.Helper()
	id := ""
	if _, err := b.r.Get(b.ctx, "owner"); err == nil {
		id = "owner"
	}
	if _, err := b.r.Save(b.ctx, "Mia", id, src, time.Time{}); err != nil {
		b.t.Fatal(err)
	}
	rule, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{})
	if err != nil {
		b.t.Fatal(err)
	}
	return rule
}

// work runs the jobs that are there.
func (b *bench) work() {
	b.t.Helper()
	w := &jobs.Worker{Store: b.q, Kinds: []string{rules.JobKind}, Concurrency: 1, Handler: b.r.Handle,
		Backoff: func(int) time.Duration { return 0 }}
	if _, err := w.RunOnce(b.ctx); err != nil {
		b.t.Fatal(err)
	}
}

// run is the newest run, which has to be in a state.
func (b *bench) run(state string) rules.Run {
	b.t.Helper()
	rs, err := b.r.Runs(b.ctx, rules.RunFilter{Limit: 1})
	if err != nil || len(rs) != 1 {
		b.t.Fatalf("%v %v", rs, err)
	}
	if rs[0].State != state {
		b.t.Fatalf("the run is %s, want %s: %+v", rs[0].State, state, rs[0])
	}
	return rs[0]
}

// TestRun takes a rule from its text to a message.
func TestRun(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	b, at := newBench(t)
	rule := b.publish(owner)
	if rule.State != rules.Live || rule.Version != 1 || rule.Title != "New owner" ||
		rule.Shape.On[0].Property != "ownedBy" {
		t.Fatalf("%+v", rule)
	}
	b.own("Bob")
	b.work()
	run := b.run(rules.RunWaiting)
	if wait := (*at)[len(*at)-1].Sub(run.CreatedAt); wait != 5*time.Minute || run.About != "Billing" ||
		len(b.told) != 0 {
		t.Fatalf("waits %v, told %v", wait, b.told)
	}
	b.now = b.now.Add(6 * time.Minute)
	b.work()
	if b.run(rules.RunFinished); !slices.Equal(b.told, []string{"Billing: Bob"}) {
		t.Fatalf("%v", b.told)
	}
	_, steps, err := b.r.Run(b.ctx, run.ID)
	if err != nil || len(steps) != 2 || steps[1].Output != "ok" {
		t.Errorf("%+v %v", steps, err)
	}
	if n, err := b.r.Follow(b.ctx); n != 0 || err != nil {
		t.Errorf("a match was left: %d %v", n, err)
	}
	checkCounted(t, mem)
}

// checkCounted expects one run that finished, no other outcome, and one call among what was sent.
func checkCounted(t *testing.T, mem *telemetry.Memory) {
	t.Helper()
	ran := mem.Total("argus.rules.runs", map[string]string{"outcome": "finished"})
	all := mem.Total("argus.rules.runs", nil)
	called := mem.Total("argus.rules.actions", map[string]string{"action": "connected-tool", "outcome": "ok"})
	if ran != 1 || all != 1 || called != 1 {
		t.Errorf("counted %v runs finished of %v and %v calls, want 1 of each", ran, all, called)
	}
}

// TestStale gives the service another owner during the wait. Only the last change is told.
func TestStale(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	b.own("Bob")
	b.own("Cid")
	b.work()
	b.now = b.now.Add(6 * time.Minute)
	b.work()
	b.run(rules.RunFinished)
	rs, err := b.r.Runs(b.ctx, rules.RunFilter{Rule: "owner", State: rules.RunStale})
	if err != nil || len(rs) != 1 || !slices.Equal(b.told, []string{"Billing: Cid"}) {
		t.Errorf("%v %v, told %v", rs, err, b.told)
	}
}

// quick is the rule without the wait.
var quick = strings.Replace(owner, "  - pause: { wait: PT5M }\n", "", 1)

// TestUnsure loses the answer of a call. Nothing is sent again until a person says so.
func TestUnsure(t *testing.T) {
	for answer, want := range map[string]int{rules.AnswerSent: 1, rules.AnswerAgain: 2, rules.AnswerStop: 1} {
		b, _ := newBench(t)
		b.publish(quick)
		lost := flow.Fault("communication", 502, "No answer", "")
		lost.Unsure = true
		b.fail = lost
		b.own("Bob")
		b.work()
		b.work()
		run := b.run(rules.RunAsks)
		b.fail = nil
		if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, answer); err != nil {
			t.Fatal(err)
		}
		b.work()
		state := rules.RunFinished
		if answer == rules.AnswerStop {
			state = rules.RunStopped
		}
		if b.run(state); b.calls != want {
			t.Errorf("%s: %d calls", answer, b.calls)
		}
		if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, answer); !errors.Is(err, fault.ErrConflict) {
			t.Errorf("answered twice: %v", err)
		}
	}
}

// TestLater tries a call again that did not go through, with longer and longer waits, and gives up in the end.
func TestLater(t *testing.T) {
	b, at := newBench(t)
	b.publish(quick)
	busy := flow.Fault("communication", 429, "Busy", "")
	busy.Later = true
	b.fail = busy
	b.own("Bob")
	for range 20 {
		b.work()
	}
	run := b.run(rules.RunFailed)
	if b.calls != 9 || !(*at)[2].After((*at)[1]) {
		t.Errorf("%d calls, at %v", b.calls, *at)
	}
	b.fail = nil
	if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, rules.AnswerAgain); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
}

// TestPause holds a run while its rule is paused, and lets it go on after.
func TestPause(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	b.own("Bob")
	b.work()
	if _, err := b.r.Pause(b.ctx, "Mia", "owner", "a holiday"); err != nil {
		t.Fatal(err)
	}
	b.now = b.now.Add(time.Hour)
	b.work()
	b.run(rules.RunHeld)
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{}); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
	if err := b.r.Delete(b.ctx, "Mia", "owner"); err != nil {
		t.Fatal(err)
	}
	b.own("Cid")
	if all, err := b.r.List(b.ctx); err != nil || len(all) != 0 {
		t.Errorf("%v %v", all, err)
	}
	b.run(rules.RunFinished)
}

// TestMisfit pauses a rule whose action is gone, and leaves the repaired rule alone when the old run fails.
func TestMisfit(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	b.own("Bob")
	b.work()
	b.gone = true
	b.work()
	b.run(rules.RunHeld)
	if rule, err := b.r.Get(b.ctx, "owner"); err != nil || rule.State != rules.Paused {
		t.Fatalf("%+v %v", rule, err)
	}
	b.publish(owner[:strings.Index(owner, "  - tell")])
	b.work()
	if run := b.run(rules.RunFailed); run.Fault == nil {
		t.Errorf("%+v", run)
	}
	if rule, err := b.r.Get(b.ctx, "owner"); err != nil || rule.State != rules.Live {
		t.Fatalf("%+v %v", rule, err)
	}
}

// TestVersions edits, publishes and goes back, and looks at the history.
func TestVersions(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	bad := strings.Replace(quick, ".subject.name", ".subject.nam", 1)
	rule, err := b.r.Save(b.ctx, "Mia", "owner", bad, time.Time{})
	if err != nil || len(rule.Problems) != 1 || !rule.Changed || rule.State != rules.Live {
		t.Fatalf("%+v %v", rule, err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{}); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("published with a mistake: %v", err)
	}
	b.publish(quick)
	if _, err := b.r.Restore(b.ctx, "Mia", "owner", 1); err != nil {
		t.Fatal(err)
	}
	rule, _, err = b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{})
	if err != nil || rule.Version != 3 || rule.Source != owner {
		t.Fatalf("%+v %v", rule, err)
	}
	vs, es, err := b.r.History(b.ctx, "owner")
	kinds := make([]string, len(es))
	for i, e := range es {
		kinds[i] = e.Kind
	}
	if err != nil || len(vs) != 3 ||
		strings.Join(kinds, " ") != "published saved published saved saved published created" {
		t.Errorf("%v %v %v", vs, kinds, err)
	}
}

// TestSaveRefuses refuses a second rule with a name and a text that is no rule.
func TestSaveRefuses(t *testing.T) {
	b, _ := newBench(t)
	b.publish(owner)
	if _, err := b.r.Save(b.ctx, "Mia", "", owner, time.Time{}); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("a second rule with the name: %v", err)
	}
	if _, err := b.r.Save(b.ctx, "Mia", "", "do: [", time.Time{}); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("a text that is no rule: %v", err)
	}
}

// TestStartNow publishes a rule that also starts for what holds.
func TestStartNow(t *testing.T) {
	b, _ := newBench(t)
	b.own("Bob")
	if _, err := b.r.Save(b.ctx, "Mia", "", quick, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, n, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Now: true}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	b.work()
	if b.run(rules.RunFinished); len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
}

// TestCrash stops the service between each of its steps: the match is taken twice and the jobs are run twice.
func TestCrash(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.g.Matched = nil
	b.own("Bob")
	ms, err := b.g.Matches(b.ctx, 1)
	if err != nil || len(ms) != 1 {
		t.Fatal(ms, err)
	}
	for range 2 {
		if _, err := b.r.Follow(b.ctx); err != nil {
			t.Fatal(err)
		}
		b.g.Put(ms[0])
	}
	b.work()
	run := b.run(rules.RunFinished)
	job, _ := json.Marshal(map[string]any{"run": run.ID, "turn": 1})
	if _, err := b.r.Handle(b.ctx, jobs.Job{Scope: scope.Default, Payload: job}); err != nil {
		t.Fatal(err)
	}
	if len(b.told) != 1 {
		t.Errorf("%v", b.told)
	}
}

// TestTry plays a rule on what happened without telling anybody, and says why other changes do not start it.
func TestTry(t *testing.T) {
	b, _ := newBench(t)
	b.own("Bob")
	got, err := b.r.Try(b.ctx, owner, "")
	if err != nil || got.Started != 1 || got.Looked != 6 || len(got.Plays[0].Steps) != 2 || len(b.told) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if with := got.Plays[0].Steps[1].With.(map[string]any); with["text"] != "Billing: Bob" {
		t.Errorf("%v", with)
	}
	wrong := strings.Replace(owner, "ownedBy", "owned", 1)
	if got, err := b.r.Try(b.ctx, wrong, ""); err != nil || len(got.Problems) == 0 {
		t.Errorf("%+v %v", got, err)
	}
	b.publish(owner)
	why, err := b.r.Why(b.ctx, "Billing")
	if err != nil || len(why) != 3 || !why[0].Rules[0].Starts ||
		!strings.Contains(why[1].Rules[0].Why, "argus.fact.added") {
		t.Errorf("%+v %v", why, err)
	}
}

// follows takes the matches that are there, which have to be n.
func (b *bench) follows(n int) {
	b.t.Helper()
	if got, err := b.r.Follow(b.ctx); got != n || err != nil {
		b.t.Fatalf("took %d matches (%v), want %d", got, err, n)
	}
}

// TestStorm pauses a rule that starts too often.
func TestStorm(t *testing.T) {
	b, _ := newBench(t, func(o *rules.Options) { o.PerHour = 3 })
	b.publish(quick)
	b.g.Matched = nil
	for range 3 {
		b.own("Bob")
		b.own("Ann")
	}
	b.follows(6)
	rule, err := b.r.Get(b.ctx, "owner")
	if err != nil || rule.State != rules.Paused || !strings.Contains(rule.Note, "3 times") || rule.Held != 6 {
		t.Errorf("%+v %v", rule, err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{}); err != nil {
		t.Fatal(err)
	}
	b.own("Cid")
	b.follows(1)
	rule, err = b.r.Get(b.ctx, "owner")
	if err != nil || rule.State != rules.Live || rule.Held != 0 || rule.Runs != 7 {
		t.Errorf("after publishing again: %+v %v", rule, err)
	}
}

// TestPauseDuringTurn pauses a rule while the call before a wait is on its way. The run is held at once.
// Published again, it does not make the call a second time, and goes on when the wait is over.
func TestPauseDuringTurn(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick + "  - rest: { wait: PT5M }\n  - again: { call: 'tell:1.0.0@default', with: { text: again } }\n")
	b.own("Bob")
	b.run(rules.RunWaiting)
	b.during = func() {
		if _, err := b.r.Pause(b.ctx, "Mia", "owner", ""); err != nil {
			t.Error(err)
		}
	}
	b.work()
	b.run(rules.RunHeld)
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{}); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunWaiting); b.calls != 1 {
		t.Errorf("%d calls", b.calls)
	}
	b.now = b.now.Add(10 * time.Minute)
	b.work()
	if b.run(rules.RunFinished); b.calls != 2 {
		t.Errorf("%d calls after the wait", b.calls)
	}
}

// TestFastWorker publishes a paused rule again while a worker takes each job the moment it is queued, before the run
// has moved to the turn of that job. The run still goes on.
func TestFastWorker(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.own("Bob")
	if _, err := b.r.Pause(b.ctx, "Mia", "owner", ""); err != nil {
		t.Fatal(err)
	}
	b.work()
	b.run(rules.RunHeld)
	b.queued = b.work
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{}); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); b.calls != 1 {
		t.Errorf("%d calls", b.calls)
	}
}

// TestDrop pauses a rule, and ends what was held when it is published again.
func TestDrop(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	b, _ := newBench(t)
	b.publish(quick)
	b.g.Matched = nil
	b.own("Bob")
	if _, err := b.r.Pause(b.ctx, "Mia", "owner", ""); err != nil {
		t.Fatal(err)
	}
	b.run(rules.RunHeld)
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Drop: true}); err != nil {
		t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunStopped); b.calls != 0 {
		t.Errorf("%d calls", b.calls)
	}
	for _, state := range []string{rules.RunHeld, rules.RunStopped} {
		if n := mem.Total("argus.rules.runs", map[string]string{"outcome": state}); n != 1 {
			t.Errorf("counted %v runs %s, want 1", n, state)
		}
	}
}

// TestRefusedPublish asks a rule to start for too much. The rule that is live stays as it is, here and in the graph.
func TestRefusedPublish(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	for i := range 501 {
		if _, err := b.g.Add(b.ctx, "Person", fmt.Sprint("P", i)); err != nil {
			t.Fatal(err)
		}
	}
	people := strings.Replace(quick, "type: argus.fact.replaced, class: Service, property: ownedBy",
		"type: argus.entity.added", 1)
	people = strings.Replace(people, `\(.after.value.name)`, "new", 1)
	if rule, err := b.r.Save(b.ctx, "Mia", "owner", people, time.Time{}); err != nil || len(rule.Problems) != 0 {
		t.Fatalf("%+v %v", rule, err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Now: true}); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("started for more than 500 things: %v", err)
	}
	b.own("Bob")
	b.work()
	if run := b.run(rules.RunFinished); run.Version != 1 || len(b.told) != 1 {
		t.Errorf("%+v, told %v", run, b.told)
	}
}

// TestSeen refuses to save over, or to publish, what somebody else wrote in the meantime.
func TestSeen(t *testing.T) {
	b, _ := newBench(t)
	first, err := b.r.Save(b.ctx, "Mia", "", owner, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.r.Save(b.ctx, "Leo", "owner", quick, first.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.r.Save(b.ctx, "Mia", "owner", owner, first.UpdatedAt); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("saved over it: %v", err)
	}
	old := rules.Publishing{Seen: first.UpdatedAt}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", old); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("published it unseen: %v", err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", rules.Publishing{Seen: second.UpdatedAt}); err != nil {
		t.Error(err)
	}
}

// twice is a rule with two calls.
var twice = quick + `  - again: { call: 'tell:1.0.0@default', with: { text: again } }
`

// TestStopWins stops a run, and pauses its rule, while the first of two calls is on its way.
func TestStopWins(t *testing.T) {
	for state, act := range map[string]func(b *bench, run string) error{
		rules.RunStopped: func(b *bench, run string) error {
			_, _, err := b.r.Answer(b.ctx, "Mia", run, rules.AnswerStop)
			return err
		},
		rules.RunHeld: func(b *bench, _ string) error {
			_, err := b.r.Pause(b.ctx, "Mia", "owner", "")
			return err
		},
	} {
		b, _ := newBench(t)
		b.publish(twice)
		b.own("Bob")
		id := b.run(rules.RunWaiting).ID
		b.during = func() {
			if err := act(b, id); err != nil {
				t.Error(err)
			}
		}
		b.work()
		b.work()
		if b.run(state); b.calls != 1 {
			t.Errorf("%s: %d calls", state, b.calls)
		}
	}
}

// TestCondition does not run a rule again whose condition could not be worked out.
func TestCondition(t *testing.T) {
	b, _ := newBench(t)
	b.publish(strings.Replace(quick, "property: ownedBy", "property: ownedBy, "+
		"data: '${ (.after.value.name | tonumber) > 3 }'", 1))
	b.own("Bob")
	run := b.run(rules.RunFailed)
	if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, rules.AnswerAgain); !errors.Is(err, fault.ErrConflict) {
		t.Errorf("ran again: %v", err)
	}
	if b.work(); b.calls != 0 {
		t.Errorf("%d calls", b.calls)
	}
}

// TestLaterChange starts the clock of a run when its change is due, not when it was saved.
func TestLaterChange(t *testing.T) {
	b, at := newBench(t)
	b.publish(owner)
	b.g.Matched = nil
	b.own("Bob")
	ms, err := b.g.Matches(b.ctx, 1)
	if err != nil || len(ms) != 1 {
		t.Fatal(ms, err)
	}
	if err := b.g.Take(b.ctx, ms[0].ID); err != nil {
		t.Fatal(err)
	}
	day := b.now.AddDate(0, 0, 30).Truncate(time.Second)
	ms[0].Due = day
	b.g.Put(ms[0])
	b.run(rules.RunWaiting)
	b.now = day
	b.work()
	if b.run(rules.RunWaiting); !(*at)[len(*at)-1].Equal(day.Add(5 * time.Minute)) {
		t.Errorf("goes on at %v", (*at)[len(*at)-1])
	}
}

// TestGraph runs the contract on the graph in memory.
func TestGraph(t *testing.T) {
	rulestest.Contract(t, func(*testing.T) (rules.Graph, rulestest.Driver) {
		g := rulestest.New()
		return g, g
	})
}

// TestARunWaitsForReadableSettings runs a job while the settings cannot be read: it fails before any step, and the run
// goes on once they can.
func TestARunWaitsForReadableSettings(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	b, _ := newBench(t)
	b.publish(quick)
	b.own("Bob")
	run := b.run(rules.RunWaiting)
	job, _ := json.Marshal(map[string]any{"run": run.ID, "turn": 1})
	down := errors.New("the database is away")
	kset.Install(&kset.Resolver{Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
		return nil, down
	}})
	_, err := b.r.Handle(b.ctx, jobs.Job{Scope: scope.Default, Payload: job})
	if !errors.Is(err, kset.ErrUnreadable) || b.calls != 0 {
		t.Errorf("%d calls, %v", b.calls, err)
	}
	b.run(rules.RunWaiting)
	down = nil
	b.work()
	b.run(rules.RunFinished)
}

// TestRunOfDeadJob: a run whose job was tried as often as it may, because the database was away, fails at the next
// start instead of waiting for ever, and goes on when a person says so.
func TestRunOfDeadJob(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.own("Bob")
	down := &jobs.Worker{Store: b.q, Kinds: []string{rules.JobKind}, Concurrency: 1, Backoff: func(int) time.Duration {
		return 0
	}, Handler: func(context.Context, jobs.Job) (json.RawMessage, error) {
		return nil, errors.New("the database is down")
	}}
	for range 40 {
		_, _ = down.RunOnce(b.ctx)
	}
	b.now = b.now.Add(time.Hour)
	if err := b.r.Resume(b.ctx); err != nil {
		t.Fatal(err)
	}
	run := b.run(rules.RunFailed)
	if run.Fault == nil || run.Fault.Detail != "the database is down" {
		t.Errorf("the run says %+v", run.Fault)
	}
	b.goesOn(run.ID)
}

// goesOn answers that a failed run is to go on, after which it makes its one call.
func (b *bench) goesOn(id string) {
	b.t.Helper()
	if _, _, err := b.r.Answer(b.ctx, "Mia", id, rules.AnswerAgain); err != nil {
		b.t.Fatal(err)
	}
	b.work()
	if b.run(rules.RunFinished); b.calls != 1 {
		b.t.Errorf("%d calls, want 1", b.calls)
	}
}

// TestRunFailsWithItsLastTry: the last try of a job that fails ends the wait of its run, with the reason.
func TestRunFailsWithItsLastTry(t *testing.T) {
	away := false
	b, _ := newBench(t, func(o *rules.Options) {
		graphs := o.Graphs
		o.Graphs = func(ctx context.Context, s scope.Scope) (rules.Graph, error) {
			if away {
				return nil, errors.New("the graph is away")
			}
			return graphs(ctx, s)
		}
	})
	b.publish(quick)
	b.own("Bob")
	away = true
	for range 24 {
		b.work()
	}
	b.run(rules.RunWaiting)
	b.work()
	run := b.run(rules.RunFailed)
	if run.Fault == nil || run.Fault.Detail != "the graph is away" {
		t.Errorf("the run says %+v", run.Fault)
	}
	away = false
	b.goesOn(run.ID)
}

// TestPagesOfRuns: runs that began at the same moment are all listed, however they fall on the pages.
func TestPagesOfRuns(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.g.Matched = nil
	for _, who := range []string{"Bob", "Ann", "Bob", "Cid", "Bob"} {
		b.own(who)
	}
	b.follows(5)
	b.sameMoment()
	seen, before := map[string]bool{}, ""
	for range 5 {
		rs, err := b.r.Runs(b.ctx, rules.RunFilter{Limit: 2, Before: before})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			seen[r.ID], before = true, r.ID
		}
	}
	if len(seen) != 5 {
		t.Errorf("the pages show %d of 5 runs", len(seen))
	}
}

// sameMoment makes all runs begin at one time.
func (b *bench) sameMoment() {
	b.t.Helper()
	runs := &store.Table{Name: "rule_runs", Unversioned: true, Columns: store.Cols("id", store.Text, "created_at",
		store.Stamp)}
	err := b.db.InTx(b.ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Set(ctx, runs.Spec(), nil, db.Row{"created_at": store.Now()})
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

// TestAJobThatComesBeforeItsRun runs the job of a turn a moment before the run moves there: it waits for it instead of
// failing, which would bring the job back only much later.
func TestAJobThatComesBeforeItsRun(t *testing.T) {
	b, _ := newBench(t)
	b.publish(quick)
	b.own("Bob")
	run := b.run(rules.RunWaiting)
	early := make(chan error)
	go func() {
		job, _ := json.Marshal(map[string]any{"run": run.ID, "turn": 2})
		_, err := b.r.Handle(b.ctx, jobs.Job{Scope: scope.Default, Payload: job})
		early <- err
	}()
	time.Sleep(50 * time.Millisecond)
	b.work()
	if err := <-early; err != nil {
		t.Errorf("a job that came early: %v", err)
	}
	b.run(rules.RunFinished)
}
