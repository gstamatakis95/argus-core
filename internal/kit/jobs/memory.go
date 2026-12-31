// Mem keeps the work queue in memory, for tests, benchmarks and trying Argus out without a server. The URL
// memory://name names one queue per process, so everything that opens the same URL shares it.

package jobs

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// entry is a job and who holds it.
type entry struct {
	Job
	worker string
	until  time.Time
}

// Memory is one queue.
type Memory struct {
	Bell
	mu   sync.Mutex
	last int64
	jobs map[int64]*entry
}

var (
	_      Store = (*Memory)(nil)
	queues sync.Map
)

// init answers the memory:// scheme.
func init() {
	Register("memory", func(_ context.Context, url string) (Store, error) { return open(url), nil })
}

// open returns the queue a memory:// URL names.
func open(url string) *Memory {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(url, "memory:"), "//"), "?")
	q, _ := queues.LoadOrStore(name, NewMemory())
	return q.(*Memory)
}

// NewMemory is an empty queue nobody else sees.
func NewMemory() *Memory {
	return &Memory{jobs: map[int64]*entry{}}
}

// Close does nothing: the jobs stay until the process ends.
func (q *Memory) Close() {}

// change applies fn to the jobs that match, in order of id, and returns their kinds.
func (q *Memory) change(match func(e *entry) bool, fn func(e *entry)) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.changeLocked(match, fn)
}

// changeLocked is change for a caller that holds the lock.
func (q *Memory) changeLocked(match func(e *entry) bool, fn func(e *entry)) []string {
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
func (q *Memory) Enqueue(ctx context.Context, s scope.Scope, j Job) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	j.Fill(ctx)
	if j.DedupeKey != "" {
		if _, err := q.Find(ctx, s, j.Kind, j.DedupeKey); err == nil {
			return 0, ErrDuplicate
		}
	}
	id, err := q.add(s, j)
	if err == nil && j.State == Ready {
		q.Ring()
	}
	return id, err
}

// add files a job unless its dedupe key is taken.
func (q *Memory) add(s scope.Scope, j Job) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j.DedupeKey != "" && q.find(s, j.Kind, j.DedupeKey) != 0 {
		return 0, ErrDuplicate
	}
	q.last++
	j.ID, j.Scope, j.CreatedAt, j.Attempts = q.last, s, time.Now().UTC(), 0
	j.Payload = slices.Clone(j.Payload)
	q.jobs[j.ID] = &entry{Job: j}
	return j.ID, nil
}

// find returns the id of the job with a dedupe key, or 0. The caller holds the lock.
func (q *Memory) find(s scope.Scope, kind, dedupe string) int64 {
	for id, e := range q.jobs {
		if e.DedupeKey == dedupe && e.Kind == kind && e.Scope == s {
			return id
		}
	}
	return 0
}

// Find returns the job of a kind that has a dedupe key.
func (q *Memory) Find(_ context.Context, s scope.Scope, kind, dedupe string) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id := q.find(s, kind, dedupe); id != 0 && dedupe != "" {
		return id, nil
	}
	return 0, ErrNotFound
}

// Get reads a job of a tenant, whatever its namespace.
func (q *Memory) Get(_ context.Context, tenant string, id int64) (Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.jobs[id]
	if e == nil || e.Scope.Tenant != tenant {
		return Job{}, ErrNotFound
	}
	return e.Job, nil
}

// waiting matches one waiting job of a tenant.
func waiting(tenant string, id int64) func(e *entry) bool {
	return func(e *entry) bool { return e.ID == id && e.Scope.Tenant == tenant && e.State == Waiting }
}

// SetBlob records where a waiting job's bytes go.
func (q *Memory) SetBlob(_ context.Context, tenant string, id int64, key string) error {
	q.change(waiting(tenant, id), func(e *entry) { e.BlobKey = key })
	return nil
}

// MarkReady releases a waiting job.
func (q *Memory) MarkReady(_ context.Context, tenant string, id int64) error {
	q.change(waiting(tenant, id), func(e *entry) { e.State, e.RunAfter = Ready, time.Now() })
	q.Ring()
	return nil
}

// kill gives up on a job.
func (e *entry) kill(reason string) {
	if r := []rune(reason); len(r) > 2000 {
		reason = string(r[:2000])
	}
	e.State, e.LastError, e.FinishedAt = Dead, reason, time.Now().UTC()
}

// Park gives up on a waiting job.
func (q *Memory) Park(_ context.Context, tenant string, id int64, reason string) error {
	q.change(waiting(tenant, id), func(e *entry) { e.kill(reason) })
	return nil
}

// ParkUnhandled gives up on ready jobs of kinds nobody handles.
func (q *Memory) ParkUnhandled(_ context.Context, handled []string) (int64, error) {
	got := q.change(func(e *entry) bool { return e.State == Ready && !slices.Contains(handled, e.Kind) },
		func(e *entry) { e.kill("no handler for kind " + e.Kind) })
	return int64(len(got)), nil
}

// Drop deletes the jobs of a tenant and counts those that run.
func (q *Memory) Drop(_ context.Context, tenant string, except int64) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	running := 0
	for id, e := range q.jobs {
		switch {
		case e.Scope.Tenant != tenant || id == except:
		case e.State == Running:
			running++
		default:
			delete(q.jobs, id)
		}
	}
	return running, nil
}

// Clear deletes the jobs of a namespace and counts those that ran.
func (q *Memory) Clear(_ context.Context, s scope.Scope) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	running := 0
	for id, e := range q.jobs {
		if e.Scope != s {
			continue
		}
		if e.State == Running {
			running++
		}
		delete(q.jobs, id)
	}
	return running, nil
}

// Requeue gives dead jobs fresh attempts.
func (q *Memory) Requeue(_ context.Context, ids []int64, kind string) (int64, error) {
	got := q.change(func(e *entry) bool {
		return e.State == Dead && (len(ids) == 0 || slices.Contains(ids, e.ID)) && (kind == "" || e.Kind == kind)
	}, func(e *entry) {
		e.State, e.Attempts, e.RunAfter, e.FinishedAt = Ready, 0, time.Now(), time.Time{}
	})
	q.Ring()
	return int64(len(got)), nil
}

// Stats counts the jobs per state.
func (q *Memory) Stats(context.Context) (map[State]Stat, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[State]Stat{}
	for _, e := range q.jobs {
		since := e.CreatedAt
		if e.State == Ready {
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
func (q *Memory) expire(match func(e *entry) bool) []string {
	now := time.Now()
	return q.changeLocked(func(e *entry) bool {
		return e.State == Running && e.until.Before(now) && match(e)
	}, func(e *entry) {
		e.worker, e.State = "", Ready
		reason := cmp.Or(e.LastError, "lease expired")
		e.LastError = reason
		if e.Attempts >= e.MaxAttempts {
			e.kill(reason)
		}
	})
}

// Reap returns expired leases, kills stale waiting jobs and deletes old done ones.
func (q *Memory) Reap(_ context.Context, waitingTTL, keepDone time.Duration) (int, error) {
	q.mu.Lock()
	back := q.expire(func(*entry) bool { return true })
	now := time.Now()
	stale := q.changeLocked(func(e *entry) bool {
		return e.State == Waiting && e.CreatedAt.Before(now.Add(-waitingTTL))
	}, func(e *entry) { e.kill("upload never completed") })
	old := q.changeLocked(func(e *entry) bool {
		return e.State == Done && e.FinishedAt.Before(now.Add(-keepDone))
	}, func(e *entry) { delete(q.jobs, e.ID) })
	q.mu.Unlock()
	return len(back) + len(stale) + len(old), nil
}

// order puts jobs in the order they are claimed.
func order(a, b *entry) int {
	return cmp.Or(cmp.Compare(b.Priority, a.Priority), a.RunAfter.Compare(b.RunAfter), cmp.Compare(a.ID, b.ID))
}

// Due looks for a ready job or an expired lease.
func (q *Memory) Due(_ context.Context, kinds []string) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	for _, e := range q.jobs {
		ready := e.State == Ready && !e.RunAfter.After(now)
		expired := e.State == Running && e.until.Before(now)
		if (ready || expired) && slices.Contains(kinds, e.Kind) {
			return true, nil
		}
	}
	return false, nil
}

// Claim takes work.
func (q *Memory) Claim(ctx context.Context, c Claim) ([]Job, error) {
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
		if e.State == Running {
			busy[t]++
		}
		if e.State == Ready && !e.RunAfter.After(now) && (first[t] == nil || order(e, first[t]) < 0) {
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
	var out []Job
	for _, e := range picked[:min(len(picked), max(c.N, 0))] {
		e.State, e.worker, e.until = Running, c.Worker, now.Add(c.Lease)
		e.Attempts++
		out = append(out, e.Job)
	}
	return out, nil
}

// Extend renews a lease.
func (q *Memory) Extend(_ context.Context, id int64, worker string, lease time.Duration) (bool, error) {
	got := q.change(held(id, worker), func(e *entry) { e.until = time.Now().Add(lease) })
	return len(got) == 1, nil
}

// held matches the job a worker is running.
func held(id int64, worker string) func(e *entry) bool {
	return func(e *entry) bool { return e.ID == id && e.worker == worker && e.State == Running }
}

// Finish records an outcome.
func (q *Memory) Finish(_ context.Context, id int64, worker string, o Outcome) (State, error) {
	if !slices.Contains([]string{"done", "dead", "retry"}, o.End) {
		return "", errors.New("unknown outcome " + o.End)
	}
	var next State
	q.change(held(id, worker), func(e *entry) {
		e.worker, e.LastError = "", o.Error
		switch {
		case o.End == "done":
			e.State, e.Result, e.FinishedAt = Done, slices.Clone(o.Result), time.Now().UTC()
		case o.End == "dead" || e.Attempts >= e.MaxAttempts:
			e.kill(o.Error)
		default:
			e.State, e.RunAfter = Ready, time.Now().Add(o.RetryIn)
		}
		next = e.State
	})
	return next, nil
}
