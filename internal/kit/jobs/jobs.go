// Package jobs is the work queue. Store is the queue itself, behind an interface: jobs/pg keeps it in one Postgres
// table, jobs/mem in memory, and the URL picks between them. Worker runs jobs from any Store under a lease kept
// alive by a heartbeat, with retries, a dead state for jobs out of attempts, and fair claiming across tenants.
// Payloads stay small: bytes live in blob storage and a job names their key.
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
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Schema is the database schema that holds the queue.
const Schema = "argus_ops"

// State is where a job is in its life.
type State string

const (
	// Waiting jobs wait for their blob to be uploaded, MarkReady releases them.
	Waiting State = "waiting"
	// Ready jobs wait for a worker once run_after has passed.
	Ready State = "ready"
	// Running jobs belong to one worker until the lease ends.
	Running State = "running"
	// Done jobs finished.
	Done State = "done"
	// Dead jobs failed their last attempt, or a handler gave up on them, and wait for a person.
	Dead State = "dead"
)

// States are the states in the order a job passes them.
var States = []State{Waiting, Ready, Running, Done, Dead}

// Job is one unit of work.
type Job struct {
	ID          int64
	Scope       scope.Scope
	Kind        string
	State       State
	Payload     json.RawMessage
	BlobKey     string
	DedupeKey   string
	Priority    int
	Attempts    int
	MaxAttempts int
	RunAfter    time.Time
	LastError   string
	Result      json.RawMessage
	CreatedAt   time.Time
	FinishedAt  time.Time
	Trace       string // the span it was asked for in (telemetry.Mark), after later when it was planned ahead
}

// Fill sets what a new job leaves open: an empty payload, five attempts, ready to run now. It takes out of the payload
// what Postgres cannot hold, and notes the span of the context.
func (j *Job) Fill(ctx context.Context) {
	j.Payload = storable(j.Payload)
	if len(j.Payload) == 0 {
		j.Payload = json.RawMessage("{}")
	}
	if j.MaxAttempts <= 0 {
		j.MaxAttempts = 5
	}
	if j.RunAfter.IsZero() {
		j.RunAfter = time.Now()
	}
	if j.State == "" {
		j.State = Ready
	}
	if j.Trace = telemetry.Mark(ctx); j.Trace != "" && (time.Until(j.RunAfter) > soon || ctx.Value(apart{}) != nil) {
		j.Trace = later + j.Trace
	}
}

// apart marks a context whose jobs get traces of their own.
type apart struct{}

// Apart is a context for a caller that asks for many jobs at once: each gets a trace of its own that points to the one
// of the caller. Any other job that starts soon goes on in the trace of whoever asked for it.
func Apart(ctx context.Context) context.Context { return context.WithValue(ctx, apart{}, true) }

// later stands in front of the trace of a job that only points to it, since it was planned for more than soon after it
// was asked for, or is one of many.
const (
	later = "later "
	soon  = time.Minute
)

// traced has a job report into the trace it belongs to.
func (j *Job) traced(ctx context.Context) context.Context {
	if mark, ok := strings.CutPrefix(j.Trace, later); ok {
		return telemetry.Link(ctx, mark)
	}
	return telemetry.Continue(ctx, j.Trace)
}

// Stat is how many jobs are in a state and the age of the oldest (of a ready job: since it could be claimed).
type Stat struct {
	Depth            int64   `json:"depth"`
	OldestAgeSeconds float64 `json:"oldest_age_seconds"`
}

// Claim asks for work: up to N ready jobs of some kinds, at most one per tenant and never more than Cap running per
// tenant, held by Worker for Lease. Extend and Finish know the holder by that name only, so every claim needs a name
// of its own, also when one process makes them all.
type Claim struct {
	Kinds  []string
	Worker string
	N      int
	Cap    int
	Lease  time.Duration
}

// Outcome is how a run ended: done, dead (give up now) or retry (after RetryIn, while attempts are left).
type Outcome struct {
	End     string
	Error   string
	Result  json.RawMessage
	RetryIn time.Duration
}

var (
	// ErrDuplicate is returned by Enqueue when the scope already has a job of that kind with that dedupe key.
	ErrDuplicate = errors.New("job already queued")
	// ErrNotFound is returned for a job that does not exist or is not the tenant's.
	ErrNotFound = errors.New("no such job")
)

// Store is the queue. Every method is safe for concurrent use, also by several processes when the adapter's storage
// is shared. Package jobstest holds the contract an adapter must meet.
type Store interface {
	// Enqueue adds a job in a scope, or returns ErrDuplicate.
	Enqueue(ctx context.Context, s scope.Scope, j Job) (int64, error)
	// Find returns the job of a kind that has a dedupe key.
	Find(ctx context.Context, s scope.Scope, kind, dedupe string) (int64, error)
	// Get reads a job of a tenant, whatever its namespace.
	Get(ctx context.Context, tenant string, id int64) (Job, error)
	// SetBlob records where a waiting job's bytes go.
	SetBlob(ctx context.Context, tenant string, id int64, key string) error
	// MarkReady releases a waiting job. A job in another state stays as it is.
	MarkReady(ctx context.Context, tenant string, id int64) error
	// Park gives up on a waiting job.
	Park(ctx context.Context, tenant string, id int64, reason string) error
	// ParkUnhandled gives up on ready jobs of kinds not in handled and says how many.
	ParkUnhandled(ctx context.Context, handled []string) (int64, error)
	// Drop deletes the jobs of a tenant in every namespace, except one job and those that are running, and says how
	// many others run. A tenant that is erased has nothing left to do.
	Drop(ctx context.Context, tenant string, except int64) (running int, err error)
	// Clear deletes every job of one namespace and says how many of them ran. Whoever runs one of those learns of it
	// when it renews its lease, and stops.
	Clear(ctx context.Context, s scope.Scope) (running int, err error)
	// Requeue gives dead jobs fresh attempts: those ids, that kind, or all of them when neither is given.
	Requeue(ctx context.Context, ids []int64, kind string) (int64, error)
	// Stats counts the jobs per state. A state without jobs may be missing.
	Stats(ctx context.Context) (map[State]Stat, error)
	// Reap returns expired leases to the queue (or kills jobs out of attempts), kills waiting jobs older than
	// waitingTTL and deletes jobs done longer ago than keepDone. It says how many jobs it touched.
	Reap(ctx context.Context, waitingTTL, keepDone time.Duration) (int, error)
	// Due says whether Claim could find work of those kinds now: a ready job, or an expired lease. Idle workers call
	// it all the time, so it must be a cheap read that takes no lock.
	Due(ctx context.Context, kinds []string) (bool, error)
	// Claim takes work, after returning the expired leases of those kinds to the queue.
	Claim(ctx context.Context, c Claim) ([]Job, error)
	// Extend renews a lease and reports false when the claim of that name no longer holds the job.
	Extend(ctx context.Context, id int64, worker string, lease time.Duration) (bool, error)
	// Finish records an outcome and returns the job's new state, empty when the claim of that name no longer
	// holds the job. The check and the change are one step.
	Finish(ctx context.Context, id int64, worker string, o Outcome) (State, error)
	// OnReady calls wake whenever this process makes jobs ready through this store, until stop is called. It saves the
	// wait for Due and is no promise: work that another process queued shows up in Due only. Embed a Bell to get it.
	OnReady(wake func()) (stop func())
	// Close releases the connections.
	Close()
}

// Once adds a job, unless the scope has one of that kind with that dedupe key already.
func Once(ctx context.Context, q Store, s scope.Scope, j Job) error {
	if _, err := q.Enqueue(ctx, s, j); err != nil && !errors.Is(err, ErrDuplicate) {
		return err
	}
	return nil
}

// Opener opens the queue of the database a URL names, creating what it needs there.
type Opener func(ctx context.Context, url string) (Store, error)

var (
	openersMu sync.RWMutex
	openers   = map[string]Opener{}
)

// Register makes an adapter answer a URL scheme. Adapters call it when they are imported.
func Register(scheme string, o Opener) {
	openersMu.Lock()
	defer openersMu.Unlock()
	openers[scheme] = o
}

// Open opens the queue with the adapter the URL's scheme names.
func Open(ctx context.Context, url string) (Store, error) {
	if url == "" {
		return nil, db.ErrNoURL
	}
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	o := openers[scheme]
	openersMu.RUnlock()
	if o == nil {
		return nil, fmt.Errorf("no queue adapter for %s://", scheme)
	}
	return o(ctx, url)
}

// The bell of a store: it wakes the workers of the same process when one of its callers makes a job ready.

// Bell calls the functions registered with OnReady each time it rings. The zero value is ready to use.
type Bell struct {
	mu    sync.Mutex
	next  int
	wakes map[int]func()
}

// OnReady registers wake, which must not block, until stop is called.
func (b *Bell) OnReady(wake func()) (stop func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wakes == nil {
		b.wakes = map[int]func(){}
	}
	id := b.next
	b.next++
	b.wakes[id] = wake
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.wakes, id)
	}
}

// Ring wakes everyone registered.
func (b *Bell) Ring() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, wake := range b.wakes {
		wake()
	}
}

// The worker side of the queue: claim a fair batch, run each job under a lease that a heartbeat keeps alive, and
// record the outcome. A worker looks again at once after it took or finished a job and when its own process queues
// one. Otherwise it is idle and asks the store once per interval whether anything is due, which is one cheap read. Once
// an hour it clears away what is over.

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
	in, end := telemetry.Span(j.traced(scope.With(held, j.Scope)), "argus.job", j.Kind,
		map[string]string{"kind": j.Kind})
	res, err := w.call(in, j)
	end(err)
	took := time.Since(start)
	outcome := w.finish(context.WithoutCancel(in), j, holder, res, err)
	lost()
	<-beat
	report(in, j, outcome, start, took)
	if w.OnFinish != nil {
		w.OnFinish(j, outcome, took)
	}
}

// report measures one run of a job. How long it waited is known of the first run only, since a later one also waited
// for its turn to be tried again.
func report(ctx context.Context, j Job, outcome string, start time.Time, took time.Duration) {
	kind := map[string]string{"kind": j.Kind}
	telemetry.Count("argus.jobs.finished", 1, map[string]string{"kind": j.Kind, "outcome": outcome})
	telemetry.Histogram(ctx, "argus.jobs.duration", took.Seconds(), kind)
	if j.Attempts <= 1 {
		telemetry.Histogram(ctx, "argus.jobs.wait", max(0, start.Sub(j.RunAfter).Seconds()), kind)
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
