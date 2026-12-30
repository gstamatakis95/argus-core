// The worker side of the queue: claim a fair batch, run each job under a lease that a heartbeat keeps alive, and
// record the outcome. A worker looks again at once after it took or finished a job and when its own process queues
// one. Otherwise it is idle and asks the store once per interval whether anything is due, which is one cheap read. Once
// an hour it clears away what is over.

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Handler runs one job and may return a result to keep with it. A nil error marks it done, a Fatal error kills it
// at once, and any other error retries it with backoff until its attempts run out. The context carries the job's
// scope and ends when the lease is lost.
type Handler func(ctx context.Context, j Job) (json.RawMessage, error)

// ErrFatal wraps an error that retrying cannot fix.
var ErrFatal = errors.New("fatal")

// How long the queue keeps what is over, an upload that never came and a finished job, and how often a worker clears it
// away.
const (
	keepWaiting = 24 * time.Hour
	keepDone    = 7 * 24 * time.Hour
	clearEvery  = time.Hour
)

// Fatal marks err as permanent: the job goes dead instead of being retried.
func Fatal(err error) error {
	return fmt.Errorf("%w: %w", ErrFatal, err)
}

// Worker takes jobs of some kinds from the queue. OnFinish, when set, is told how each run ended: done, retry, dead,
// or lost when another worker had taken the job over.
type Worker struct {
	Store       Store
	Kinds       []string
	Handler     Handler
	Concurrency int
	RunningCap  int
	Lease       time.Duration
	Idle        time.Duration
	Backoff     func(attempt int) time.Duration
	Name        string
	OnFinish    func(j Job, outcome string, took time.Duration)
}

// defaults fills unset fields.
func (w *Worker) defaults() {
	if w.Concurrency <= 0 {
		w.Concurrency = 4
	}
	if w.RunningCap <= 0 {
		w.RunningCap = max(1, w.Concurrency/2)
	}
	if w.Lease <= 0 {
		w.Lease = time.Minute
	}
	if w.Idle <= 0 {
		w.Idle = time.Second
	}
	if w.Backoff == nil {
		w.Backoff = ExpBackoff(15*time.Second, time.Hour)
	}
	if w.Name == "" {
		host, _ := os.Hostname()
		w.Name = host + "/" + textutil.NewID("w")
	}
}

// ExpBackoff waits base * 2^(attempt-1), capped at limit, plus up to 20% jitter: the platform worker's rule.
func ExpBackoff(base, limit time.Duration) func(int) time.Duration {
	return func(attempt int) time.Duration {
		d := time.Duration(float64(base) * math.Pow(2, float64(max(attempt-1, 0))))
		if d <= 0 || d > limit {
			d = limit
		}
		return d + time.Duration(rand.Int64N(int64(d)/5+1))
	}
}

// Run works the queue until ctx ends, then waits for running jobs to finish.
func (w *Worker) Run(ctx context.Context) error {
	w.defaults()
	bell := make(chan struct{}, 1)
	wake := func() {
		select {
		case bell <- struct{}{}:
		default:
		}
	}
	defer w.Store.OnReady(wake)()
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { w.clear(ctx) })
	for ctx.Err() == nil {
		if free := w.Concurrency - len(slots); free > 0 {
			if n, err := w.claimAndStart(ctx, free, slots, &wg, wake); err == nil && n > 0 {
				continue
			}
		}
		w.wait(ctx, bell, slots)
	}
	return nil
}

// clear drops what is over at the start and then once an hour, until ctx ends. Several workers may do it at once.
func (w *Worker) clear(ctx context.Context) {
	t := time.NewTicker(clearEvery)
	defer t.Stop()
	for {
		if _, err := w.Store.Reap(ctx, keepWaiting, keepDone); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "old jobs were not cleared away", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce claims and runs at most one batch synchronously and reports how many jobs ran. Tests and CLIs use it.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	w.defaults()
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	n, err := w.claimAndStart(ctx, w.Concurrency, slots, &wg, func() {})
	wg.Wait()
	return n, err
}

// wait sleeps until the bell rings, a job is due while a slot is free, or ctx ends.
func (w *Worker) wait(ctx context.Context, bell <-chan struct{}, slots chan struct{}) {
	t := time.NewTicker(w.Idle)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-bell:
			return
		case <-t.C:
			if len(slots) == cap(slots) {
				continue
			}
			if due, err := w.Store.Due(ctx, w.Kinds); err == nil && due {
				return
			}
		}
	}
}

// claimAndStart claims up to n jobs and starts each in its own goroutine holding a slot. It calls ended after each
// job, once its slot is free. Every claim holds its jobs under a name of its own, so a run that lost its job cannot
// end the next run of it, also when the same worker has both.
func (w *Worker) claimAndStart(ctx context.Context, n int, slots chan struct{}, wg *sync.WaitGroup,
	ended func()) (int, error) {
	asked, holder := time.Now(), w.Name+"/"+textutil.NewID("c")
	got, err := w.Store.Claim(ctx, Claim{Kinds: w.Kinds, Worker: holder, N: n, Cap: w.RunningCap, Lease: w.Lease})
	if err != nil {
		return 0, err
	}
	telemetry.Gauge("argus.worker.batch_size", float64(len(got)), nil)
	for _, j := range got {
		slots <- struct{}{}
		wg.Add(1)
		go func(j Job) {
			defer wg.Done()
			defer ended()
			defer func() { <-slots }()
			w.run(context.WithoutCancel(ctx), j, holder, asked.Add(w.Lease))
		}(j)
	}
	return len(got), nil
}

// run executes one job under a heartbeat, which goes on until the outcome is recorded. The lease of holder ends at
// until.
func (w *Worker) run(ctx context.Context, j Job, holder string, until time.Time) {
	held, lost := context.WithCancel(ctx)
	defer lost()
	beat := make(chan struct{})
	go func() {
		defer close(beat)
		defer lost()
		w.heartbeat(held, j, holder, until)
	}()
	start := time.Now()
	in, end := telemetry.Span(telemetry.Link(scope.With(held, j.Scope), j.Trace), "argus.job", j.Kind,
		map[string]string{"kind": j.Kind})
	res, err := w.call(in, j)
	end(err)
	took := time.Since(start)
	outcome := w.finish(context.WithoutCancel(in), j, holder, res, err)
	lost()
	<-beat
	report(j, outcome, start, took)
	if w.OnFinish != nil {
		w.OnFinish(j, outcome, took)
	}
}

// report measures one run of a job. How long it waited is known of the first run only, since a later one also waited
// for its turn to be tried again.
func report(j Job, outcome string, start time.Time, took time.Duration) {
	kind := map[string]string{"kind": j.Kind}
	telemetry.Count("argus.jobs.finished", 1, map[string]string{"kind": j.Kind, "outcome": outcome})
	telemetry.Histogram("argus.jobs.duration", took.Seconds(), kind)
	if j.Attempts <= 1 {
		telemetry.Histogram("argus.jobs.wait", max(0, start.Sub(j.RunAfter).Seconds()), kind)
	}
}

// call runs the handler, turning a panic into an error.
func (w *Worker) call(ctx context.Context, j Job) (res json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return w.Handler(ctx, j)
}

// heartbeat extends the lease every third of its length. It returns when ctx ends or the lease is lost: another worker
// has the job, or the store could not be reached for so long that another one may take it soon.
func (w *Worker) heartbeat(ctx context.Context, j Job, holder string, until time.Time) {
	spare := w.Lease / 10
	until = until.Add(-spare)
	for time.Now().Before(until) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(w.Lease/3, time.Until(until))):
		}
		asked := time.Now()
		try, stop := context.WithDeadline(ctx, until)
		ok, err := w.Store.Extend(try, j.ID, holder, w.Lease)
		stop()
		if err == nil && !ok {
			return
		}
		if err == nil {
			until = asked.Add(w.Lease - spare)
		}
	}
}

// finish records a job's outcome and names it. A worker whose lease was taken over changes nothing.
func (w *Worker) finish(ctx context.Context, j Job, holder string, res json.RawMessage, err error) string {
	o := Outcome{End: "done", Result: storable(res), RetryIn: w.Backoff(j.Attempts)}
	if err != nil {
		o.End, o.Error = "retry", errorText(err)
		if errors.Is(err, ErrFatal) {
			o.End = "dead"
		}
		slog.WarnContext(ctx, "job failed", "id", j.ID, "kind", j.Kind, "attempt", j.Attempts, "outcome",
			o.End, "err", o.Error)
	}
	next, err := w.record(ctx, j, holder, o)
	if err != nil || next == "" {
		slog.WarnContext(ctx, "job lost before it finished", "id", j.ID, "kind", j.Kind, "err", err)
		return "lost"
	}
	if next == Dead {
		return "dead"
	}
	return o.End
}

// record writes an outcome. While the store cannot be reached it tries again for the length of a lease, since a job
// whose outcome is not recorded runs again.
func (w *Worker) record(ctx context.Context, j Job, holder string, o Outcome) (State, error) {
	ctx, stop := context.WithTimeout(ctx, w.Lease)
	defer stop()
	for {
		next, err := w.Store.Finish(ctx, j.ID, holder, o)
		if err == nil {
			return next, nil
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(w.Lease / 20):
		}
	}
}

// maxError is how many letters of an error are kept with a job.
const maxError = 2000

// errorText is an error as the store can keep it.
func errorText(err error) string {
	msg := []rune(db.CleanText(err.Error()))
	return string(msg[:min(len(msg), maxError)])
}

// storable is a payload or a result without the one character that Postgres refuses in JSON.
func storable(res json.RawMessage) json.RawMessage {
	if !bytes.Contains(res, []byte(`\u0000`)) {
		return res
	}
	b, err := json.Marshal(db.Normalize(res))
	if err != nil {
		return res
	}
	return b
}
