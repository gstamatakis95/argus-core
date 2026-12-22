// Tests of the rules service over the graph in memory: from writing a rule to its runs, with waits, failures,
// answers, pauses and crashes.

package rules_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/flow"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-core/internal/kit/jq"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/rules"
	"github.com/gstamatakis95/argus-core/internal/rules/action"
	"github.com/gstamatakis95/argus-core/internal/rules/rulestest"
	"github.com/gstamatakis95/argus-core/ports/secrets"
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
	q     jobs.Store
	now   time.Time
	told  []string
	fail  error
	gone  bool
	calls int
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
}

// Enqueue notes the time and makes the job due.
func (q queue) Enqueue(ctx context.Context, s scope.Scope, j jobs.Job) (int64, error) {
	*q.at = append(*q.at, j.RunAfter)
	j.RunAfter = time.Time{}
	return q.Store.Enqueue(ctx, s, j)
}

// newBench opens the service.
func newBench(t *testing.T) (*bench, *[]time.Time) {
	t.Helper()
	at := &[]time.Time{}
	b := &bench{t: t, ctx: context.Background(), g: rulestest.New(), q: jobstest.Store(t), now: time.Now().UTC()}
	r, err := rules.Open(b.ctx, dbtest.Schema(t, store.Migrations(), rules.Migrations()), scope.Default, rules.Options{
		Graphs:  func(context.Context, scope.Scope) (rules.Graph, error) { return b.g, nil },
		Jobs:    queue{Store: b.q, at: at},
		Actions: func(action.Connections) action.Source { return b.tell() }, Secrets: &secrets.Memory{},
		Now: func() time.Time { return b.now }})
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
	if _, err := b.r.Save(b.ctx, "Mia", id, src); err != nil {
		b.t.Fatal(err)
	}
	rule, _, err := b.r.Publish(b.ctx, "Mia", "owner", false)
	if err != nil {
		b.t.Fatal(err)
	}
	return rule
}

// work runs the jobs that are there.
func (b *bench) work() {
	b.t.Helper()
	w := &jobs.Worker{Store: b.q, Kinds: []string{rules.JobKind}, Concurrency: 1, Handler: b.r.Handle}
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
		if _, _, err := b.r.Answer(b.ctx, "Mia", run.ID, answer); !errors.Is(err, rules.ErrConflict) {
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
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", false); err != nil {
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
	rule, err := b.r.Save(b.ctx, "Mia", "owner", bad)
	if err != nil || len(rule.Problems) != 1 || !rule.Changed || rule.State != rules.Live {
		t.Fatalf("%+v %v", rule, err)
	}
	if _, _, err := b.r.Publish(b.ctx, "Mia", "owner", false); !errors.Is(err, rules.ErrInvalid) {
		t.Fatalf("published with a mistake: %v", err)
	}
	b.publish(quick)
	if _, err := b.r.Restore(b.ctx, "Mia", "owner", 1); err != nil {
		t.Fatal(err)
	}
	rule, _, err = b.r.Publish(b.ctx, "Mia", "owner", false)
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
	if _, err := b.r.Save(b.ctx, "Mia", "", owner); !errors.Is(err, rules.ErrConflict) {
		t.Errorf("a second rule with the name: %v", err)
	}
	if _, err := b.r.Save(b.ctx, "Mia", "", "do: ["); !errors.Is(err, rules.ErrInvalid) {
		t.Errorf("a text that is no rule: %v", err)
	}
}

// TestStartNow publishes a rule that also starts for what holds.
func TestStartNow(t *testing.T) {
	b, _ := newBench(t)
	b.own("Bob")
	if _, err := b.r.Save(b.ctx, "Mia", "", quick); err != nil {
		t.Fatal(err)
	}
	if _, n, err := b.r.Publish(b.ctx, "Mia", "owner", true); err != nil || n != 1 {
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

// TestStorm pauses a rule that starts too often.
func TestStorm(t *testing.T) {
	t.Setenv("ARGUS_RULES_PER_HOUR", "3")
	b, _ := newBench(t)
	b.publish(quick)
	for range 3 {
		b.own("Bob")
		b.own("Ann")
	}
	rule, err := b.r.Get(b.ctx, "owner")
	if err != nil || rule.State != rules.Paused || !strings.Contains(rule.Note, "3 times") {
		t.Errorf("%+v %v", rule, err)
	}
}

// TestGraph runs the contract on the graph in memory.
func TestGraph(t *testing.T) {
	rulestest.Contract(t, func(*testing.T) (rules.Graph, rulestest.Driver) {
		g := rulestest.New()
		return g, g
	})
}
