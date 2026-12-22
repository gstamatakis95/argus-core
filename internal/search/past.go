// Indexes in memory of what was believed at an earlier transaction time. Making one reads and embeds everything the
// scope held then, so a few are kept: a person who looks at one moment waits for the first search only. A purge erases
// words from the past, in any process, and then the indexes of its scope are dropped.

package search

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

const (
	// pastKept is how many past indexes are kept at a time.
	pastKept = 4
	// recentFor is how long the index of a recent moment is kept. A write that is under way can still end before that
	// moment. What was believed longer ago does not change, and its index stays until others need the room.
	recentFor = time.Minute
)

// pastIndex is one index that is kept, under the time it is about and what it was made with. purged is when words were
// last erased before it was made, until is when it goes, the zero time for never.
type pastIndex struct {
	key    string
	scope  scope.Scope
	purged string
	ix     *index.Local
	until  time.Time
}

// pastIndex is an in-process index of the documents as they were at a point of transaction time.
func (b *Bound) pastIndex(ctx context.Context, w When) (*index.Local, error) {
	sc := b.K.Store().Scope()
	purged, err := b.K.Store().Redacted(ctx)
	if err != nil {
		return nil, err
	}
	p := pastIndex{key: strings.Join([]string{sc.Key(), w.ValidAt, w.TxAt, embedderName(b.P)}, "|"), scope: sc,
		purged: purged}
	if ix := b.s.pastOf(p.key, sc, purged); ix != nil {
		return ix, nil
	}
	if !store.LongAgo(w.TxAt) {
		p.until = time.Now().Add(recentFor)
	}
	vctx := store.WithView(ctx, bitemporal.Point{ValidAt: w.ValidAt, TxAt: w.TxAt})
	ix := index.NewLocal()
	for _, kind := range Kinds {
		docs, err := b.P.Build(vctx, kind, nil)
		if err != nil {
			return nil, err
		}
		if err := ix.Put(ctx, sc, kind, docs); err != nil {
			return nil, err
		}
	}
	p.ix = ix
	b.s.keepPast(p)
	return ix, nil
}

// pastOf returns the past index of a key, nil when there is none. It drops those whose time is over, and those of the
// scope that were made before its last purge.
func (s *Service) pastOf(key string, sc scope.Scope, purged string) *index.Local {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = slices.DeleteFunc(s.past, func(p pastIndex) bool {
		return p.scope == sc && p.purged != purged || !p.until.IsZero() && time.Now().After(p.until)
	})
	for _, p := range s.past {
		if p.key == key {
			return p.ix
		}
	}
	return nil
}

// keepPast keeps a past index in place of another of its key, and of the oldest when there are too many.
func (s *Service) keepPast(p pastIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = append(slices.DeleteFunc(s.past, func(q pastIndex) bool { return q.key == p.key }), p)
	s.past = s.past[max(0, len(s.past)-pastKept):]
}
