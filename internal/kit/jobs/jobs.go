// Package jobs is the work queue: one Postgres table in its own schema (argus_ops), taken with FOR UPDATE SKIP
// LOCKED, with leases kept alive by a heartbeat, retries with backoff, a dead state for jobs out of attempts, and
// fair claiming across tenants. The table is the one argus-platform's contracts/jobs.sql describes. Payloads stay
// small; bytes live in blob storage and a job names their key.
package jobs

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Schema is the Postgres schema that holds the queue.
const Schema = "argus_ops"

// Channel is the LISTEN/NOTIFY channel; the payload is the kind of the job that became ready.
const Channel = "argus_jobs"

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

// Open connects to the queue's schema and applies its migrations.
func Open(ctx context.Context, url string) (*db.DB, error) {
	d, err := db.Open(ctx, url, Schema)
	if err != nil {
		return nil, err
	}
	if err := d.Migrate(ctx, Migrations()); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// State is where a job is in its life.
type State string

const (
	// Waiting jobs wait for their blob to be uploaded; MarkReady releases them.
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
}

// ErrDuplicate is returned by Enqueue when a job with the same kind and dedupe key already exists in the scope.
var ErrDuplicate = errors.New("job already queued")

// Enqueue adds a job in the scope; a job in state Waiting stays put until MarkReady. Workers are woken when it
// commits ready.
func Enqueue(ctx context.Context, d *db.DB, s scope.Scope, j Job) (int64, error) {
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
	var id int64
	err := d.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO jobs (tenant, namespace, kind, state, payload, blob_key, dedupe_key,
		  priority, max_attempts, run_after) VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10)
		  ON CONFLICT DO NOTHING RETURNING id`, s.Tenant, s.Namespace, j.Kind, string(j.State), []byte(j.Payload),
			j.BlobKey, j.DedupeKey, j.Priority, j.MaxAttempts, j.RunAfter).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDuplicate
		}
		return err
	})
	return id, err
}

// MarkReady releases a waiting job, for example once its upload is confirmed.
func MarkReady(ctx context.Context, d *db.DB, s scope.Scope, id int64) error {
	return update(ctx, d, s, `UPDATE jobs SET state = 'ready', run_after = now(), updated_at = now()
	  WHERE id = $1 AND state = 'waiting'`, id)
}

// Requeue sends a dead job back to the queue with a fresh set of attempts.
func Requeue(ctx context.Context, d *db.DB, s scope.Scope, id int64) error {
	return update(ctx, d, s, `UPDATE jobs SET state = 'ready', attempts = 0, run_after = now(), finished_at = NULL,
	  updated_at = now() WHERE id = $1 AND state = 'dead'`, id)
}

// update runs one state change in the scope and reports pgx.ErrNoRows when no job was in the expected state.
func update(ctx context.Context, d *db.DB, s scope.Scope, sql string, id int64) error {
	return d.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, id)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return err
	})
}

// Get reads one job of the scope.
func Get(ctx context.Context, d *db.DB, s scope.Scope, id int64) (Job, error) {
	var j Job
	err := d.InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT * FROM jobs WHERE id = $1", id)
		if err != nil {
			return err
		}
		got, err := scan(rows)
		if err != nil {
			return err
		}
		if len(got) == 0 {
			return pgx.ErrNoRows
		}
		j = got[0]
		return nil
	})
	return j, err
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
}

// scan reads jobs rows into Jobs.
func scan(rows pgx.Rows) ([]Job, error) {
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[row])
	if err != nil {
		return nil, err
	}
	out := make([]Job, 0, len(got))
	for _, r := range got {
		out = append(out, Job{ID: r.ID, Scope: scope.Scope{Tenant: r.Tenant, Namespace: r.Namespace}, Kind: r.Kind,
			State: State(r.State), Payload: r.Payload, BlobKey: deref(r.BlobKey), DedupeKey: deref(r.DedupeKey),
			Priority: r.Priority, Attempts: r.Attempts, MaxAttempts: r.MaxAttempts, RunAfter: r.RunAfter,
			LastError: deref(r.LastError), Result: r.Result, CreatedAt: r.CreatedAt, FinishedAt: when(r.FinishedAt)})
	}
	return out, nil
}

// when returns the time a nullable column holds, or the zero time for NULL.
func when(p *time.Time) time.Time {
	if p == nil {
		return time.Time{}
	}
	return *p
}

// deref returns the string a nullable column holds, or "" for NULL.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
