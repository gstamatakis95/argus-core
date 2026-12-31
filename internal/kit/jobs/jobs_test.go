// Tests of the job queue against every store: enqueue and dedupe, fair claiming, retries, dead jobs, waiting
// jobs and leases.

package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ok is a handler that finishes every job with no result.
func ok(context.Context, jobs.Job) (json.RawMessage, error) {
	return nil, nil
}

// TestEnqueueDedupeAndFairness checks dedupe keys, one job per tenant per claim and the running cap.
func TestEnqueueDedupeAndFairness(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	a, b := scope.Scope{Tenant: "a", Namespace: "default"}, scope.Scope{Tenant: "b", Namespace: "default"}
	for range 6 {
		if _, err := q.Enqueue(ctx, a, jobs.Job{Kind: "file"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.Enqueue(ctx, b, jobs.Job{Kind: "file", DedupeKey: "doc1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(ctx, b, jobs.Job{Kind: "file", DedupeKey: "doc1"}); !errors.Is(err, jobs.ErrDuplicate) {
		t.Fatalf("want duplicate, got %v", err)
	}
	other := scope.Scope{Tenant: "b", Namespace: "other"}
	if _, err := q.Enqueue(ctx, other, jobs.Job{Kind: "file", DedupeKey: "doc1"}); err != nil {
		t.Fatalf("another namespace may queue the same key: %v", err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	w := &jobs.Worker{Store: q, Kinds: []string{"file"}, Concurrency: 4, Handler: func(ctx context.Context,
		j jobs.Job) (
		json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		if s, _ := scope.From(ctx); s != j.Scope {
			t.Errorf("context scope %v, job scope %v", s, j.Scope)
		}
		seen[j.Scope.Tenant]++
		return json.RawMessage(`{"ok":true}`), nil
	}}
	n, err := w.RunOnce(ctx)
	if err != nil || n != 2 || seen["a"] != 1 || seen["b"] != 1 {
		t.Fatalf("first claim ran %d (%v) %v, want one job per tenant", n, err, seen)
	}
	for range 10 {
		_, _ = w.RunOnce(ctx)
	}
	if seen["a"] != 6 || seen["b"] != 2 {
		t.Fatalf("not all jobs ran: %v", seen)
	}
}

// TestRunningCap checks that a tenant at its cap gets nothing more until a job ends.
func TestRunningCap(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	for range 3 {
		_, _ = q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	}
	for want, worker := range []string{"w1", "w2"} {
		got, err := q.Claim(ctx, jobs.Claim{Kinds: []string{"k"}, Worker: worker, N: 5, Cap: 1, Lease: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1-want {
			t.Fatalf("claim %d took %d jobs with a cap of 1", want, len(got))
		}
	}
}

// TestRetryDeadAndRequeue checks backoff retries, death after the last attempt, jobs.Fatal, results and Requeue.
func TestRetryDeadAndRequeue(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	s := scope.Default
	id, _ := q.Enqueue(ctx, s, jobs.Job{Kind: "flaky", MaxAttempts: 2})
	bad, _ := q.Enqueue(ctx, s, jobs.Job{Kind: "bad"})
	w := &jobs.Worker{Store: q, Kinds: []string{"flaky", "bad"}, RunningCap: 5,
		Backoff: func(int) time.Duration { return 0 },
		Handler: func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
			if j.Kind == "bad" {
				return nil, jobs.Fatal(errors.New("unreadable file"))
			}
			return nil, errors.New("try again")
		}}
	for range 3 {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	j, err := q.Get(ctx, "default", id)
	if err != nil || j.State != jobs.Dead || j.Attempts != 2 || j.LastError != "try again" {
		t.Fatalf("flaky job %+v (%v)", j, err)
	}
	if j, _ = q.Get(ctx, "default", bad); j.State != jobs.Dead || j.Attempts != 1 {
		t.Fatalf("bad job %+v", j)
	}
	if _, err := q.Requeue(ctx, []int64{id}, ""); err != nil {
		t.Fatal(err)
	}
	w.Handler = func(context.Context, jobs.Job) (json.RawMessage, error) { return json.RawMessage(`{"n":1}`), nil }
	if n, _ := w.RunOnce(ctx); n != 1 {
		t.Fatalf("requeued job did not run")
	}
	if j, _ = q.Get(ctx, "default", id); j.State != jobs.Done ||
		strings.ReplaceAll(string(j.Result), " ", "") != `{"n":1}` {
		t.Fatalf("requeued job %+v result %s", j, j.Result)
	}
}

// TestWaitingJobs checks that a waiting job is not claimed until MarkReady.
func TestWaitingJobs(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	id, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "upload", State: jobs.Waiting,
		BlobKey: "default/default/x.pdf"})
	w := &jobs.Worker{Store: q, Kinds: []string{"upload"}, Handler: ok}
	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("a waiting job was claimed")
	}
	if err := q.MarkReady(ctx, "default", id); err != nil {
		t.Fatal(err)
	}
	if n, _ := w.RunOnce(ctx); n != 1 {
		t.Fatal("a ready job was not claimed")
	}
	if j, _ := q.Get(ctx, "default", id); j.BlobKey != "default/default/x.pdf" || j.State != jobs.Done {
		t.Fatalf("job %+v", j)
	}
}

// TestExpiredLeaseIsTakenOver checks that a crashed worker's job returns and that its late finish changes nothing.
func TestExpiredLeaseIsTakenOver(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	id, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	if got, err := q.Claim(ctx, jobs.Claim{Kinds: []string{"k"}, Worker: "dead", N: 1, Cap: 1,
		Lease: time.Millisecond}); err != nil || len(got) != 1 {
		t.Fatalf("claim %v %v", got, err)
	}
	time.Sleep(10 * time.Millisecond)
	var ran atomic.Int32
	w := &jobs.Worker{Store: q, Kinds: []string{"k"}, Handler: func(context.Context, jobs.Job) (json.RawMessage,
		error) {
		ran.Add(1)
		return nil, nil
	}}
	if n, _ := w.RunOnce(ctx); n != 1 || ran.Load() != 1 {
		t.Fatalf("expired lease not taken over")
	}
	if next, err := q.Finish(ctx, id, "dead", jobs.Outcome{End: "retry", Error: "late"}); err != nil || next != "" {
		t.Fatalf("late finish changed the job: %v %v", next, err)
	}
	if j, _ := q.Get(ctx, "default", id); j.State != jobs.Done || j.Attempts != 2 {
		t.Fatalf("job %+v", j)
	}
}

// quiet hides a store's bell, so that it behaves like a queue that only other processes fill.
type quiet struct{ jobs.Store }

// OnReady never calls wake.
func (quiet) OnReady(func()) func() {
	return func() {}
}

// runOne starts a worker, queues a job once it is idle and returns how long the job waited.
func runOne(t *testing.T, q, seen jobs.Store, idle time.Duration) time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan int64, 1)
	w := &jobs.Worker{Store: seen, Kinds: []string{"k"}, Idle: idle, Handler: func(_ context.Context, j jobs.Job) (
		json.RawMessage, error) {
		done <- j.ID
		return nil, nil
	}}
	go func() { _ = w.Run(ctx) }()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	id, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got != id {
			t.Fatalf("ran %d, want %d", got, id)
		}
	case <-ctx.Done():
		t.Fatal("the worker did not find the job")
	}
	return time.Since(start)
}

// TestRunWakesInProcess checks that a job queued by the worker's own process does not wait for the interval.
func TestRunWakesInProcess(t *testing.T) {
	q := dbtest.Jobs(t)
	runOne(t, q, q, time.Hour)
}

// TestRunFindsWorkOfOthers checks that an idle worker finds a job another process queued.
func TestRunFindsWorkOfOthers(t *testing.T) {
	q := dbtest.Jobs(t)
	if took := runOne(t, q, quiet{q}, 100*time.Millisecond); took > 3*time.Second {
		t.Fatalf("the job waited %v with an interval of 100 ms", took)
	}
}

// TestRunDrainsWithoutWaiting checks that a backlog of one tenant runs without idling between jobs.
func TestRunDrainsWithoutWaiting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	q := dbtest.Jobs(t)
	const n = 20
	for range n {
		if _, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{}, n)
	w := &jobs.Worker{Store: quiet{q}, Kinds: []string{"k"}, Idle: time.Hour, Handler: func(context.Context,
		jobs.Job) (json.RawMessage, error) {
		done <- struct{}{}
		return nil, nil
	}}
	go func() { _ = w.Run(ctx) }()
	for i := range n {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("%d of %d jobs ran", i, n)
		}
	}
}

// traces is a sink whose only span has a name. It notes how jobs refer to it.
type traces struct {
	telemetry.Null
	seen chan string
}

// Inject names the span.
func (s traces) Inject(_ context.Context, h http.Header) { h.Set("traceparent", "asked") }

// Continue notes a job that goes on with a trace.
func (s traces) Continue(ctx context.Context, h http.Header) context.Context {
	s.seen <- "goes on with " + h.Get("traceparent")
	return ctx
}

// Link notes a job that points to a trace.
func (s traces) Link(ctx context.Context, h http.Header) context.Context {
	s.seen <- "points to " + h.Get("traceparent")
	return ctx
}

// TestTheTraceOfAJob runs a job that starts soon, which belongs to the trace of who asked, and one of many, which has a
// trace of its own.
func TestTheTraceOfAJob(t *testing.T) {
	s := traces{seen: make(chan string, 1)}
	telemetry.Use(s)
	defer telemetry.Use(telemetry.Null{})
	q := jobs.NewMemory()
	w := &jobs.Worker{Store: q, Kinds: []string{"read"}, Lease: time.Minute,
		Handler: func(context.Context, jobs.Job) (json.RawMessage, error) { return nil, nil }}
	for want, ctx := range map[string]context.Context{"goes on with asked": t.Context(),
		"points to asked": jobs.Apart(t.Context())} {
		if _, err := q.Enqueue(ctx, scope.Scope{Tenant: "t", Namespace: "n"}, jobs.Job{Kind: "read"}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-s.seen; got != want {
			t.Errorf("the job %s, want %s", got, want)
		}
	}
}

// TestDue checks what counts as work: a ready job of the kind whose time has come, or an expired lease.
func TestDue(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	want := func(what string, want bool) {
		t.Helper()
		if got, err := q.Due(ctx, []string{"k"}); err != nil || got != want {
			t.Fatalf("%s: due %v (%v), want %v", what, got, err, want)
		}
	}
	want("empty queue", false)
	for _, j := range []jobs.Job{{Kind: "other"}, {Kind: "k", State: jobs.Waiting},
		{Kind: "k", RunAfter: time.Now().Add(time.Hour)}} {
		if _, err := q.Enqueue(ctx, scope.Default, j); err != nil {
			t.Fatal(err)
		}
	}
	want("another kind, a waiting job and a later one", false)
	if _, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"}); err != nil {
		t.Fatal(err)
	}
	want("a ready job", true)
	take := func(lease time.Duration) {
		t.Helper()
		c := jobs.Claim{Kinds: []string{"k"}, Worker: "w", N: 1, Cap: 1, Lease: lease}
		if got, err := q.Claim(ctx, c); err != nil || len(got) != 1 {
			t.Fatalf("claim %v %v", got, err)
		}
	}
	take(time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	want("an expired lease", true)
	take(time.Minute)
	want("a job that is running", false)
}

// TestReap checks that the reaper kills stale waiting jobs, deletes old done jobs and returns expired leases.
func TestReap(t *testing.T) {
	ctx := context.Background()
	q := dbtest.Jobs(t)
	stale, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "upload", State: jobs.Waiting})
	finished, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	w := &jobs.Worker{Store: q, Kinds: []string{"k"}, Handler: ok}
	_, _ = w.RunOnce(ctx)
	time.Sleep(5 * time.Millisecond)
	n, err := q.Reap(ctx, time.Millisecond, time.Millisecond)
	if err != nil || n != 2 {
		t.Fatalf("reaped %d (%v), want 2", n, err)
	}
	if j, _ := q.Get(ctx, "default", stale); j.State != jobs.Dead {
		t.Fatalf("stale waiting job %+v", j)
	}
	if _, err := q.Get(ctx, "default", finished); err == nil {
		t.Fatal("old done job was kept")
	}
	if b := jobs.ExpBackoff(15*time.Second, time.Hour)(3); b < time.Minute || b > 72*time.Second {
		t.Fatalf("backoff of attempt 3 is %v", b)
	}
}

// TestClaimOfNothing asks for no jobs, and for fewer than none.
func TestClaimOfNothing(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	if _, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, -1} {
		got, err := q.Claim(ctx, jobs.Claim{Kinds: []string{"k"}, Worker: "w", N: n, Cap: 1, Lease: time.Minute})
		if err != nil || len(got) != 0 {
			t.Errorf("a claim of %d took %d jobs (%v)", n, len(got), err)
		}
	}
}

// TestClaimOrder: each tenant gives its most urgent job that is due and of the kinds, the oldest of several, and the
// most urgent of those come first.
func TestClaimOrder(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	past := time.Now().Add(-time.Hour)
	want := map[string]int64{}
	for _, tenant := range []string{"a", "b", "c"} {
		for i, j := range []jobs.Job{{Kind: "other", Priority: 9}, {Kind: "k", RunAfter: past}, {Kind: "k",
			Priority: 5, RunAfter: time.Now().Add(time.Hour)},
			{Kind: "k", Priority: int(tenant[0] - 'a'), RunAfter: past},
			{Kind: "k", Priority: int(tenant[0] - 'a'), RunAfter: past.Add(-time.Minute)}} {
			id, err := q.Enqueue(ctx, scope.Scope{Tenant: tenant, Namespace: "n"}, j)
			if err != nil {
				t.Fatal(err)
			}
			if i == 4 {
				want[tenant] = id
			}
		}
	}
	got, err := q.Claim(ctx, jobs.Claim{Kinds: []string{"k"}, Worker: "w", N: 2, Cap: 1, Lease: time.Minute})
	if err != nil || len(got) != 2 {
		t.Fatalf("claimed %v, %v", got, err)
	}
	for _, j := range got {
		if j.Scope.Tenant == "a" || j.ID != want[j.Scope.Tenant] {
			t.Errorf("claimed %+v, want one of %v but not that of a", j, want)
		}
	}
}

// TestDrop: the jobs of a tenant go, but for one and those that run, and other tenants keep theirs.
func TestDrop(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	acme, other := scope.Scope{Tenant: "acme", Namespace: "a"}, scope.Scope{Tenant: "other", Namespace: "a"}
	add := func(s scope.Scope, kind string) int64 {
		id, err := q.Enqueue(ctx, s, jobs.Job{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	runs := add(acme, "runs")
	if got, err := q.Claim(ctx, jobs.Claim{Worker: "w", Kinds: []string{"runs"}, N: 1, Cap: 1,
		Lease: time.Minute}); err != nil || len(got) != 1 {
		t.Fatalf("claimed %v, %v", got, err)
	}
	gone, kept, theirs := add(acme, "waits"), add(acme, "erase"), add(other, "waits")
	if n, err := q.Drop(ctx, "acme", kept); err != nil || n != 1 {
		t.Fatalf("%d run, %v", n, err)
	}
	for id, there := range map[int64]bool{runs: true, gone: false, kept: true} {
		if _, err := q.Get(ctx, "acme", id); (err == nil) != there {
			t.Errorf("job %d: %v", id, err)
		}
	}
	if _, err := q.Get(ctx, "other", theirs); err != nil {
		t.Error(err)
	}
}

// TestClear: every job of a namespace goes, also one that runs, whose worker stops. The other namespaces keep theirs.
func TestClear(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	gone, kept := scope.Scope{Tenant: "acme", Namespace: "a"}, scope.Scope{Tenant: "acme", Namespace: "b"}
	ids := map[int64]bool{}
	for s, there := range map[scope.Scope]bool{gone: false, kept: true} {
		for _, kind := range []string{"runs", "waits"} {
			id, err := q.Enqueue(ctx, s, jobs.Job{Kind: kind})
			if err != nil {
				t.Fatal(err)
			}
			ids[id] = there
		}
	}
	w := &jobs.Worker{Store: q, Kinds: []string{"runs"}, Lease: 300 * time.Millisecond,
		Handler: func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
			if j.Scope == kept {
				return nil, nil
			}
			if n, err := q.Clear(ctx, gone); err != nil || n != 1 {
				t.Errorf("%d ran, %v", n, err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
				t.Error("the job goes on after it was deleted")
			}
			return nil, ctx.Err()
		}}
	for n := 1; n > 0; {
		var err error
		if n, err = w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for id, there := range ids {
		if _, err := q.Get(ctx, "acme", id); (err == nil) != there {
			t.Errorf("job %d: %v", id, err)
		}
	}
}

// Tests of a worker whose store fails it: a lease that cannot be renewed, an outcome that cannot be written, and what
// is left behind.

// cutOff is a store that one worker cannot reach any more, as when its network or its pool is gone.
type cutOff struct{ jobs.Store }

// Extend fails as a query without a connection does.
func (cutOff) Extend(context.Context, int64, string, time.Duration) (bool, error) {
	return false, errors.New("connection refused")
}

// TestCutOffWorkerStops: a worker that could not renew its lease must stop before another one may take the job.
func TestCutOffWorkerStops(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	if _, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"}); err != nil {
		t.Fatal(err)
	}
	var running, most atomic.Int32
	h := func(ctx context.Context, _ jobs.Job) (json.RawMessage, error) {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		select {
		case <-ctx.Done():
		case <-time.After(600 * time.Millisecond):
		}
		return nil, nil
	}
	first := &jobs.Worker{Store: cutOff{q}, Kinds: []string{"k"}, Name: "a", Lease: 100 * time.Millisecond, Handler: h}
	second := &jobs.Worker{Store: q, Kinds: []string{"k"}, Name: "b", Lease: 100 * time.Millisecond, Handler: h}
	done := make(chan bool)
	go func() { _, _ = first.RunOnce(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	_, _ = second.RunOnce(ctx)
	<-done
	if most.Load() > 1 {
		t.Errorf("%d workers ran one job at the same time", most.Load())
	}
}

// blip is a store whose first Finish fails, as when a database is restarted.
type blip struct {
	jobs.Store
	n *atomic.Int32
}

// Finish fails once.
func (b blip) Finish(ctx context.Context, id int64, w string, o jobs.Outcome) (jobs.State, error) {
	if b.n.Add(1) == 1 {
		return "", errors.New("the connection was reset")
	}
	return b.Store.Finish(ctx, id, w, o)
}

// TestFinishBlip: finished work must not be done again because its outcome could not be written the first time.
func TestFinishBlip(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	id, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	ran := 0
	w := &jobs.Worker{Store: blip{q, &atomic.Int32{}}, Kinds: []string{"k"}, Lease: 50 * time.Millisecond,
		Handler: func(context.Context, jobs.Job) (json.RawMessage, error) { ran++; return nil, nil }}
	_, _ = w.RunOnce(ctx)
	time.Sleep(80 * time.Millisecond)
	_, _ = w.RunOnce(ctx)
	j, _ := q.Get(ctx, "default", id)
	if ran != 1 || j.State != jobs.Done {
		t.Errorf("the job ran %d times, it is %s after %d attempts", ran, j.State, j.Attempts)
	}
}

// slow is a store that one worker cannot reach until open is closed. Its outcome arrives after that.
type slow struct {
	jobs.Store
	open <-chan struct{}
}

// Extend fails as long as the store is away.
func (slow) Extend(context.Context, int64, string, time.Duration) (bool, error) {
	return false, errors.New("connection refused")
}

// Finish waits for the store.
func (s slow) Finish(ctx context.Context, id int64, w string, o jobs.Outcome) (jobs.State, error) {
	<-s.open
	return s.Store.Finish(context.WithoutCancel(ctx), id, w, o)
}

// TestLateOutcomeOfAnEarlierRun: a run that lost its job must not end the next run of it, also when a worker of the
// same name has both.
func TestLateOutcomeOfAnEarlierRun(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	id, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k"})
	const lease = 200 * time.Millisecond
	back, ended := make(chan struct{}), make(chan bool)
	fails := func(context.Context, jobs.Job) (json.RawMessage, error) {
		return nil, errors.New("the first run failed")
	}
	first := &jobs.Worker{Store: slow{q, back}, Kinds: []string{"k"}, Name: "w", Lease: lease, Handler: fails}
	go func() { _, _ = first.RunOnce(ctx); close(ended) }()
	time.Sleep(lease + lease/2)
	second := &jobs.Worker{Store: q, Kinds: []string{"k"}, Name: "w", Lease: time.Minute,
		Handler: func(context.Context, jobs.Job) (json.RawMessage, error) {
			close(back)
			<-ended
			if j, _ := q.Get(ctx, "default", id); j.State != jobs.Running {
				t.Errorf("the job is %s while its second run goes on", j.State)
			}
			return nil, nil
		}}
	if n, err := second.RunOnce(ctx); n != 1 || err != nil {
		t.Fatalf("the second run did not start: %d, %v", n, err)
	}
	if j, _ := q.Get(ctx, "default", id); j.State != jobs.Done || j.Attempts != 2 || j.LastError != "" {
		t.Errorf("the job is %s after %d attempts: %s", j.State, j.Attempts, j.LastError)
	}
}

// TestUncleanOutcome: a NUL or broken UTF-8 in an error or a result does not keep it from being recorded, and a long
// error is cut.
func TestUncleanOutcome(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	bad, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "bad"})
	good, _ := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "good"})
	w := &jobs.Worker{Store: q, Kinds: []string{"bad", "good"}, RunningCap: 2, Lease: 500 * time.Millisecond,
		Handler: func(_ context.Context, j jobs.Job) (json.RawMessage, error) {
			if j.Kind == "bad" {
				return nil, jobs.Fatal(errors.New("a\x00b\xff" + strings.Repeat("é", 3000)))
			}
			return json.RawMessage(`{"text":"a\u0000b"}`), nil
		}}
	for range 2 {
		_, _ = w.RunOnce(ctx)
	}
	j, _ := q.Get(ctx, "default", bad)
	if j.State != jobs.Dead || !strings.HasPrefix(j.LastError, "fatal: ab\uFFFDé") || len([]rune(j.LastError)) != 2000 {
		t.Errorf("the job that failed is %s with %q", j.State, j.LastError)
	}
	j, _ = q.Get(ctx, "default", good)
	if j.State != jobs.Done || strings.ReplaceAll(string(j.Result), " ", "") != `{"text":"ab"}` {
		t.Errorf("the job that went well is %s with %s", j.State, j.Result)
	}
}

// TestUncleanPayload: a payload with a NUL is queued without it.
func TestUncleanPayload(t *testing.T) {
	ctx, q := context.Background(), dbtest.Jobs(t)
	id, err := q.Enqueue(ctx, scope.Default, jobs.Job{Kind: "k", Payload: json.RawMessage(`{"text":"a\u0000b"}`)})
	if err != nil {
		t.Fatal(err)
	}
	j, err := q.Get(ctx, "default", id)
	if err != nil || strings.ReplaceAll(string(j.Payload), " ", "") != `{"text":"ab"}` {
		t.Errorf("the payload is %s, %v", j.Payload, err)
	}
}

// reaped is a store that tells when it is cleared.
type reaped struct {
	jobs.Store
	called chan<- time.Duration
}

// Reap hands over how long finished jobs are kept.
func (r reaped) Reap(ctx context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	r.called <- keepDone
	return r.Store.Reap(ctx, waitingTTL, keepDone)
}

// TestWorkerClears: a worker drops what is over by itself, without anybody who calls the reaper.
func TestWorkerClears(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called, done := make(chan time.Duration, 1), make(chan struct{})
	w := &jobs.Worker{Store: reaped{dbtest.Jobs(t), called}, Kinds: []string{"k"}, Handler: ok}
	go func() {
		defer close(done)
		_ = w.Run(ctx)
	}()
	select {
	case keep := <-called:
		if keep < 24*time.Hour {
			t.Errorf("finished jobs are kept for %v", keep)
		}
	case <-time.After(5 * time.Second):
		t.Error("nothing was cleared")
	}
	cancel()
	<-done
}
