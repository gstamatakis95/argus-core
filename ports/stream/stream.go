// Package stream is the port through which the messages of a queue come in, such as those of a topic in Kafka. Whoever
// writes to the queue does not know of Argus and waits for nothing. Argus takes the messages when it can, stores each
// as an entry (ports/entries) and reads the facts later.
//
// A Source hands out messages and keeps the place. It moves on only once Argus says that the last ones are stored, so a
// message can come twice and none is left out. Argus stores the same entry only once.
package stream

import (
	"context"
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
	// Map is a jq expression that makes an entry out of a message, see entries.NewMapping (the message is an entry).
	Map string
	// Scope is where the entries are stored (the default one).
	Scope scope.Scope
}
