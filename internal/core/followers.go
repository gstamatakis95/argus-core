// Following in the background. A save that started rules or that live documents may rest on only says so, and does not
// wait until the runs are made or the check is filed. There is one follower per scope at a time. When it fails, for
// example because the queue does not answer, it tries again later. The matches are saved, so nothing gets lost, and
// nothing runs while nothing happens.

package core

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// The first new try comes after firstRetry, each one after waits twice as long, up to lastRetry.
const (
	firstRetry = 15 * time.Second
	lastRetry  = 30 * time.Minute
)

// follower is the state of one scope: at work, with more to do after, or waiting for its next try.
type follower struct {
	busy  bool
	again bool
	wait  time.Duration
	timer *time.Timer
}

// followers holds the scopes where something is to be done.
type followers struct {
	what   string // for the log
	do     func(ctx context.Context, s scope.Scope) error
	ctx    context.Context //nolint:containedctx // it ends the work of every scope at once
	cancel context.CancelFunc
	mu     sync.Mutex
	of     map[scope.Scope]*follower
	done   sync.WaitGroup
}

// newFollowers makes followers that do something for a scope. what names it in the log.
func newFollowers(what string, do func(ctx context.Context, s scope.Scope) error) *followers {
	f := &followers{what: what, do: do, of: map[scope.Scope]*follower{}}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	return f
}

// follow has a scope looked at soon, and returns at once.
func (f *followers) follow(s scope.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil {
		return
	}
	x := f.of[s]
	if x == nil {
		x = &follower{wait: firstRetry}
		f.of[s] = x
	}
	if x.busy {
		x.again = true
		return
	}
	if x.timer != nil {
		x.timer.Stop()
	}
	x.busy = true
	f.done.Go(func() { f.work(s, x) })
}

// work looks at a scope until nothing new came in the meantime.
func (f *followers) work(s scope.Scope, x *follower) {
	for more := true; more; {
		err := f.do(f.ctx, s)
		f.mu.Lock()
		more = err == nil && x.again
		x.again = false
		switch {
		case more:
		case err == nil || f.ctx.Err() != nil:
			delete(f.of, s)
		default:
			slog.Warn(f.what+", trying again later", "tenant", s.Tenant, "namespace", s.Namespace, "in", x.wait,
				"error", err)
			x.busy = false
			x.timer = time.AfterFunc(x.wait, func() { f.follow(s) })
			x.wait = min(2*x.wait, lastRetry)
		}
		f.mu.Unlock()
	}
}

// stop ends the work and waits for it.
func (f *followers) stop() {
	f.mu.Lock()
	f.cancel()
	for _, x := range f.of {
		if x.timer != nil {
			x.timer.Stop()
		}
	}
	f.mu.Unlock()
	f.done.Wait()
}
