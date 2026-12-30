// Package stream is the port through which the messages of a queue come in, such as those of a topic in Kafka. Whoever
// writes to the queue does not know of Argus and waits for nothing. Argus takes the messages when it can, stores each
// as an entry (ports/documents) and reads the facts later.
//
// A Source hands out messages and keeps the place. It moves on only once Argus says that the last ones are stored, so a
// message can come twice and none is left out. Argus stores the same entry only once.
package stream

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
)

// Message is one message.
type Message struct {
	// Place is where the message is in its queue. It is the same each time the message comes, and no other message of
	// the source has it. It names the message in the log, and its entry when that has no other name.
	Place string
	// Line is the part of the queue that keeps its messages in order, such as a partition. No other queue has it, also
	// not one of the same name that was made later. It is empty when nobody knows the order.
	Line string
	// Rank orders the messages of a line: the later of two has the larger one, compared as text. So Argus knows an old
	// message when it comes after a newer one about the same entry.
	Rank string
	// Key is what the message is about, empty when the queue has no such thing. Messages with the same key come in the
	// order in which they were written.
	Key string
	// Value is JSON: an entry, or anything that a mapping makes entries of. An empty one says nothing.
	Value []byte
	// At is when the message was written, zero when nobody knows.
	At time.Time
}

// Source is a queue to read from. Several processes may open the same one and share its messages.
type Source interface {
	// Name tells the entries of this source from those of others. It is part of the reference of every document.
	Name() string
	// Open connects and goes on after the last messages that were done. It fails when the queue cannot be read, and is
	// then called again later.
	Open(ctx context.Context) (Reader, error)
}

// Reader reads from an open source. One goroutine uses it. After an error it is closed and the source opened again.
type Reader interface {
	// Next waits until there are messages and returns some of them, in their order.
	Next(ctx context.Context) ([]Message, error)
	// Done says that what Next returned last is stored and need not come again.
	Done(ctx context.Context) error
	// Close lets go of the connection. Messages that are not done come again, to whoever opens the source next.
	Close()
}

// Subscription is a source, what to make of its messages and where they go.
type Subscription struct {
	Source Source
	// Map is a jq expression that makes an entry out of a message, see documents.NewEntryMapping (the message is an
	// entry).
	Map string
	// Scope is where the entries are stored (the default one).
	Scope scope.Scope
}

// A queue in the memory of the process, for tests and for a host that has its messages at hand.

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
