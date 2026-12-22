// Trying again when the matches of a scope could not be taken, for example because the queue did not answer. The
// matches are saved, so all that is missing is somebody who asks once more. Nothing runs while everything works.

package rest

import (
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// The first try comes after firstRetry, each one after waits twice as long, up to lastRetry.
const (
	firstRetry = 15 * time.Second
	lastRetry  = 30 * time.Minute
)

// retries holds at most one timer per scope.
type retries struct {
	mu     sync.Mutex
	timers map[scope.Scope]*time.Timer
	closed bool
}

// later calls do after a while with the wait to use if it fails too. A scope that already has a timer keeps it.
func (r *retries) later(s scope.Scope, after time.Duration, do func(next time.Duration)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.timers[s] != nil {
		return
	}
	if r.timers == nil {
		r.timers = map[scope.Scope]*time.Timer{}
	}
	r.timers[s] = time.AfterFunc(after, func() {
		r.mu.Lock()
		delete(r.timers, s)
		closed := r.closed
		r.mu.Unlock()
		if !closed {
			do(min(2*after, lastRetry))
		}
	})
}

// stop ends every timer, and no new one starts.
func (r *retries) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, t := range r.timers {
		t.Stop()
	}
}
