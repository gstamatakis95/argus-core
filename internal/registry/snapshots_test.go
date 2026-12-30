// Every fast way to read an ontology gives what replaying the log from its start gives, for any version, belief and
// day, and stays right when writers race, a transaction fails or the log is replaced.

package registry

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// replayed answers Ontology by its definition: it folds the log from the start.
func replayed(ctx context.Context, s *Store, version string, p bitemporal.Point) (*Ontology, error) {
	if version == "0.0.0" {
		return New(), nil
	}
	var where expr.Expr
	if p.TxAt != "" {
		where = expr.Le("created_at", p.TxAt)
	}
	log, err := s.tboxLog(ctx, where)
	if err != nil {
		return nil, err
	}
	day := p.ValidAt
	if day == "" {
		day = bitemporal.Today()
	}
	o, found, err := foldLog(log, version, day)
	if err == nil && !found {
		err = fault.NotFound("unknown ontology version %s", version)
	}
	if err == nil && p.ValidAt != "" {
		retireAt(o, p.ValidAt)
	}
	return o, err
}

// sameOntology compares two ontologies, the order of their elements included.
func sameOntology(a, b *Ontology) bool {
	return a.Version == b.Version && a.Seq == b.Seq && reflect.DeepEqual(a.ClassList(), b.ClassList()) &&
		reflect.DeepEqual(a.PropertyList(), b.PropertyList())
}

// agree fails the test unless a read equals the replay. Both fail for an unknown version and for nothing else.
func agree(ctx context.Context, t *testing.T, s *Store, version string, p bitemporal.Point) {
	t.Helper()
	got, gotErr := s.Ontology(store.WithView(ctx, p), version)
	want, wantErr := replayed(ctx, s, version, p)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || wantErr != nil && !errors.Is(wantErr, fault.ErrNotFound) {
		t.Fatalf("version %q at %+v: error %v, want %v", version, p, gotErr, wantErr)
	}
	if gotErr == nil && !sameOntology(got, want) {
		t.Fatalf("version %q at %+v differs from the replay\n got %+v\nwant %+v", version, p, got.ToDict(),
			want.ToDict())
	}
}

// reopened is the same registry in another process: nothing in memory is shared.
func reopened(t *testing.T, s *Store) *Store {
	t.Helper()
	return NewStore(must(store.Open(context.Background(), s.St.DB(), s.St.Scope(), Tables()...)))
}

// randomOps makes a change set over a few ids, so that many ops meet, clash, take effect later or are refused.
func randomOps(r *rand.Rand, next *int) []Op {
	pick := func(p string) string { return fmt.Sprintf("%s%d", p, r.IntN(*next+1)) }
	days := []string{"2025-02-01", "2026-03-01T00:00:00Z", "2026-07-15", "2099-01-01"}
	var ops []Op
	for range 1 + r.IntN(4) {
		*next++
		id, label := fmt.Sprint(*next), fmt.Sprintf("label %d", r.IntN(*next+5))
		all := []Op{{"op": "add_class", "id": "c" + id, "label": label},
			{"op": "add_class", "id": "c" + id, "label": label, "parent": pick("c"), "valid_from": days[r.IntN(4)]},
			{"op": "add_property", "id": "p" + id, "kind": "object", "label": label, "domain": pick("c"),
				"range": pick("c")},
			{"op": "rename", "target": pick("c"), "label": label}, {"op": "deprecate", "target": pick("p")},
			{"op": "deprecate", "target": pick("c")}, {"op": "merge", "source": pick("c"), "target": pick("c")},
			{"op": "set_parent", "target": pick("c"), "parent": pick("c")}, {"op": "lock", "target": pick("c")},
			{"op": "split", "source": pick("c"), "keep_source": true, "into": []any{
				map[string]any{"id": "x" + id, "label": "x" + id}, map[string]any{"id": "y" + id, "label": "y" + id}}},
			{"op": "set_validity", "target": pick("c"), "valid_to": days[r.IntN(4)]}}
		op := all[r.IntN(len(all))]
		if r.IntN(5) == 0 {
			op["effective"] = days[r.IntN(4)]
		}
		ops = append(ops, op)
	}
	return ops
}

// refused says whether an undo was refused because it would break the ontology.
func refused(err error) bool {
	oe, ok := errors.AsType[*OpError](err)
	return ok && oe.Code == "conflict"
}

// TestReadsEqualTheReplay makes random histories and compares reads from memory, from stored copies and from
// nothing with the replay, at random versions, beliefs and days.
func TestReadsEqualTheReplay(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			s, ctx := openStore(t)
			r := rand.New(rand.NewPCG(seed, 1))
			next, versions := 0, []string{"", "0.0.0", "9.9.9"}
			times := []string{"", "2020-01-01", "2099-01-01"}
			days := []string{"", "2025-01-01", "2025-02-01", "2026-03-01", "2026-05-01", "2099-06-01"}
			var sets []string
			for i := range 40 {
				res := must(s.Change(ctx, randomOps(r, &next), []string{"agent", "human", "seed"}[r.IntN(3)], "r", ""))
				if len(res.Applied) > 0 {
					sets = append(sets, res.ChangesetID)
				}
				versions, times = append(versions, res.Version), append(times, bitemporal.Today())
				if i%9 == 8 {
					at := r.IntN(len(sets))
					if _, err := s.Revert(ctx, sets[at], "r", true); err != nil && !refused(err) {
						t.Fatal(err)
					}
					sets = slices.Delete(sets, at, at+1)
				}
				cold := reopened(t, s)
				for range 4 {
					p := bitemporal.Point{TxAt: times[r.IntN(len(times))], ValidAt: days[r.IntN(len(days))]}
					v := versions[r.IntN(len(versions))]
					agree(ctx, t, s, v, p)
					agree(ctx, t, cold, v, p)
				}
				agree(ctx, t, s, "", bitemporal.Point{})
				agree(ctx, t, cold, "", bitemporal.Point{})
			}
		})
	}
}

// TestCopiesAreThinned checks that the newest copy always covers the log, that old ones thin out, and that a new
// process reads old and new versions from them.
func TestCopiesAreThinned(t *testing.T) {
	s, ctx := openStore(t)
	all := syntheticOps(1300)
	for i := range 26 {
		ops := all[i*50 : (i+1)*50]
		if _, failed, _, err := s.ApplyOps(ctx, ops, "agent", "test", ""); err != nil || len(failed) > 0 {
			t.Fatal(err, failed)
		}
	}
	rows := must(s.St.Rows(ctx, snapshots, store.Query{Order: []expr.Order{expr.Asc("seq")}}))
	check(t, len(rows) == 4, "copies of 26 changes", len(rows))
	check(t, store.Int(rows[3], "seq") == must(s.MaxSeq(ctx)), "newest copy", store.Int(rows[3], "seq"))
	cold := reopened(t, s)
	agree(ctx, t, cold, "", bitemporal.Point{})
	agree(ctx, t, cold, "0.16.0", bitemporal.Point{})
	must(s.St.Delete(ctx, snapshots, nil))
	agree(ctx, t, reopened(t, s), "0.16.0", bitemporal.Point{})
}

// TestDaysWithOneKeyReadTheSame makes random histories and compares the ontologies of days that have the same key.
func TestDaysWithOneKeyReadTheSame(t *testing.T) {
	days := []string{"", "2024-12-31", "2025-01-01", "2025-02-01", "2025-06-01", "2026-03-01", "2026-05-01",
		"2026-07-15T00:00:00.000001Z", "2027-01-01", "2098-12-31", "2099-01-01", "2100-01-01"}
	shared := 0
	for seed := range uint64(4) {
		s, ctx := openStore(t)
		r, next := rand.New(rand.NewPCG(seed, 2)), 0
		for range 8 {
			must(s.Change(ctx, randomOps(r, &next), "human", "r", ""))
			first := map[string]*Ontology{}
			for i, key := range must(s.keysOf(ctx, days)) {
				o := must(s.Ontology(store.WithView(ctx, bitemporal.Point{ValidAt: days[i]}), ""))
				if first[key] == nil {
					first[key] = o
					continue
				}
				shared++
				if !sameOntology(first[key], o) {
					t.Fatalf("seed %d: %s reads otherwise than another day with the key %q", seed, days[i], key)
				}
			}
		}
	}
	check(t, shared > 30, "days that share a key", shared)
}

// copies lists the seq and format of the stored copies.
func copies(ctx context.Context, s *Store) [][2]int64 {
	var out [][2]int64
	for _, r := range must(s.St.Rows(ctx, snapshots, store.Query{Order: []expr.Order{expr.Asc("seq")}})) {
		out = append(out, [2]int64{store.Int(r, "seq"), store.Int(r, "format")})
	}
	return out
}

// TestAReaderStoresTheCopyItMissed reads a log whose copies all have an earlier format: the first reader leaves a copy
// that the next one reads, a reader of another day leaves none, and a write removes the rest of the old copies.
func TestAReaderStoresTheCopyItMissed(t *testing.T) {
	s, ctx := openStore(t)
	for _, ops := range [][]Op{baseOps(), syntheticOps(700), {{"op": "add_class", "id": "late", "label": "late"}}} {
		_, _, _, err := s.ApplyOps(ctx, ops, "seed", "test", "")
		check(t, err == nil, "error", err)
	}
	must(s.St.Update(ctx, snapshots, nil, "", store.Row{"format": snapshotFormat - 1, "body": "unreadable"}))
	old, head := copies(ctx, s), must(s.MaxSeq(ctx))
	check(t, len(old) == 3, "copies", old)
	agree(ctx, t, reopened(t, s), "0.1.0", bitemporal.Point{})
	check(t, slices.Equal(copies(ctx, s), old), "copies after a read of an old version", copies(ctx, s))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	old[2] = [2]int64{head, snapshotFormat}
	check(t, slices.Equal(copies(ctx, s), old), "copies after a read", copies(ctx, s))
	st := must(reopened(t, s).stored(ctx, noLimit, bitemporal.Today()))
	check(t, st != nil && st.seq == head, "the next reader's copy", st)
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "later", "label": "later"}}, "seed", "test", ""))
	want := [][2]int64{{head, snapshotFormat}, {head + 1, snapshotFormat}}
	check(t, slices.Equal(copies(ctx, s), want), "copies after a write", copies(ctx, s))
}

// TestACopyIsRenewedOnTheDayOfAPlannedChange reads after a planned change took effect: the copy from before it is
// replaced by one that is right now.
func TestACopyIsRenewedOnTheDayOfAPlannedChange(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	soon := bitemporal.Micros(time.Now().Add(300 * time.Millisecond))
	must(s.Change(ctx, []Op{{"op": "rename", "target": "c_org", "label": "firm", "effective": soon}}, "human", "g", ""))
	before := copies(ctx, s)
	time.Sleep(350 * time.Millisecond)
	stored := func() *state { return must(reopened(t, s).stored(ctx, noLimit, bitemporal.Today())) }
	head := must(s.MaxSeq(ctx))
	st := stored()
	check(t, st == nil || st.seq < head, "the copy from before the day", st)
	must(s.St.Delete(ctx, snapshots, expr.Lt("seq", head)))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	st = stored()
	check(t, st != nil && st.seq == head && st.o.Classes["c_org"].Label == "firm", "the copy after the day", st)
	check(t, copies(ctx, s)[0] == before[len(before)-1], "copies", copies(ctx, s))
}

// TestWritersDoNotLoseEachOther runs writers in two processes at once, with readers: every version holds one change
// set, every read follows the replay, and a reader never goes back in time.
func TestWritersDoNotLoseEachOther(t *testing.T) {
	s, ctx := openStore(t)
	procs := []*Store{s, reopened(t, s)}
	const writers, each = 8, 10
	var writing, reading sync.WaitGroup
	stop := make(chan struct{})
	for w := range writers {
		writing.Go(func() {
			for i := range each {
				id := fmt.Sprintf("c%d_%d", w, i)
				ops := []Op{{"op": "add_class", "id": id, "label": id}}
				if _, failed, _, err := procs[w%2].ApplyOps(ctx, ops, "agent", "w", id); err != nil || len(failed) > 0 {
					t.Error(err, failed)
				}
				if o, err := procs[w%2].Ontology(ctx, ""); err != nil || o.Classes[id] == nil {
					t.Errorf("writer does not read its own write %s: %v", id, err)
				}
			}
		})
	}
	for i := range 4 {
		reading.Go(func() {
			last := int64(0)
			for {
				select {
				case <-stop:
					return
				default:
				}
				o, err := procs[i%2].Ontology(ctx, "")
				if err != nil || o.Seq < last {
					t.Errorf("read %v after %d: %v", o, last, err)
					return
				}
				last = o.Seq
			}
		})
	}
	writing.Wait()
	close(stop)
	reading.Wait()
	vs := must(s.Versions(ctx))
	check(t, len(vs) == writers*each, "versions", len(vs))
	for _, p := range procs {
		o := must(p.Ontology(ctx, ""))
		check(t, len(o.Classes) == writers*each, "classes", len(o.Classes))
		agree(ctx, t, p, "", bitemporal.Point{})
	}
}

// TestFailedWritesLeaveNothing fails a transaction after its ops were read back, and replaces the log under a
// process that has read it.
func TestFailedWritesLeaveNothing(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	errBoom := errors.New("boom")
	err := s.exclusive(ctx, func(ctx context.Context) error {
		must(s.Change(ctx, []Op{{"op": "add_class", "id": "ghost", "label": "ghost"}}, "agent", "test", ""))
		check(t, must(s.Ontology(ctx, "")).Classes["ghost"] != nil, "own write", nil)
		return errBoom
	})
	check(t, errors.Is(err, errBoom), "error", err)
	check(t, must(s.Ontology(ctx, "")).Classes["ghost"] == nil, "ghost after the rollback", nil)
	agree(ctx, t, s, "", bitemporal.Point{})
	log := must(s.tboxLog(ctx, nil))
	must(s.St.Delete(ctx, OpLog, nil))
	agree(ctx, t, s, "", bitemporal.Point{})
	for _, r := range log {
		r["changeset_id"] = "cha_other"
	}
	if err := s.St.InsertMany(ctx, OpLog, log[:3]); err != nil {
		t.Fatal(err)
	}
	agree(ctx, t, s, "", bitemporal.Point{})
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
	must(s.Change(ctx, []Op{{"op": "add_class", "id": "after", "label": "after"}}, "agent", "test", ""))
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestClocksThatDisagree reads a past belief when an op with a later time comes before one with an earlier time.
func TestClocksThatDisagree(t *testing.T) {
	s, ctx := openStore(t)
	for i, at := range []string{"2026-01-01", "2026-01-03", "2026-01-02", "2026-01-04"} {
		id := fmt.Sprintf("c%d", i)
		row := store.Row{"op": Op{"op": "add_class", "id": id, "label": id}, "author_kind": "agent",
			"version": fmt.Sprintf("0.%d.0", i+1), "created_at": at + "T00:00:00.000000+00:00"}
		if err := s.St.InsertMany(ctx, OpLog, []store.Row{row}); err != nil {
			t.Fatal(err)
		}
	}
	for _, day := range []string{"2026-01-01", "2026-01-02", "2026-01-03", "2026-01-04", "2026-01-05"} {
		for _, v := range []string{"", "0.2.0", "0.3.0"} {
			agree(ctx, t, s, v, bitemporal.Point{TxAt: day + "T12:00:00.000000+00:00"})
		}
	}
}

// TestChangesTakeEffectWhileServing reads across the moment a planned change takes effect.
func TestChangesTakeEffectWhileServing(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	soon := bitemporal.Micros(time.Now().Add(300 * time.Millisecond))
	must(s.Change(ctx, []Op{{"op": "rename", "target": "c_org", "label": "firm", "effective": soon}}, "human", "g", ""))
	check(t, must(s.Ontology(ctx, "")).Classes["c_org"].Label != "firm", "label before the day", nil)
	time.Sleep(350 * time.Millisecond)
	check(t, must(s.Ontology(ctx, "")).Classes["c_org"].Label == "firm", "label after the day", nil)
	agree(ctx, t, reopened(t, s), "", bitemporal.Point{})
}

// TestSharedOntologyRefusesOps checks that an ontology others read cannot be changed by mistake.
func TestSharedOntologyRefusesOps(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, baseOps(), "seed", "test", ""))
	o, op := must(s.Ontology(ctx, "")), Op{"op": "add_class", "id": "n", "label": "n"}
	_, err := o.Apply(op, "agent")
	check(t, errors.Is(err, errShared), "error", err)
	_, err = o.Copy().Apply(op, "agent")
	check(t, err == nil, "op on a copy", err)
}

// TestCacheStaysWithinItsLimit fills a small cache from many scopes.
func TestCacheStaysWithinItsLimit(t *testing.T) {
	c := newStateCache(10)
	for i := range int64(20) {
		st := emptyState()
		st.seq = i + 1
		c.put(scope.Scope{Tenant: fmt.Sprint(i % 5), Namespace: "n"}, st, "2026-01-01", i%2 == 0)
	}
	check(t, c.size <= 10 && c.order.Len() == c.size, "states kept", c.size)
	total := 0
	for _, els := range c.scopes {
		total += len(els)
	}
	check(t, total == c.order.Len(), "scopes agree with the order", total)
	check(t, c.best(scope.Scope{Tenant: "4", Namespace: "n"}, noLimit, "2026-01-01").seq == 20, "newest", nil)
}
