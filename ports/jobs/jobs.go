// Package jobs is the work queue as code outside core uses it: one Postgres table (schema argus_ops) with leases,
// retries, dedupe keys and fair claiming across tenants. A producer files a job in a scope; a worker runs the
// handler of its kind. Bytes never sit in a job: it names a blob. Operators' calls (Get, Requeue, Stats) are not
// bound to a scope, so a caller that acts for a tenant must pass the verified tenant.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Job is one unit of work.
type Job = jobs.Job

// State is where a job is in its life.
type State = jobs.State

// Handler runs one job and may return a result to keep with it; the context carries the job's scope.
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
var States = []State{Waiting, Ready, Running, Done, Dead}

// ErrNotFound is returned for a job that does not exist or is not the tenant's.
var ErrNotFound = errors.New("no such job")

// Fatal marks an error as permanent: the job goes dead instead of being retried.
func Fatal(err error) error {
	return jobs.Fatal(err)
}

// Queue is the jobs table.
type Queue struct {
	db *db.DB
}

// Open connects to the queue in a Postgres database and applies its migrations.
func Open(ctx context.Context, url string) (*Queue, error) {
	d, err := jobs.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	return &Queue{db: d}, nil
}

// Of wraps the queue core has open already.
func Of(d *db.DB) *Queue {
	return &Queue{db: d}
}

// Close closes the connections.
func (q *Queue) Close() {
	q.db.Close()
}

// Enqueue files a job in a scope and reports whether it was new: with a dedupe key already used, the job that has
// it is returned instead.
func (q *Queue) Enqueue(ctx context.Context, s scope.Scope, j Job) (Job, bool, error) {
	id, err := jobs.Enqueue(ctx, q.db, s, j)
	if errors.Is(err, jobs.ErrDuplicate) {
		old, err := q.one(ctx, `SELECT id FROM jobs WHERE tenant = $1 AND namespace = $2 AND kind = $3
			AND dedupe_key = $4`, s.Tenant, s.Namespace, j.Kind, j.DedupeKey)
		if err != nil {
			return Job{}, false, err
		}
		got, err := jobs.Get(ctx, q.db, s, old)
		return got, false, err
	}
	if err != nil {
		return Job{}, false, err
	}
	got, err := jobs.Get(ctx, q.db, s, id)
	return got, true, err
}

// one reads a single id.
func (q *Queue) one(ctx context.Context, sql string, args ...any) (int64, error) {
	var id int64
	err := q.db.Pool.QueryRow(ctx, sql, args...).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// Get reads a job of a tenant, whatever its namespace.
func (q *Queue) Get(ctx context.Context, tenant string, id int64) (Job, error) {
	var ns string
	err := q.db.Pool.QueryRow(ctx, "SELECT namespace FROM jobs WHERE id = $1 AND tenant = $2", id, tenant).Scan(&ns)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return jobs.Get(ctx, q.db, scope.Scope{Tenant: tenant, Namespace: ns}, id)
}

// SetBlob records where a waiting job's bytes go.
func (q *Queue) SetBlob(ctx context.Context, tenant string, id int64, key string) error {
	_, err := q.db.Pool.Exec(ctx, `UPDATE jobs SET blob_key = $3, updated_at = now()
		WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant, key)
	return err
}

// MarkReady releases a waiting job of a tenant once its upload is confirmed; doing it twice is fine.
func (q *Queue) MarkReady(ctx context.Context, tenant string, id int64) (Job, error) {
	if _, err := q.db.Pool.Exec(ctx, `UPDATE jobs SET state = 'ready', run_after = now(), updated_at = now()
		WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant); err != nil {
		return Job{}, err
	}
	return q.Get(ctx, tenant, id)
}

// Park gives up on a waiting job whose upload broke its own announcement.
func (q *Queue) Park(ctx context.Context, tenant string, id int64, reason string) error {
	_, err := q.db.Pool.Exec(ctx, `UPDATE jobs SET state = 'dead', last_error = left($3, 2000), finished_at = now(),
		updated_at = now() WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant, reason)
	return err
}

// ParkUnhandled gives up on ready jobs of kinds no worker handles, so that they are seen, and says how many.
func (q *Queue) ParkUnhandled(ctx context.Context, handled []string) (int64, error) {
	tag, err := q.db.Pool.Exec(ctx, `UPDATE jobs SET state = 'dead', last_error = 'no handler for kind ' || kind,
		finished_at = now(), updated_at = now() WHERE state = 'ready' AND NOT kind = ANY ($1)`, handled)
	return tag.RowsAffected(), err
}

// Requeue sends dead jobs back with fresh attempts: those ids, that kind, or all of them when neither is given.
func (q *Queue) Requeue(ctx context.Context, ids []int64, kind string) (int64, error) {
	tag, err := q.db.Pool.Exec(ctx, `UPDATE jobs SET state = 'ready', attempts = 0, run_after = now(),
		finished_at = NULL, updated_at = now() WHERE state = 'dead' AND (cardinality($1::bigint[]) = 0
		OR id = ANY ($1)) AND ($2 = '' OR kind = $2)`, append([]int64{}, ids...), kind)
	return tag.RowsAffected(), err
}

// Stat is how many jobs are in a state and the age of the oldest (of a ready job: since it could be claimed).
type Stat struct {
	Depth            int64   `json:"depth"`
	OldestAgeSeconds float64 `json:"oldest_age_seconds"`
}

// Stats counts the jobs per state; every state is present.
func (q *Queue) Stats(ctx context.Context) (map[State]Stat, error) {
	out := map[State]Stat{}
	for _, s := range States {
		out[s] = Stat{}
	}
	rows, err := q.db.Pool.Query(ctx, `SELECT state, count(*), greatest(0, extract(epoch FROM now() -
		min(CASE WHEN state = 'ready' THEN run_after ELSE created_at END)))::float8 FROM jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		var st Stat
		if err := rows.Scan(&s, &st.Depth, &st.OldestAgeSeconds); err != nil {
			return nil, err
		}
		out[State(s)] = st
	}
	return out, rows.Err()
}

// Reap returns expired leases to the queue, gives up on uploads that never completed within waitingTTL and deletes
// done jobs older than keepDone; it says how many jobs it touched.
func (q *Queue) Reap(ctx context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	return jobs.Reap(ctx, q.db, waitingTTL, keepDone)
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
	return &jobs.Worker{DB: q.db, Kinds: kinds, Concurrency: w.Concurrency, RunningCap: w.TenantCap, Lease: w.Lease,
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
