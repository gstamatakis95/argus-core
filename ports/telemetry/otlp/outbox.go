// An outbox: what waits to be sent in batches. Whoever puts something in never waits.

package otlp

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"
)

const (
	waiting = 2048            // how many wait to be sent. While there is no room, those that come are dropped
	batch   = 512             // the most of a request
	soon    = 5 * time.Second // how long one waits for others
)

// outbox holds things of one sort until its worker sends them.
type outbox[T any] struct {
	what     string // for the log
	send     func(ctx context.Context, some []T)
	complain func(err error)
	ch       chan T
	lost     atomic.Int64 // how many found no room
}

// newOutbox makes an outbox that sends what it is given with send, and says with complain when something was dropped.
func newOutbox[T any](what string, send func(context.Context, []T), complain func(error)) *outbox[T] {
	return &outbox[T]{what: what, send: send, complain: complain, ch: make(chan T, waiting)}
}

// put leaves something to be sent, or drops it when too much waits already.
func (o *outbox[T]) put(v T) {
	select {
	case o.ch <- v:
	default:
		o.lost.Add(1)
	}
}

// ship sends in batches until stop closes, and then what is left.
func (o *outbox[T]) ship(ctx context.Context, stop <-chan struct{}) {
	t := time.NewTicker(soon)
	defer t.Stop()
	var ready []T
	for {
		select {
		case v := <-o.ch:
			if ready = append(ready, v); len(ready) < batch {
				continue
			}
		case <-t.C:
		case <-stop:
			o.rest(ctx, ready)
			return
		}
		o.batch(ctx, ready)
		ready = nil
	}
}

// rest sends what is ready and what still waits.
func (o *outbox[T]) rest(ctx context.Context, ready []T) {
	for n := len(o.ch); n > 0; n-- {
		ready = append(ready, <-o.ch)
	}
	for some := range slices.Chunk(ready, batch) {
		o.batch(ctx, some)
	}
}

// batch sends one batch, and says how many were dropped since the last one.
func (o *outbox[T]) batch(ctx context.Context, some []T) {
	if n := o.lost.Swap(0); n > 0 {
		o.complain(fmt.Errorf("%d %s were dropped, since too many waited", n, o.what))
	}
	if len(some) > 0 {
		o.send(ctx, some)
	}
}
