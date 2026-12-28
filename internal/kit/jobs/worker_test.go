// Tests of a worker whose store fails it: a lease that cannot be renewed, an outcome that cannot be written, and what
// is left behind.

package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// cutOff is a store that one worker cannot reach any more, as when its network or its pool is gone.
type cutOff struct{ jobs.Store }

// Extend fails as a query without a connection does.
func (cutOff) Extend(context.Context, int64, string, time.Duration) (bool, error) {
	return false, errors.New("connection refused")
}

// TestCutOffWorkerStops: a worker that could not renew its lease must stop before another one may take the job.
func TestCutOffWorkerStops(t *testing.T) {
	ctx, q := context.Background(), jobstest.Store(t)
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
	ctx, q := context.Background(), jobstest.Store(t)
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
	ctx, q := context.Background(), jobstest.Store(t)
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
	ctx, q := context.Background(), jobstest.Store(t)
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
	ctx, q := context.Background(), jobstest.Store(t)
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
	w := &jobs.Worker{Store: reaped{jobstest.Store(t), called}, Kinds: []string{"k"}, Handler: ok}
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
