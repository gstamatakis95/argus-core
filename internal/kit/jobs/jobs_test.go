// Tests of the job queue against a real Postgres: enqueue and dedupe, fair claiming, retries, dead jobs, waiting
// jobs and leases.

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// open gives a fresh schema with the queue migrated.
func open(t *testing.T) *db.DB {
	return dbtest.Schema(t, Migrations())
}

// ok is a handler that finishes every job with no result.
func ok(context.Context, Job) (json.RawMessage, error) {
	return nil, nil
}

// TestEnqueueDedupeAndFairness checks dedupe keys, one job per tenant per claim and the running cap.
func TestEnqueueDedupeAndFairness(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	a, b := scope.Scope{Tenant: "a", Namespace: "default"}, scope.Scope{Tenant: "b", Namespace: "default"}
	for i := 0; i < 6; i++ {
		if _, err := Enqueue(ctx, d, a, Job{Kind: "file"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Enqueue(ctx, d, b, Job{Kind: "file", DedupeKey: "doc1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, d, b, Job{Kind: "file", DedupeKey: "doc1"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want duplicate, got %v", err)
	}
	other := scope.Scope{Tenant: "b", Namespace: "other"}
	if _, err := Enqueue(ctx, d, other, Job{Kind: "file", DedupeKey: "doc1"}); err != nil {
		t.Fatalf("another namespace may queue the same key: %v", err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	w := &Worker{DB: d, Kinds: []string{"file"}, Concurrency: 4, Handler: func(ctx context.Context, j Job) (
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
	for i := 0; i < 10; i++ {
		_, _ = w.RunOnce(ctx)
	}
	if seen["a"] != 6 || seen["b"] != 2 {
		t.Fatalf("not all jobs ran: %v", seen)
	}
}

// TestRunningCap checks that a tenant at its cap gets nothing more until a job ends.
func TestRunningCap(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	for i := 0; i < 3; i++ {
		_, _ = Enqueue(ctx, d, scope.Default, Job{Kind: "k"})
	}
	for want, worker := range []string{"w1", "w2"} {
		rows, err := d.Pool.Query(ctx, "SELECT * FROM claim_jobs('{k}', $1, 5, 1, '1 minute')", worker)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := scan(rows)
		if len(got) != 1-want {
			t.Fatalf("claim %d took %d jobs with a cap of 1", want, len(got))
		}
	}
}

// TestRetryDeadAndRequeue checks backoff retries, death after the last attempt, Fatal, results and Requeue.
func TestRetryDeadAndRequeue(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	s := scope.Default
	id, _ := Enqueue(ctx, d, s, Job{Kind: "flaky", MaxAttempts: 2})
	bad, _ := Enqueue(ctx, d, s, Job{Kind: "bad"})
	w := &Worker{DB: d, Kinds: []string{"flaky", "bad"}, RunningCap: 5, Backoff: func(int) time.Duration { return 0 },
		Handler: func(ctx context.Context, j Job) (json.RawMessage, error) {
			if j.Kind == "bad" {
				return nil, Fatal(errors.New("unreadable file"))
			}
			return nil, errors.New("try again")
		}}
	for i := 0; i < 3; i++ {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	j, err := Get(ctx, d, s, id)
	if err != nil || j.State != Dead || j.Attempts != 2 || j.LastError != "try again" {
		t.Fatalf("flaky job %+v (%v)", j, err)
	}
	if j, _ = Get(ctx, d, s, bad); j.State != Dead || j.Attempts != 1 {
		t.Fatalf("bad job %+v", j)
	}
	if err := Requeue(ctx, d, s, id); err != nil {
		t.Fatal(err)
	}
	w.Handler = func(context.Context, Job) (json.RawMessage, error) { return json.RawMessage(`{"n":1}`), nil }
	if n, _ := w.RunOnce(ctx); n != 1 {
		t.Fatalf("requeued job did not run")
	}
	if j, _ = Get(ctx, d, s, id); j.State != Done || string(j.Result) != `{"n": 1}` {
		t.Fatalf("requeued job %+v result %s", j, j.Result)
	}
}

// TestWaitingJobs checks that a waiting job is not claimed until MarkReady.
func TestWaitingJobs(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	id, _ := Enqueue(ctx, d, scope.Default, Job{Kind: "upload", State: Waiting, BlobKey: "default/default/x.pdf"})
	w := &Worker{DB: d, Kinds: []string{"upload"}, Handler: ok}
	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("a waiting job was claimed")
	}
	if err := MarkReady(ctx, d, scope.Default, id); err != nil {
		t.Fatal(err)
	}
	if n, _ := w.RunOnce(ctx); n != 1 {
		t.Fatal("a ready job was not claimed")
	}
	if j, _ := Get(ctx, d, scope.Default, id); j.BlobKey != "default/default/x.pdf" || j.State != Done {
		t.Fatalf("job %+v", j)
	}
}

// TestExpiredLeaseIsTakenOver checks that a crashed worker's job returns and that its late finish changes nothing.
func TestExpiredLeaseIsTakenOver(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	id, _ := Enqueue(ctx, d, scope.Default, Job{Kind: "k"})
	rows, err := d.Pool.Query(ctx, "SELECT * FROM claim_jobs('{k}', 'dead', 1, 1, '1 millisecond')")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := scan(rows); err != nil || len(got) != 1 {
		t.Fatalf("claim %v %v", got, err)
	}
	time.Sleep(10 * time.Millisecond)
	var ran atomic.Int32
	w := &Worker{DB: d, Kinds: []string{"k"}, Handler: func(context.Context, Job) (json.RawMessage, error) {
		ran.Add(1)
		return nil, nil
	}}
	if n, _ := w.RunOnce(ctx); n != 1 || ran.Load() != 1 {
		t.Fatalf("expired lease not taken over")
	}
	var next *string
	if err := d.Pool.QueryRow(ctx, "SELECT finish_job($1, 'dead', 'retry', 'late', NULL, '0')",
		id).Scan(&next); err != nil || next != nil {
		t.Fatalf("late finish changed the job: %v %v", next, err)
	}
	if j, _ := Get(ctx, d, scope.Default, id); j.State != Done || j.Attempts != 2 {
		t.Fatalf("job %+v", j)
	}
}

// TestRunWakesOnNotify checks that a running worker picks up a job soon after it is queued.
func TestRunWakesOnNotify(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := open(t)
	done := make(chan int64, 1)
	w := &Worker{DB: d, Kinds: []string{"k"}, Poll: time.Minute, Handler: func(_ context.Context, j Job) (
		json.RawMessage, error) {
		done <- j.ID
		return nil, nil
	}}
	go func() { _ = w.Run(ctx) }()
	time.Sleep(200 * time.Millisecond)
	id, _ := Enqueue(ctx, d, scope.Default, Job{Kind: "k"})
	select {
	case got := <-done:
		if got != id {
			t.Fatalf("ran %d, want %d", got, id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not wake on notify")
	}
}

// TestListenWakesAtOnce checks that a worker looks for jobs again once it listens, without any notification.
func TestListenWakesAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w := &Worker{DB: open(t), Kinds: []string{"k"}}
	wake := make(chan struct{}, 1)
	go func() { _ = w.listenOnce(ctx, wake) }()
	select {
	case <-wake:
	case <-ctx.Done():
		t.Fatal("the listener did not wake the worker")
	}
}

// TestReap checks that the reaper kills stale waiting jobs, deletes old done jobs and returns expired leases.
func TestReap(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	stale, _ := Enqueue(ctx, d, scope.Default, Job{Kind: "upload", State: Waiting})
	finished, _ := Enqueue(ctx, d, scope.Default, Job{Kind: "k"})
	w := &Worker{DB: d, Kinds: []string{"k"}, Handler: ok}
	_, _ = w.RunOnce(ctx)
	time.Sleep(5 * time.Millisecond)
	n, err := Reap(ctx, d, time.Millisecond, time.Millisecond)
	if err != nil || n != 2 {
		t.Fatalf("reaped %d (%v), want 2", n, err)
	}
	if j, _ := Get(ctx, d, scope.Default, stale); j.State != Dead {
		t.Fatalf("stale waiting job %+v", j)
	}
	if _, err := Get(ctx, d, scope.Default, finished); err == nil {
		t.Fatal("old done job was kept")
	}
	if b := ExpBackoff(15*time.Second, time.Hour)(3); b < time.Minute || b > 72*time.Second {
		t.Fatalf("backoff of attempt 3 is %v", b)
	}
}
