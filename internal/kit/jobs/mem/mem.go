// Package mem keeps the work queue in memory, for tests, benchmarks and trying Argus out without a server. The URL
// memory://name names one queue per process, so everything that opens the same URL shares it.
package mem

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// entry is a job and who holds it.
type entry struct {
	jobs.Job
	worker string
	until  time.Time
}

// Store is one queue.
type Store struct {
	mu        sync.Mutex
	last      int64
	jobs      map[int64]*entry
	listeners map[int]func(kind string)
	nextL     int
}

var (
	_      jobs.Store = (*Store)(nil)
	queues sync.Map
)

// init answers the memory:// scheme.
func init() {
	jobs.Register("memory", func(_ context.Context, url string) (jobs.Store, error) { return Open(url), nil })
}

// Open returns the queue a memory:// URL names.
func Open(url string) *Store {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(url, "memory:"), "//"), "?")
	q, _ := queues.LoadOrStore(name, New())
	return q.(*Store)
}

// New is an empty queue nobody else sees.
func New() *Store {
	return &Store{jobs: map[int64]*entry{}, listeners: map[int]func(string){}}
}

// Close does nothing: the jobs stay until the process ends.
func (q *Store) Close() {}

// notify wakes the listeners for the kinds of jobs that became ready. The caller holds no lock.
func (q *Store) notify(kinds ...string) {
	q.mu.Lock()
	fns := make([]func(string), 0, len(q.listeners))
	for _, fn := range q.listeners {
		fns = append(fns, fn)
	}
	q.mu.Unlock()
	for _, fn := range fns {
		for _, k := range kinds {
			fn(k)
		}
	}
}

// change applies fn to the jobs that match, in order of id, and returns their kinds.
func (q *Store) change(match func(e *entry) bool, fn func(e *entry)) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.changeLocked(match, fn)
}

// changeLocked is change for a caller that holds the lock.
func (q *Store) changeLocked(match func(e *entry) bool, fn func(e *entry)) []string {
	var kinds []string
	for _, e := range q.jobs {
		if match(e) {
			fn(e)
			kinds = append(kinds, e.Kind)
		}
	}
	return kinds
}

// Enqueue adds a job.
func (q *Store) Enqueue(ctx context.Context, s scope.Scope, j jobs.Job) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	j.Fill()
	if j.DedupeKey != "" {
		if _, err := q.Find(ctx, s, j.Kind, j.DedupeKey); err == nil {
			return 0, jobs.ErrDuplicate
		}
	}
	id, err := q.add(s, j)
	if err == nil && j.State == jobs.Ready {
		q.notify(j.Kind)
	}
	return id, err
}

// add files a job unless its dedupe key is taken.
func (q *Store) add(s scope.Scope, j jobs.Job) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j.DedupeKey != "" && q.find(s, j.Kind, j.DedupeKey) != 0 {
		return 0, jobs.ErrDuplicate
	}
	q.last++
	j.ID, j.Scope, j.CreatedAt, j.Attempts = q.last, s, time.Now().UTC(), 0
	j.Payload = slices.Clone(j.Payload)
	q.jobs[j.ID] = &entry{Job: j}
	return j.ID, nil
}

// find returns the id of the job with a dedupe key, or 0. The caller holds the lock.
func (q *Store) find(s scope.Scope, kind, dedupe string) int64 {
	for id, e := range q.jobs {
		if e.DedupeKey == dedupe && e.Kind == kind && e.Scope == s {
			return id
		}
	}
	return 0
}

// Find returns the job of a kind that has a dedupe key.
func (q *Store) Find(_ context.Context, s scope.Scope, kind, dedupe string) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id := q.find(s, kind, dedupe); id != 0 && dedupe != "" {
		return id, nil
	}
	return 0, jobs.ErrNotFound
}

// Get reads a job of a tenant, whatever its namespace.
func (q *Store) Get(_ context.Context, tenant string, id int64) (jobs.Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.jobs[id]
	if e == nil || e.Scope.Tenant != tenant {
		return jobs.Job{}, jobs.ErrNotFound
	}
	return e.Job, nil
}

// waiting matches one waiting job of a tenant.
func waiting(tenant string, id int64) func(e *entry) bool {
	return func(e *entry) bool { return e.ID == id && e.Scope.Tenant == tenant && e.State == jobs.Waiting }
}

// SetBlob records where a waiting job's bytes go.
func (q *Store) SetBlob(_ context.Context, tenant string, id int64, key string) error {
	q.change(waiting(tenant, id), func(e *entry) { e.BlobKey = key })
	return nil
}

// MarkReady releases a waiting job.
func (q *Store) MarkReady(_ context.Context, tenant string, id int64) error {
	q.notify(q.change(waiting(tenant, id), func(e *entry) { e.State, e.RunAfter = jobs.Ready, time.Now() })...)
	return nil
}

// kill gives up on a job.
func (e *entry) kill(reason string) {
	if r := []rune(reason); len(r) > 2000 {
		reason = string(r[:2000])
	}
	e.State, e.LastError, e.FinishedAt = jobs.Dead, reason, time.Now().UTC()
}

// Park gives up on a waiting job.
func (q *Store) Park(_ context.Context, tenant string, id int64, reason string) error {
	q.change(waiting(tenant, id), func(e *entry) { e.kill(reason) })
	return nil
}

// ParkUnhandled gives up on ready jobs of kinds nobody handles.
func (q *Store) ParkUnhandled(_ context.Context, handled []string) (int64, error) {
	got := q.change(func(e *entry) bool { return e.State == jobs.Ready && !slices.Contains(handled, e.Kind) },
		func(e *entry) { e.kill("no handler for kind " + e.Kind) })
	return int64(len(got)), nil
}

// Requeue gives dead jobs fresh attempts.
func (q *Store) Requeue(_ context.Context, ids []int64, kind string) (int64, error) {
	got := q.change(func(e *entry) bool {
		return e.State == jobs.Dead && (len(ids) == 0 || slices.Contains(ids, e.ID)) && (kind == "" || e.Kind == kind)
	}, func(e *entry) {
		e.State, e.Attempts, e.RunAfter, e.FinishedAt = jobs.Ready, 0, time.Now(), time.Time{}
	})
	q.notify(got...)
	return int64(len(got)), nil
}

// Stats counts the jobs per state.
func (q *Store) Stats(context.Context) (map[jobs.State]jobs.Stat, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[jobs.State]jobs.Stat{}
	for _, e := range q.jobs {
		since := e.CreatedAt
		if e.State == jobs.Ready {
			since = e.RunAfter
		}
		st := out[e.State]
		st.Depth++
		st.OldestAgeSeconds = max(st.OldestAgeSeconds, time.Since(since).Seconds())
		out[e.State] = st
	}
	return out, nil
}

// expire returns the expired leases that match to the queue, or kills jobs out of attempts. The caller holds the
// lock.
func (q *Store) expire(match func(e *entry) bool) []string {
	now := time.Now()
	return q.changeLocked(func(e *entry) bool {
		return e.State == jobs.Running && e.until.Before(now) && match(e)
	}, func(e *entry) {
		e.worker, e.State = "", jobs.Ready
		reason := cmp.Or(e.LastError, "lease expired")
		e.LastError = reason
		if e.Attempts >= e.MaxAttempts {
			e.kill(reason)
		}
	})
}

// Reap returns expired leases, kills stale waiting jobs and deletes old done ones.
func (q *Store) Reap(_ context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	q.mu.Lock()
	back := q.expire(func(*entry) bool { return true })
	now := time.Now()
	stale := q.changeLocked(func(e *entry) bool {
		return e.State == jobs.Waiting && e.CreatedAt.Before(now.Add(-waitingTTL))
	}, func(e *entry) { e.kill("upload never completed") })
	old := q.changeLocked(func(e *entry) bool {
		return e.State == jobs.Done && e.FinishedAt.Before(now.Add(-keepDone))
	}, func(e *entry) { delete(q.jobs, e.ID) })
	q.mu.Unlock()
	q.notify(back...)
	return len(back) + len(stale) + len(old), nil
}

// order puts jobs in the order they are claimed.
func order(a, b *entry) int {
	return cmp.Or(cmp.Compare(b.Priority, a.Priority), a.RunAfter.Compare(b.RunAfter), cmp.Compare(a.ID, b.ID))
}

// Claim takes work.
func (q *Store) Claim(ctx context.Context, c jobs.Claim) ([]jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.expire(func(e *entry) bool { return slices.Contains(c.Kinds, e.Kind) })
	now, busy, first := time.Now(), map[string]int{}, map[string]*entry{}
	for _, e := range q.jobs {
		if !slices.Contains(c.Kinds, e.Kind) {
			continue
		}
		t := e.Scope.Tenant
		if e.State == jobs.Running {
			busy[t]++
		}
		if e.State == jobs.Ready && !e.RunAfter.After(now) && (first[t] == nil || order(e, first[t]) < 0) {
			first[t] = e
		}
	}
	var picked []*entry
	for t, e := range first {
		if busy[t] < c.Cap {
			picked = append(picked, e)
		}
	}
	slices.SortFunc(picked, order)
	var out []jobs.Job
	for _, e := range picked[:min(len(picked), c.N)] {
		e.State, e.worker, e.until = jobs.Running, c.Worker, now.Add(c.Lease)
		e.Attempts++
		out = append(out, e.Job)
	}
	return out, nil
}

// Extend renews a lease.
func (q *Store) Extend(_ context.Context, id int64, worker string, lease time.Duration) (bool, error) {
	got := q.change(held(id, worker), func(e *entry) { e.until = time.Now().Add(lease) })
	return len(got) == 1, nil
}

// held matches the job a worker is running.
func held(id int64, worker string) func(e *entry) bool {
	return func(e *entry) bool { return e.ID == id && e.worker == worker && e.State == jobs.Running }
}

// Finish records an outcome.
func (q *Store) Finish(_ context.Context, id int64, worker string, o jobs.Outcome) (jobs.State, error) {
	if !slices.Contains([]string{"done", "dead", "retry"}, o.End) {
		return "", errors.New("unknown outcome " + o.End)
	}
	var next jobs.State
	kinds := q.change(held(id, worker), func(e *entry) {
		e.worker, e.LastError = "", o.Error
		switch {
		case o.End == "done":
			e.State, e.Result, e.FinishedAt = jobs.Done, slices.Clone(o.Result), time.Now().UTC()
		case o.End == "dead" || e.Attempts >= e.MaxAttempts:
			e.kill(o.Error)
		default:
			e.State, e.RunAfter = jobs.Ready, time.Now().Add(o.RetryIn)
		}
		next = e.State
	})
	if next == jobs.Ready {
		q.notify(kinds...)
	}
	return next, nil
}

// Listen calls wake for each job that becomes ready, until ctx ends.
func (q *Store) Listen(ctx context.Context, wake func(kind string)) error {
	q.mu.Lock()
	id := q.nextL
	q.nextL++
	q.listeners[id] = wake
	q.mu.Unlock()
	wake("")
	<-ctx.Done()
	q.mu.Lock()
	delete(q.listeners, id)
	q.mu.Unlock()
	return ctx.Err()
}
