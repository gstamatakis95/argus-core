// The answers of a model that could not be used: refused, cut off or not in the asked form. The reader treats them as
// silence, so a result says how many there were.

package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
)

// failer is a backend that tells which answers it could not use.
type failer interface {
	Failures() []map[string]any
}

// Unusable collects the unusable answers of every backend of a run, from the moment it watches each.
type Unusable struct {
	mu      sync.Mutex
	watched []failer
	before  []int
}

// Watch collects from a backend, once however often it is given, and returns it. A backend that asks no model has
// nothing to tell.
func (u *Unusable) Watch(be extraction.Backend) extraction.Backend {
	f, ok := be.(failer)
	if u == nil || !ok {
		return be
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.Contains(u.watched, f) {
		u.watched, u.before = append(u.watched, f), append(u.before, len(f.Failures()))
	}
	return be
}

// Factory watches every backend another factory makes.
func (u *Unusable) Factory(f BackendFactory) BackendFactory {
	return func() extraction.Backend { return u.Watch(f()) }
}

// Into writes the list and its length into a result, when a backend asked a model.
func (u *Unusable) Into(res M) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.watched) == 0 {
		return
	}
	all := []map[string]any{}
	for i, f := range u.watched {
		all = append(all, f.Failures()[u.before[i]:]...)
	}
	slices.SortStableFunc(all, func(a, b map[string]any) int {
		return cmp.Compare(fmt.Sprint(a["step"], a["stop_reason"]), fmt.Sprint(b["step"], b["stop_reason"]))
	})
	res["failures"], res["failure_count"] = all, len(all)
}

// Watched is the same harness with every backend it makes watched.
func (h *Harness) Watched() (*Harness, *Unusable) {
	c := *h
	c.unusable = &Unusable{}
	c.Backend = c.unusable.Factory(h.Backend)
	return &c, c.unusable
}
