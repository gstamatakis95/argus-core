// A queue in the memory of the process, for tests and for a host that has its messages at hand.

package stream

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Memory is a queue in memory. Every message goes to whoever opened it last.
type Memory struct {
	name string
	line string
	mu   sync.Mutex
	all  []Message
	done int
	news chan struct{} // closed when a message is added
}

var _ Source = (*Memory)(nil)

// NewMemory makes an empty queue.
func NewMemory(name string) *Memory {
	return &Memory{name: name, line: rand.Text(), news: make(chan struct{})}
}

// Name names the source.
func (m *Memory) Name() string { return m.name }

// Send adds a message.
func (m *Memory) Send(key, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.all = append(m.all, Message{Place: strconv.Itoa(len(m.all)), Line: m.line,
		Rank: fmt.Sprintf("%020d", len(m.all)), Key: key, Value: []byte(value), At: time.Now()})
	close(m.news)
	m.news = make(chan struct{})
}

// Left is how many messages are not done.
func (m *Memory) Left() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.all) - m.done
}

// Open goes on after the last message that was done.
func (m *Memory) Open(context.Context) (Reader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &memoryReader{m: m, at: m.done}, nil
}

// memoryReader reads a queue in memory from a place on.
type memoryReader struct {
	m  *Memory
	at int
}

// Next returns everything after its place.
func (r *memoryReader) Next(ctx context.Context) ([]Message, error) {
	for {
		r.m.mu.Lock()
		some, news := slices.Clone(r.m.all[r.at:]), r.m.news
		r.m.mu.Unlock()
		if len(some) > 0 {
			r.at += len(some)
			return some, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-news:
		}
	}
}

// Done keeps the place.
func (r *memoryReader) Done(context.Context) error {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.done = max(r.m.done, r.at)
	return nil
}

// Close does nothing.
func (*memoryReader) Close() {}
