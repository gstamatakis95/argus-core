// The bell of a store: it wakes the workers of the same process when one of its callers makes a job ready.

package jobs

import "sync"

// Bell calls the functions registered with OnReady each time it rings. The zero value is ready to use.
type Bell struct {
	mu    sync.Mutex
	next  int
	wakes map[int]func()
}

// OnReady registers wake, which must not block, until stop is called.
func (b *Bell) OnReady(wake func()) (stop func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wakes == nil {
		b.wakes = map[int]func(){}
	}
	id := b.next
	b.next++
	b.wakes[id] = wake
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.wakes, id)
	}
}

// Ring wakes everyone registered.
func (b *Bell) Ring() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, wake := range b.wakes {
		wake()
	}
}
