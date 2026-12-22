// The journal of a run: what each call gave and when each wait ends. A run is not kept in memory. It is run again from
// its start every time, and every call and wait that the journal already holds is answered from it, so a run goes on
// where it stopped, on any machine.

package flow

import (
	"context"
	"sync"
	"time"
)

// Status says how far an entry of the journal is.
type Status string

// The states of an entry. A call that must not happen twice is written down as started before it is made. One that is
// still started when the run goes on may have happened, and only a person can tell.
const (
	Started Status = "started"
	Done    Status = "done"
	Failed  Status = "failed"
	Waiting Status = "waiting"
)

// Entry is what a run knows of one call or wait.
type Entry struct {
	// Key is the path of the step with the number of the visit.
	Key    string    `json:"key"`
	Tool   string    `json:"tool,omitempty"`
	Status Status    `json:"status"`
	With   any       `json:"with,omitempty"`
	Output any       `json:"output,omitempty"`
	Fault  *Error    `json:"fault,omitempty"`
	Until  time.Time `json:"until,omitzero"`
	At     time.Time `json:"at"`
}

// Journal keeps the entries of one run.
type Journal interface {
	Entries(ctx context.Context) ([]Entry, error)
	Put(ctx context.Context, e Entry) error
	Drop(ctx context.Context, key string) error
}

// MemJournal is a journal in memory.
type MemJournal struct {
	mu      sync.Mutex
	entries []Entry
}

var _ Journal = (*MemJournal)(nil)

// Entries lists the entries in the order they were first written.
func (m *MemJournal) Entries(context.Context) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Entry{}, m.entries...), nil
}

// Put writes an entry over the one with the same key.
func (m *MemJournal) Put(_ context.Context, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.entries {
		if m.entries[i].Key == e.Key {
			m.entries[i] = e
			return nil
		}
	}
	m.entries = append(m.entries, e)
	return nil
}

// Drop forgets an entry.
func (m *MemJournal) Drop(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.entries {
		if m.entries[i].Key == key {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			return nil
		}
	}
	return nil
}
