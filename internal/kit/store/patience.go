// Waiting for the writes under way without holding everybody up. While Settled waits, the writers that come after it
// wait too, so one slow write would stop the whole scope whenever a follower of the log looks. A follower with a
// Patience waits a moment only. When that is not enough it keeps its bookmark, answers with what it has and catches up
// at a later call.

package store

import (
	"context"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

const (
	// firstWait is how long a follower waits for the writes under way when nothing held it up before.
	firstWait = 250 * time.Millisecond
	// longestWait is the most it waits at a time.
	longestWait = 30 * time.Second
)

// Patience is how long one follower of one scope waits for the writes under way. The zero value is ready.
//
// A follower is never held off for good. No new write starts while it waits, so it gets through as soon as its wait is
// longer than what the writes under way still need, and each wait that is not enough doubles the next one, up to 30
// seconds. In between it leaves the scope alone for as long as it waited, so writers have at least half of the time.
type Patience struct {
	mu    sync.Mutex
	wait  time.Duration
	after time.Time
}

// turn is how long to wait now, 0 to leave the scope alone.
func (p *Patience) turn() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.after) {
		return 0
	}
	return max(p.wait, firstWait)
}

// note takes in how a wait ended.
func (p *Patience) note(waited time.Duration, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ok {
		p.wait, p.after = 0, time.Time{}
		return
	}
	p.wait, p.after = min(2*waited, longestWait), time.Now().Add(waited)
}

// Settled is Store.Settled for a follower that can do without: it runs fn when the writes under way end in time, and
// says whether it did.
func (p *Patience) Settled(ctx context.Context, s *Store, fn func(ctx context.Context) error) (bool, error) {
	wait := p.turn()
	if wait == 0 {
		return false, nil
	}
	ok, err := s.settledWithin(ctx, wait, fn)
	if err == nil {
		p.note(wait, ok)
	}
	return ok, err
}

// Wait is Store.Settled for a follower that has nothing to go on from yet. It tries until it gets through or ctx ends,
// and lets other writers in between.
func (p *Patience) Wait(ctx context.Context, s *Store, fn func(ctx context.Context) error) error {
	for {
		ok, err := p.Settled(ctx, s, fn)
		if ok || err != nil {
			return err
		}
		p.mu.Lock()
		rest := time.Until(p.after)
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rest):
		}
	}
}

// settledWithin is Settled that gives up when the writes under way do not end within a wait.
func (s *Store) settledWithin(ctx context.Context, wait time.Duration, fn func(ctx context.Context) error) (bool,
	error) {
	ok := false
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) (err error) {
		g := s.group(ctx)
		g.mu.Lock()
		ok, err = tx.LockWithin(ctx, s.lockName(), wait)
		g.held = g.held || ok
		g.mu.Unlock()
		if err != nil || !ok {
			return err
		}
		return fn(ctx)
	})
	return ok && err == nil, err
}
