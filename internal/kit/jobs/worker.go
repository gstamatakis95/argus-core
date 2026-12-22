// The worker side of the queue: claim a fair batch, run each job under a lease that a heartbeat keeps alive, and
// record the outcome. Workers wake on LISTEN/NOTIFY and also poll, so a lost notification only costs one interval.

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// Handler runs one job and may return a result to keep with it. A nil error marks it done, a Fatal error kills it
// at once, and any other error retries it with backoff until its attempts run out. The context carries the job's
// scope and ends when the lease is lost.
type Handler func(ctx context.Context, j Job) (json.RawMessage, error)

// ErrFatal wraps an error that retrying cannot fix.
var ErrFatal = errors.New("fatal")

// Fatal marks err as permanent: the job goes dead instead of being retried.
func Fatal(err error) error {
	return fmt.Errorf("%w: %w", ErrFatal, err)
}

// Worker takes jobs of some kinds from the queue. OnFinish, when set, is told how each run ended: done, retry, dead,
// or lost when another worker had taken the job over.
type Worker struct {
	DB          *db.DB
	Kinds       []string
	Handler     Handler
	Concurrency int
	RunningCap  int
	Lease       time.Duration
	Poll        time.Duration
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
	if w.Poll <= 0 {
		w.Poll = 2 * time.Second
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

// Reap returns expired leases to the queue (or kills jobs out of attempts), kills waiting jobs whose upload never
// completed within waitingTTL, and deletes done jobs older than keepDone. It reports how many jobs it touched.
func Reap(ctx context.Context, d *db.DB, waitingTTL, keepDone time.Duration) (int, error) {
	var n int
	err := d.Pool.QueryRow(ctx, "SELECT reap_jobs($1, $2)", waitingTTL, keepDone).Scan(&n)
	return n, err
}

// Run works the queue until ctx ends, then waits for running jobs to finish.
func (w *Worker) Run(ctx context.Context) error {
	w.defaults()
	wake := make(chan struct{}, 1)
	go w.listen(ctx, wake)
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		free := w.Concurrency - len(slots)
		n := 0
		if free > 0 {
			var err error
			if n, err = w.claimAndStart(ctx, free, slots, &wg); err != nil && ctx.Err() == nil {
				n = 0
			}
		}
		if n == free && n > 0 {
			continue
		}
		w.wait(ctx, wake)
	}
	return nil
}

// RunOnce claims and runs at most one batch synchronously and reports how many jobs ran; tests and CLIs use it.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	w.defaults()
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	n, err := w.claimAndStart(ctx, w.Concurrency, slots, &wg)
	wg.Wait()
	return n, err
}

// wait sleeps until a notification, the poll interval or the end of ctx.
func (w *Worker) wait(ctx context.Context, wake <-chan struct{}) {
	t := time.NewTimer(w.Poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-wake:
	case <-t.C:
	}
}

// listen forwards notifications for the worker's kinds to wake, reconnecting after errors.
func (w *Worker) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		if err := w.listenOnce(ctx, wake); err != nil && ctx.Err() == nil {
			time.Sleep(w.Poll)
		}
	}
}

// listenOnce holds one connection in LISTEN until it fails or ctx ends. It wakes the worker once as soon as it listens,
// because a job that came between the worker's last claim and the LISTEN sent its notification to nobody.
func (w *Worker) listenOnce(ctx context.Context, wake chan<- struct{}) error {
	conn, err := w.DB.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	for ours := true; ; {
		if ours {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		ours = n.Payload == "" || slices.Contains(w.Kinds, n.Payload)
	}
}

// claimAndStart claims up to n jobs and starts each in its own goroutine holding a slot.
func (w *Worker) claimAndStart(ctx context.Context, n int, slots chan struct{}, wg *sync.WaitGroup) (int, error) {
	rows, err := w.DB.Pool.Query(ctx, "SELECT * FROM claim_jobs($1, $2, $3, $4, $5)",
		w.Kinds, w.Name, n, w.RunningCap, w.Lease)
	if err != nil {
		return 0, err
	}
	got, err := scan(rows)
	if err != nil {
		return 0, err
	}
	telemetry.Gauge("argus.worker.batch_size", float64(len(got)), nil)
	for _, j := range got {
		slots <- struct{}{}
		wg.Add(1)
		go func(j Job) {
			defer wg.Done()
			defer func() { <-slots }()
			w.run(context.WithoutCancel(ctx), j)
		}(j)
	}
	return len(got), nil
}

// run executes one job under a heartbeat and records its outcome.
func (w *Worker) run(ctx context.Context, j Job) {
	jctx, cancel := context.WithCancel(scope.With(ctx, j.Scope))
	defer cancel()
	beat := make(chan struct{})
	go w.heartbeat(jctx, j, cancel, beat)
	start := time.Now()
	res, err := w.call(jctx, j)
	took := time.Since(start)
	cancel()
	<-beat
	outcome := w.finish(ctx, j, res, err)
	if w.OnFinish != nil {
		w.OnFinish(j, outcome, took)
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

// heartbeat extends the lease every third of its length and cancels the job when the lease is lost.
func (w *Worker) heartbeat(ctx context.Context, j Job, lost context.CancelFunc, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(w.Lease / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var ok *bool
			err := w.DB.Pool.QueryRow(ctx, "SELECT extend_lease($1, $2, $3)", j.ID, w.Name, w.Lease).Scan(&ok)
			if err == nil && (ok == nil || !*ok) {
				lost()
				return
			}
		}
	}
}

// finish records a job's outcome and names it; a worker whose lease was taken over changes nothing.
func (w *Worker) finish(ctx context.Context, j Job, res json.RawMessage, err error) string {
	outcome, msg := "done", ""
	switch {
	case err == nil:
	case errors.Is(err, ErrFatal):
		outcome, msg = "dead", err.Error()
	default:
		outcome, msg = "retry", err.Error()
	}
	if outcome != "done" {
		slog.Warn("job failed", "id", j.ID, "kind", j.Kind, "attempt", j.Attempts, "outcome", outcome, "err", msg)
	}
	var next *string
	var result any
	if len(res) > 0 {
		result = []byte(res)
	}
	if err := w.DB.Pool.QueryRow(ctx, "SELECT finish_job($1, $2, $3, NULLIF($4, ''), $5, $6)", j.ID, w.Name, outcome,
		msg, result, w.Backoff(j.Attempts)).Scan(&next); err != nil || next == nil {
		slog.Warn("job lost before it finished", "id", j.ID, "kind", j.Kind, "err", err)
		return "lost"
	}
	if State(*next) == Dead {
		return "dead"
	}
	return outcome
}
