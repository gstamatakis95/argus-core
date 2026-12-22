// Indexes in memory of what was believed at an earlier transaction time. A few are kept for a short while, so that a
// person who looks at one moment does not wait for every search.

package search

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

const (
	// pastKept is how many past indexes are kept at a time.
	pastKept = 4
	// pastFor is how long one is kept. A purge erases words from the past without a new transaction time, and after
	// this long no index holds them.
	pastFor = time.Minute
)

// pastIndex is one index that is kept, under the time it is about and what it was made with.
type pastIndex struct {
	key  string
	ix   *index.Local
	made time.Time
}

// pastIndex is an in-process index of the documents as they were at a point of transaction time.
func (b *Bound) pastIndex(ctx context.Context, w When) (*index.Local, error) {
	key, keep, err := b.pastKey(ctx, w)
	if err != nil {
		return nil, err
	}
	if ix := b.s.pastOf(key); ix != nil {
		return ix, nil
	}
	made, sc := time.Now(), b.K.Store().Scope()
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
	if keep {
		b.s.keepPast(pastIndex{key: key, ix: ix, made: made})
	}
	return ix, nil
}

// pastKey names a past index by everything that it depends on, and says whether it may be kept: what is believed at a
// time still to come can change until then.
func (b *Bound) pastKey(ctx context.Context, w When) (string, bool, error) {
	at, err := bitemporal.Canon(w.TxAt)
	if err != nil {
		return "", false, invalid("%s", err.Error())
	}
	version := ""
	if d := b.P.X.Docs; d.Store != nil {
		if version, err = d.Version(ctx); err != nil {
			return "", false, err
		}
	}
	key := strings.Join([]string{b.K.Store().Scope().Key(), w.ValidAt, w.TxAt, embedderName(b.P), version}, "|")
	return key, at < bitemporal.Today(), nil
}

// pastOf drops the past indexes that are too old and returns the one of a key, nil when there is none.
func (s *Service) pastOf(key string) *index.Local {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = slices.DeleteFunc(s.past, func(p pastIndex) bool { return time.Since(p.made) > pastFor })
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
