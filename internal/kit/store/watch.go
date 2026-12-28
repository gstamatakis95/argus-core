// Watching writes. A domain can look at everything one transaction changed right before it commits, in the same
// transaction, so what it writes about the change is there if and only if the change is.

package store

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Changed is one thing a transaction changed: its state before the first write and after the last. Old is nil for a
// thing that is new, New for one that was deleted.
type Changed struct {
	Kind string
	ID   string
	Old  map[string]any
	New  map[string]any
}

// Watcher sees what a transaction changed, before it commits. The context carries the transaction. When it returns a
// function, that is called once the transaction has committed.
type Watcher func(ctx context.Context, s *Store, changed []Changed) (committed func(ctx context.Context), err error)

// Watch makes w see every write of versioned rows through the stores that share this one's Open, in every scope. Call
// it before the store is used.
func (s *Store) Watch(w Watcher) {
	s.shared.watch = w
}

// changedKey finds the list of changes that the transaction of a context made in one scope.
type changedKey struct {
	s     *shared
	scope scope.Scope
}

// changes are the things a transaction changed so far.
type changes struct {
	list []Changed
	at   map[[2]string]int
}

// note records the writes of one call.
func (c *changes) note(kind string, items []Item, opens map[string][]Row) {
	for _, it := range items {
		key := [2]string{kind, it.ID}
		if i, ok := c.at[key]; ok {
			c.list[i].New = it.Data
			continue
		}
		x := Changed{Kind: kind, ID: it.ID, New: it.Data}
		if o := opens[it.ID]; len(o) > 0 {
			x.Old = Map(o[len(o)-1], "data")
		}
		c.at[key] = len(c.list)
		c.list = append(c.list, x)
	}
}

// watched runs a transaction and shows the watcher what it changed.
func (s *Store) watched(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	var committed func(ctx context.Context)
	err := s.begin(ctx, func(ctx context.Context, tx db.Tx) error {
		c := &changes{at: map[[2]string]int{}}
		ctx = context.WithValue(ctx, changedKey{s.shared, s.scope}, c)
		if err := fn(ctx, tx); err != nil || len(c.list) == 0 {
			return err
		}
		var err error
		committed, err = s.shared.watch(ctx, s, c.list)
		return err
	})
	if err == nil && committed != nil {
		committed(ctx)
	}
	return err
}

// noteChanges records writes for the watcher, when there is one.
func (s *Store) noteChanges(ctx context.Context, kind string, items []Item, opens map[string][]Row) {
	if c, ok := ctx.Value(changedKey{s.shared, s.scope}).(*changes); ok {
		c.note(kind, items, opens)
	}
}
