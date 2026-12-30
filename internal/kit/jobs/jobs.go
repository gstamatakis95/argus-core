// Package jobs is the work queue. Store is the queue itself, behind an interface: jobs/pg keeps it in one Postgres
// table, jobs/mem in memory, and the URL picks between them. Worker runs jobs from any Store under a lease kept
// alive by a heartbeat, with retries, a dead state for jobs out of attempts, and fair claiming across tenants.
// Payloads stay small: bytes live in blob storage and a job names their key.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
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
	Trace       string // the span it was asked for in (telemetry.Mark), empty when nothing was traced
}

// Fill sets what a new job leaves open: an empty payload, five attempts, ready to run now. It takes out of the payload
// what Postgres cannot hold, and notes the span of the context.
func (j *Job) Fill(ctx context.Context) {
	j.Trace = telemetry.Mark(ctx)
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
