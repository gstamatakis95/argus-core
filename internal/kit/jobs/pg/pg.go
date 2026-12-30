// Package pg keeps the work queue in one Postgres table, in a schema of its own (argus_ops). Jobs are taken with FOR
// UPDATE SKIP LOCKED inside the claim_jobs function. Workers of other processes find new work with Due, one read of
// an index, and those of the same process are woken at once.
package pg

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the queue's SQL migrations, applied in the argus_ops schema.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Store is the queue over a Postgres schema.
type Store struct {
	jobs.Bell
	db *pg.DB
}

var _ jobs.Store = (*Store)(nil)

// init answers the two Postgres URL schemes.
func init() {
	jobs.Register("postgres", open)
	jobs.Register("postgresql", open)
}

// open connects to the queue's schema and applies its migrations.
func open(ctx context.Context, url string) (jobs.Store, error) {
	d, err := pg.Open(ctx, url, jobs.Schema)
	if err != nil {
		return nil, err
	}
	if err := d.Migrate(ctx, Migrations()); err != nil {
		d.Close()
		return nil, err
	}
	return Of(d), nil
}

// Of is the queue in a schema that is open and migrated.
func Of(d *pg.DB) *Store {
	return &Store{db: d}
}

// Close closes the connections.
func (q *Store) Close() {
	q.db.Close()
}

// Enqueue adds a job.
func (q *Store) Enqueue(ctx context.Context, s scope.Scope, j jobs.Job) (int64, error) {
	j.Fill(ctx)
	var id int64
	err := q.db.Raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO jobs (tenant, namespace, kind, state, payload, blob_key, dedupe_key,
		  priority, max_attempts, run_after, trace)
		  VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,NULLIF($11,''))
		  ON CONFLICT DO NOTHING RETURNING id`, s.Tenant, s.Namespace, j.Kind, string(j.State), []byte(j.Payload),
			j.BlobKey, j.DedupeKey, j.Priority, j.MaxAttempts, j.RunAfter, j.Trace).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, jobs.ErrDuplicate
	}
	if err == nil && j.State == jobs.Ready {
		q.Ring()
	}
	return id, err
}

// Find returns the job of a kind that has a dedupe key.
func (q *Store) Find(ctx context.Context, s scope.Scope, kind, dedupe string) (int64, error) {
	var id int64
	err := q.db.Pool.QueryRow(ctx, `SELECT id FROM jobs WHERE tenant = $1 AND namespace = $2 AND kind = $3
		AND dedupe_key = $4`, s.Tenant, s.Namespace, kind, dedupe).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, jobs.ErrNotFound
	}
	return id, err
}

// Get reads a job of a tenant, whatever its namespace.
func (q *Store) Get(ctx context.Context, tenant string, id int64) (jobs.Job, error) {
	got, err := q.query(ctx, "SELECT "+columns+" FROM jobs WHERE id = $1 AND tenant = $2", id, tenant)
	if err != nil {
		return jobs.Job{}, err
	}
	if len(got) == 0 {
		return jobs.Job{}, jobs.ErrNotFound
	}
	return got[0], nil
}

// exec runs one state change and says how many jobs it changed.
func (q *Store) exec(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := q.db.Pool.Exec(ctx, sql, args...)
	return tag.RowsAffected(), err
}

// SetBlob records where a waiting job's bytes go.
func (q *Store) SetBlob(ctx context.Context, tenant string, id int64, key string) error {
	_, err := q.exec(ctx, `UPDATE jobs SET blob_key = $3, updated_at = now()
		WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant, key)
	return err
}

// MarkReady releases a waiting job.
func (q *Store) MarkReady(ctx context.Context, tenant string, id int64) error {
	defer q.Ring()
	_, err := q.exec(ctx, `UPDATE jobs SET state = 'ready', run_after = now(), updated_at = now()
		WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant)
	return err
}

// Park gives up on a waiting job.
func (q *Store) Park(ctx context.Context, tenant string, id int64, reason string) error {
	_, err := q.exec(ctx, `UPDATE jobs SET state = 'dead', last_error = left($3, 2000), finished_at = now(),
		updated_at = now() WHERE id = $1 AND tenant = $2 AND state = 'waiting'`, id, tenant, reason)
	return err
}

// ParkUnhandled gives up on ready jobs of kinds nobody handles.
func (q *Store) ParkUnhandled(ctx context.Context, handled []string) (int64, error) {
	return q.exec(ctx, `UPDATE jobs SET state = 'dead', last_error = 'no handler for kind ' || kind,
		finished_at = now(), updated_at = now() WHERE state = 'ready' AND NOT kind = ANY ($1)`,
		append([]string{}, handled...))
}

// Drop deletes the jobs of a tenant and counts those that run.
func (q *Store) Drop(ctx context.Context, tenant string, except int64) (int, error) {
	_, err := q.exec(ctx, `DELETE FROM jobs WHERE tenant = $1 AND id <> $2 AND state <> 'running'`, tenant, except)
	if err != nil {
		return 0, err
	}
	var running int
	err = q.db.Pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE tenant = $1 AND id <> $2 AND state = 'running'`,
		tenant, except).Scan(&running)
	return running, err
}

// Requeue gives dead jobs fresh attempts.
func (q *Store) Requeue(ctx context.Context, ids []int64, kind string) (int64, error) {
	defer q.Ring()
	return q.exec(ctx, `UPDATE jobs SET state = 'ready', attempts = 0, run_after = now(),
		finished_at = NULL, updated_at = now() WHERE state = 'dead' AND (cardinality($1::bigint[]) = 0
		OR id = ANY ($1)) AND ($2 = '' OR kind = $2)`, append([]int64{}, ids...), kind)
}

// Stats counts the jobs per state.
func (q *Store) Stats(ctx context.Context) (map[jobs.State]jobs.Stat, error) {
	rows, err := q.db.Pool.Query(ctx, `SELECT state, count(*), greatest(0, extract(epoch FROM now() -
		min(CASE WHEN state = 'ready' THEN run_after ELSE created_at END)))::float8 FROM jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[jobs.State]jobs.Stat{}
	for rows.Next() {
		var s string
		var st jobs.Stat
		if err := rows.Scan(&s, &st.Depth, &st.OldestAgeSeconds); err != nil {
			return nil, err
		}
		out[jobs.State(s)] = st
	}
	return out, rows.Err()
}

// Reap returns expired leases, kills stale waiting jobs and deletes old done ones.
func (q *Store) Reap(ctx context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	var n int
	err := q.db.Pool.QueryRow(ctx, "SELECT reap_jobs($1, $2)", waitingTTL, keepDone).Scan(&n)
	return n, err
}

// Due reads the first entry of the index of ready jobs, and the few running ones for an expired lease.
func (q *Store) Due(ctx context.Context, kinds []string) (bool, error) {
	var due bool
	err := q.db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE state = 'ready' AND kind = ANY ($1)
		AND run_after <= now()) OR EXISTS (SELECT 1 FROM jobs WHERE state = 'running' AND kind = ANY ($1)
		AND lease_until < now())`, kinds).Scan(&due)
	return due, err
}

// Claim takes work.
func (q *Store) Claim(ctx context.Context, c jobs.Claim) ([]jobs.Job, error) {
	return q.query(ctx, "SELECT "+columns+" FROM claim_jobs($1, $2, $3, $4, $5)", c.Kinds, c.Worker, max(c.N, 0), c.Cap,
		c.Lease)
}

// Extend renews a lease.
func (q *Store) Extend(ctx context.Context, id int64, worker string, lease time.Duration) (bool, error) {
	var ok *bool
	err := q.db.Pool.QueryRow(ctx, "SELECT extend_lease($1, $2, $3)", id, worker, lease).Scan(&ok)
	return ok != nil && *ok, err
}

// Finish records an outcome.
func (q *Store) Finish(ctx context.Context, id int64, worker string, o jobs.Outcome) (jobs.State, error) {
	var next *string
	var result any
	if len(o.Result) > 0 {
		result = []byte(o.Result)
	}
	err := q.db.Pool.QueryRow(ctx, "SELECT finish_job($1, $2, $3, NULLIF($4, ''), $5, $6)", id, worker, o.End,
		o.Error, result, o.RetryIn).Scan(&next)
	return jobs.State(basic.Deref(next)), err
}

// row is one jobs row as Postgres returns it.
type row struct {
	ID          int64      `db:"id"`
	Tenant      string     `db:"tenant"`
	Namespace   string     `db:"namespace"`
	Kind        string     `db:"kind"`
	State       string     `db:"state"`
	Payload     []byte     `db:"payload"`
	BlobKey     *string    `db:"blob_key"`
	DedupeKey   *string    `db:"dedupe_key"`
	Priority    int        `db:"priority"`
	Attempts    int        `db:"attempts"`
	MaxAttempts int        `db:"max_attempts"`
	RunAfter    time.Time  `db:"run_after"`
	LeasedBy    *string    `db:"leased_by"`
	LeaseUntil  *time.Time `db:"lease_until"`
	LastError   *string    `db:"last_error"`
	Result      []byte     `db:"result"`
	CreatedAt   time.Time  `db:"created_at"`
	UpdatedAt   time.Time  `db:"updated_at"`
	FinishedAt  *time.Time `db:"finished_at"`
	Trace       *string    `db:"trace"`
}

// columns are the fields of row by name, so that a job can still be read after a later version added a column.
const columns = "id, tenant, namespace, kind, state, payload, blob_key, dedupe_key, priority, attempts, " +
	"max_attempts, run_after, leased_by, lease_until, last_error, result, created_at, updated_at, finished_at, trace"

// query reads jobs.
func (q *Store) query(ctx context.Context, sql string, args ...any) ([]jobs.Job, error) {
	rows, err := q.db.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[row])
	if err != nil {
		return nil, err
	}
	out := make([]jobs.Job, 0, len(got))
	for _, r := range got {
		out = append(out, jobs.Job{ID: r.ID, Scope: scope.Scope{Tenant: r.Tenant, Namespace: r.Namespace},
			Kind: r.Kind, State: jobs.State(r.State), Payload: json.RawMessage(r.Payload),
			BlobKey:   basic.Deref(r.BlobKey),
			DedupeKey: basic.Deref(r.DedupeKey), Priority: r.Priority, Attempts: r.Attempts, MaxAttempts: r.MaxAttempts,
			RunAfter: r.RunAfter, LastError: basic.Deref(r.LastError), Result: json.RawMessage(r.Result),
			CreatedAt: r.CreatedAt, FinishedAt: basic.Deref(r.FinishedAt),
			Trace: basic.Deref(r.Trace)})
	}
	return out, nil
}
