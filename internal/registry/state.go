// The states an ontology has been read in, kept in memory. A state is the fold of a stretch of the op log from its
// start. Reading again needs only the ops after it, which are most often none.

package registry

import (
	"container/list"
	"context"
	"fmt"
	"math"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// noLimit is the limit of a read that wants the whole log.
const noLimit int64 = math.MaxInt64

// state is the fold of the log up to seq. An op may say it takes effect in the world on a day. The state is right
// for a reader whose day is in [from, to), where the same ops have taken effect. It never changes once made. The bounds
// are dates or instants as the ops have them, and a reader's day is always a full instant (see instant), which
// compares right with both.
type state struct {
	o        *Ontology
	seq      int64
	stamp    string
	from, to string
}

// emptyState is the state before the first op.
func emptyState() *state {
	return &state{o: New()}
}

// stampOf identifies a log row beyond its seq, which a log that was cleared and filled again may repeat.
func stampOf(r store.Row) string {
	return fmt.Sprint(r["version"], "|", r["changeset_id"], "|", r["created_at"])
}

// holds tells whether the state is right for a reader on a day.
func (f *state) holds(day string) bool {
	return f.from <= day && (f.to == "" || day < f.to)
}

// around returns the days around a day for which the ontology reads the same: the same ops have taken effect, and the
// same elements apply.
func (f *state) around(day string) (from, to string) {
	from, to = f.from, f.to
	narrow := func(bound *string) {
		if basic.Deref(bound) == "" {
			return
		}
		switch b := instant(*bound); {
		case b <= day:
			from = max(from, b)
		case to == "" || b < to:
			to = b
		}
	}
	for _, c := range f.o.Classes {
		narrow(c.ValidFrom)
		narrow(c.ValidTo)
	}
	for _, p := range f.o.Properties {
		narrow(p.ValidFrom)
		narrow(p.ValidTo)
	}
	return from, to
}

// planned tells whether an op of the log names the day it takes effect. What clashes with such an op, or waits for
// it, does not count.
func (f *state) planned() bool {
	return f.from != "" || f.to != ""
}

// advance returns the state after more rows of the log, for a reader on a day the state holds for.
func (f *state) advance(rows []store.Row, day string) (*state, error) {
	if len(rows) == 0 {
		return f, nil
	}
	next := *f
	next.o = f.o.Copy()
	for _, r := range rows {
		op := store.Map(r, "op")
		eff := str(op, "effective")
		if eff > day {
			if next.to == "" || eff < next.to {
				next.to = eff
			}
		} else {
			next.from = max(next.from, eff)
			if _, err := next.o.Apply(op, store.Str(r, "author_kind")); err != nil && !next.planned() {
				return nil, err
			}
		}
	}
	last := rows[len(rows)-1]
	v, err := parseVersion(store.Str(last, "version"))
	if err != nil {
		return nil, err
	}
	next.seq, next.stamp = store.Int(last, "seq"), stampOf(last)
	next.o.Version, next.o.Seq = v, next.seq
	return &next, nil
}

// cached is a state in the cache and the scope it belongs to.
type cached struct {
	scope scope.Scope
	st    *state
}

// stateCache keeps the most recently used states of every scope, up to a number of classes and properties.
type stateCache struct {
	mu     sync.Mutex
	limit  int
	size   int
	order  *list.List
	scopes map[scope.Scope][]*list.Element
	turns  map[string]*turn
}

// turn is a lock that callers can stop waiting for, dropped when nobody holds or wants it.
type turn struct {
	held  chan struct{}
	users int
}

// newStateCache makes a cache that holds about limit classes and properties.
func newStateCache(limit int) *stateCache {
	return &stateCache{limit: limit, order: list.New(), scopes: map[scope.Scope][]*list.Element{},
		turns: map[string]*turn{}}
}

// weight is what a state counts for against the limit.
func weight(st *state) int {
	return len(st.o.Classes) + len(st.o.Properties) + 1
}

// best returns the state of a scope that covers most of the log up to limit and holds for a day, or nil.
func (c *stateCache) best(sc scope.Scope, limit int64, day string) *state {
	c.mu.Lock()
	defer c.mu.Unlock()
	var found *list.Element
	for _, el := range c.scopes[sc] {
		st := el.Value.(cached).st
		if st.seq <= limit && st.holds(day) && (found == nil || st.seq > found.Value.(cached).st.seq) {
			found = el
		}
	}
	if found == nil {
		return nil
	}
	c.order.MoveToFront(found)
	return found.Value.(cached).st
}

// put keeps a state. With newest, the state covers the whole log, and earlier ones good for the same day go.
func (c *stateCache) put(sc scope.Scope, st *state, day string, newest bool) {
	st.o.shared = true
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range append([]*list.Element{}, c.scopes[sc]...) {
		old := el.Value.(cached).st
		if old.seq == st.seq && old.from == st.from && old.to == st.to || newest && old.seq < st.seq && old.holds(day) {
			c.remove(el)
		}
	}
	c.scopes[sc] = append(c.scopes[sc], c.order.PushFront(cached{sc, st}))
	c.size += weight(st)
	for c.size > c.limit && c.order.Len() > 1 {
		c.remove(c.order.Back())
	}
}

// drop forgets a state that turned out not to match the log.
func (c *stateCache) drop(sc scope.Scope, st *state) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range c.scopes[sc] {
		if el.Value.(cached).st == st {
			c.remove(el)
			return
		}
	}
}

// remove takes an entry out. The caller holds the lock.
func (c *stateCache) remove(el *list.Element) {
	e := c.order.Remove(el).(cached)
	c.size -= weight(e.st)
	var rest []*list.Element
	for _, x := range c.scopes[e.scope] {
		if x != el {
			rest = append(rest, x)
		}
	}
	if c.scopes[e.scope] = rest; len(rest) == 0 {
		delete(c.scopes, e.scope)
	}
}

// take waits for the one turn of a name in this process and returns the function that gives it up.
func (c *stateCache) take(ctx context.Context, name string) (func(), error) {
	c.mu.Lock()
	t, ok := c.turns[name]
	if !ok {
		t = &turn{held: make(chan struct{}, 1)}
		c.turns[name] = t
	}
	t.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t.users--; t.users == 0 {
			delete(c.turns, name)
		}
	}
	select {
	case t.held <- struct{}{}:
		return func() { <-t.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
