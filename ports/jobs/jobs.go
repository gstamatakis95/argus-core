// Package jobs is the work queue as code outside core uses it: a store with leases, retries,
// dedupe keys and fair claiming across tenants. A producer files a job in a scope. A worker runs the
// handler of its kind. Bytes never sit in a job: it names a blob. Operators' calls (Get, Requeue, Stats) are not
// bound to a scope, so a caller that acts for a tenant must pass the verified tenant.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
)

// Job is one unit of work.
type Job = jobs.Job

// State is where a job is in its life.
type State = jobs.State

// Store is the queue's storage. Implement it, or wrap one, to keep the queue somewhere else.
type Store = jobs.Store

// Claim asks a Store for work.
type Claim = jobs.Claim

// Outcome tells a Store how a run ended.
type Outcome = jobs.Outcome

// Stat is how many jobs are in a state and the age of the oldest.
type Stat = jobs.Stat

// Handler runs one job and may return a result to keep with it. The context carries the job's scope.
type Handler = jobs.Handler

// The states of a job.
const (
	Waiting = jobs.Waiting
	Ready   = jobs.Ready
	Running = jobs.Running
	Done    = jobs.Done
	Dead    = jobs.Dead
)

// States are the states in the order a job passes them.
var States = jobs.States

// ErrNotFound is returned for a job that does not exist or is not the tenant's.
var ErrNotFound = jobs.ErrNotFound

// Fatal marks an error as permanent: the job goes dead instead of being retried.
func Fatal(err error) error {
	return jobs.Fatal(err)
}

// Queue is the work queue over a Store.
type Queue struct {
	st Store
}

// Open opens the queue of the database a URL names (postgres:// or memory://), applying its migrations.
func Open(ctx context.Context, url string) (*Queue, error) {
	st, err := jobs.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	return Of(st), nil
}

// Of is the queue over a store that is open already.
func Of(st Store) *Queue {
	return &Queue{st: st}
}

// Close closes the connections.
func (q *Queue) Close() {
	q.st.Close()
}

// Enqueue files a job in a scope and reports whether it was new: with a dedupe key already used, the job that has
// it is returned instead.
func (q *Queue) Enqueue(ctx context.Context, s scope.Scope, j Job) (Job, bool, error) {
	id, err := q.st.Enqueue(ctx, s, j)
	created := err == nil
	if errors.Is(err, jobs.ErrDuplicate) {
		id, err = q.st.Find(ctx, s, j.Kind, j.DedupeKey)
	}
	if err != nil {
		return Job{}, false, err
	}
	got, err := q.st.Get(ctx, s.Tenant, id)
	return got, created, err
}

// Get reads a job of a tenant, whatever its namespace.
func (q *Queue) Get(ctx context.Context, tenant string, id int64) (Job, error) {
	return q.st.Get(ctx, tenant, id)
}

// SetBlob records where a waiting job's bytes go.
func (q *Queue) SetBlob(ctx context.Context, tenant string, id int64, key string) error {
	return q.st.SetBlob(ctx, tenant, id, key)
}

// MarkReady releases a waiting job of a tenant once its upload is confirmed. Doing it twice is fine.
func (q *Queue) MarkReady(ctx context.Context, tenant string, id int64) (Job, error) {
	if err := q.st.MarkReady(ctx, tenant, id); err != nil {
		return Job{}, err
	}
	return q.st.Get(ctx, tenant, id)
}

// Park gives up on a waiting job whose upload broke its own announcement.
func (q *Queue) Park(ctx context.Context, tenant string, id int64, reason string) error {
	return q.st.Park(ctx, tenant, id, reason)
}

// ParkUnhandled gives up on ready jobs of kinds no worker handles, so that they are seen, and says how many.
func (q *Queue) ParkUnhandled(ctx context.Context, handled []string) (int64, error) {
	return q.st.ParkUnhandled(ctx, handled)
}

// Requeue sends dead jobs back with fresh attempts: those ids, that kind, or all of them when neither is given.
func (q *Queue) Requeue(ctx context.Context, ids []int64, kind string) (int64, error) {
	return q.st.Requeue(ctx, ids, kind)
}

// Stats counts the jobs per state. Every state is present.
func (q *Queue) Stats(ctx context.Context) (map[State]Stat, error) {
	out, err := q.st.Stats(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range States {
		if _, ok := out[s]; !ok {
			out[s] = Stat{}
		}
	}
	return out, nil
}

// Reap returns expired leases to the queue, gives up on uploads that never completed within waitingTTL and deletes
// done jobs older than keepDone. It says how many jobs it touched.
func (q *Queue) Reap(ctx context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	return q.st.Reap(ctx, waitingTTL, keepDone)
}

// Worker says which jobs a process runs and how. Zero values take the queue's defaults.
type Worker struct {
	Handlers    map[string]Handler
	Concurrency int
	TenantCap   int
	Lease       time.Duration
	OnFinish    func(j Job, outcome string, took time.Duration)
}

// kit builds the queue's own worker.
func (q *Queue) kit(w Worker) *jobs.Worker {
	kinds := make([]string, 0, len(w.Handlers))
	for k := range w.Handlers {
		kinds = append(kinds, k)
	}
	run := func(ctx context.Context, j Job) (json.RawMessage, error) { return w.Handlers[j.Kind](ctx, j) }
	return &jobs.Worker{Store: q.st, Kinds: kinds, Concurrency: w.Concurrency, RunningCap: w.TenantCap, Lease: w.Lease,
		OnFinish: w.OnFinish, Handler: run}
}

// Run works the queue until ctx ends, then waits for running jobs to finish.
func (q *Queue) Run(ctx context.Context, w Worker) error {
	return q.kit(w).Run(ctx)
}

// RunOnce claims and runs at most one batch and says how many jobs ran.
func (q *Queue) RunOnce(ctx context.Context, w Worker) (int, error) {
	return q.kit(w).RunOnce(ctx)
}

// Adapters links every database, queue and access store adapter core ships into a program. The URL then decides
// which one runs: postgres:// needs a server, memory:// needs nothing. A new adapter is one more import here.
