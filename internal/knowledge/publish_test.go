// Tests of publishing rules and of following the log beside writes that are under way: nothing is missed, and nothing
// starts twice.

package knowledge

import (
	"context"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestWhatASaveFoundDoesNotStartAgain changes the graph between the publishing of a rule and its start for what holds.
// Each thing is matched once, by the save or by the start.
func TestWhatASaveFoundDoesNotStartAgain(t *testing.T) {
	s := newServices(t)
	s.say("uses", "Mail", -5)
	ends := s.say("seats", 5, -5)
	defs := []flow.Def{every("uses"), {Rule: "ends", Version: 1, Type: flow.Ended, Property: "seats"},
		{Rule: "things", Version: 1, Type: flow.EntityAdded}}
	s.publish(defs...)
	s.say("uses", "Search", -1)
	if _, err := s.k.SetValidity(s.ctx, ends, "", dayN(9), "ana", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.k.StartNow(s.ctx, defs, 100); err != nil {
		t.Fatal(err)
	}
	ms, err := s.k.Matches(s.ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen, held := map[string]int{}, 0
	for _, m := range ms {
		seen[m.Rule+" "+m.Change.Subject+" "+m.Change.After+m.Change.Before]++
		if m.Holds {
			held++
		}
	}
	for what, n := range seen {
		if n != 1 {
			t.Errorf("%s started %d times", what, n)
		}
	}
	if len(seen) != 6 || held != 3 {
		t.Errorf("%d things started, %d of them held already: %v", len(seen), held, seen)
	}
}

// TestChangesWaitForLowerNumbers has a slow transaction take a number of the log and a fast one the next. A follower
// sees neither before the slow one ends, and then both.
func TestChangesWaitForLowerNumbers(t *testing.T) {
	s := newServices(t)
	st := s.k.Store()
	if st.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	entry := func(ctx context.Context, op string) error {
		_, err := st.Insert(ctx, Oplog, store.Row{"layer": "abox", "op": map[string]any{"op": op},
			"author_kind": "human", "author": "ana"})
		return err
	}
	wrote, finish, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- st.InTx(s.ctx, func(ctx context.Context) error {
			err := entry(ctx, "slow")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	if err := entry(s.ctx, "fast"); err != nil {
		t.Fatal(err)
	}
	log := &store.Patience{}
	if evs, err := s.k.Changes(s.ctx, log, 0, 10); err != nil || len(evs) != 0 {
		t.Errorf("read past a write under way: %v %v", evs, err)
	}
	close(finish)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 500 {
		if len(got) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
		evs, err := s.k.Changes(s.ctx, log, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			got = append(got, ev.GetKind())
		}
	}
	if len(got) != 2 || got[0] != "slow" || got[1] != "fast" {
		t.Errorf("read %v", got)
	}
}
