// Reading a version without replaying the op log: from the state in memory, else from a stored copy, then only the
// ops after it. And writing: one writer per scope at a time, each storing the whole new ontology with its change.

package registry

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// snapshotFormat is raised when folding or the body changes, so that copies made before are ignored.
	snapshotFormat int64 = 3
	// anchorEvery is the least number of ops between two copies that are kept.
	anchorEvery = 500
	// lockOps is the lock that writers of a scope's log hold.
	lockOps = "oplog"
)

// snapshots holds folded copies of the ontology. It is derived from the log.
var snapshots = &store.Table{Name: "ontology_snapshots", Key: "seq", Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "format", store.Integer, "version", store.Text, "stamp", store.Text, "anchor", store.Boolean,
	"since", store.Integer, "holds_from", store.Text, "holds_to", store.Text,
	"body", store.Text)}

// body is an ontology as a copy stores it: elements in the order they were added, which ToDict does not keep.
type body struct {
	Classes    []*ClassDef    `json:"classes"`
	Properties []*PropertyDef `json:"properties"`
}

// writing is what the one writer of a scope leaves for the cache once its transaction has committed.
type writing struct {
	states *stateCache
	scope  scope.Scope
	made   []madeState
}

// madeState is a state a writer read or made, and the day it was for.
type madeState struct {
	st  *state
	day string
}

// best is the state of the writer's own that covers most of the log up to limit and holds for a day, or nil.
func (w *writing) best(limit int64, day string) *state {
	var found *state
	for _, m := range w.made {
		if m.st.seq <= limit && m.st.holds(day) && (found == nil || m.st.seq > found.seq) {
			found = m.st
		}
	}
	return found
}

// keep replaces the writer's state for a day by a newer one.
func (w *writing) keep(st *state, day string) {
	w.made = slices.DeleteFunc(w.made, func(m madeState) bool { return m.st == st || m.st.holds(day) })
	w.made = append(w.made, madeState{st, day})
}

type writingKey struct{}

// writer returns the writing a context is part of, nil when it is not in one of this scope.
func (s *Store) writer(ctx context.Context) *writing {
	w, _ := ctx.Value(writingKey{}).(*writing)
	if w == nil || w.states != s.states || w.scope != s.St.Scope() {
		return nil
	}
	return w
}

// exclusive runs fn in one transaction as the only writer of the scope's log, so that ops are numbered in the order
// they commit and a reader that has seen an op has seen every op before it. Writers of one process wait for each
// other before they take a connection.
func (s *Store) exclusive(ctx context.Context, fn func(ctx context.Context) error) error {
	if s.writer(ctx) != nil {
		return fn(ctx)
	}
	done, err := s.states.take(ctx, "write "+s.St.Scope().Key())
	if err != nil {
		return err
	}
	defer done()
	w := &writing{states: s.states, scope: s.St.Scope()}
	err = s.St.Exclusive(ctx, lockOps, func(ctx context.Context) error {
		return fn(context.WithValue(ctx, writingKey{}, w))
	})
	if err != nil {
		return err
	}
	for _, m := range w.made {
		s.states.put(w.scope, m.st, m.day, true)
	}
	return nil
}

// stateOf returns the state of a version (the latest when empty) as believed at txAt (now when empty), for a day.
func (s *Store) stateOf(ctx context.Context, version, txAt, day string) (*state, error) {
	limit, ordered, err := s.believed(ctx, txAt)
	if err != nil {
		return nil, err
	}
	if !ordered {
		return s.replay(ctx, version, txAt, day)
	}
	if version != "" {
		end, err := s.endOf(ctx, version, limit)
		if err != nil {
			return nil, err
		}
		limit = min(limit, end)
	}
	return s.stateAt(ctx, limit, day)
}

// believed returns the last op recorded by txAt. It is not ordered when ops recorded later come before it in the
// log, as clocks that disagree can cause. Then what was believed is not a stretch from the start of the log.
func (s *Store) believed(ctx context.Context, txAt string) (limit int64, ordered bool, err error) {
	if txAt == "" {
		return noLimit, true, nil
	}
	last, err := s.edge(ctx, "max", expr.Le("created_at", txAt))
	if err != nil {
		return 0, false, err
	}
	first, err := s.edge(ctx, "min", expr.Gt("created_at", txAt))
	return last, first == 0 || last < first, err
}

// edge returns the lowest or highest seq of the matching TBox ops, 0 when there are none.
func (s *Store) edge(ctx context.Context, fn string, where expr.Expr) (int64, error) {
	got, err := s.St.Aggregate(ctx, OpLog, expr.And(expr.Eq("layer", "tbox"), where), store.Agg{Fn: fn, Col: "seq"})
	if err != nil || len(got) == 0 {
		return 0, err
	}
	return store.Int(store.Row{"v": got[0]}, "v"), nil
}

// endOf returns a seq that covers a version's ops and none of the next version's.
func (s *Store) endOf(ctx context.Context, version string, limit int64) (int64, error) {
	first, err := s.edge(ctx, "min", expr.Eq("version", version))
	if err != nil {
		return 0, err
	}
	if first == 0 || first > limit {
		return 0, &KeyError{Key: "unknown ontology version " + version}
	}
	next, err := s.St.Rows(ctx, OpLog, store.Query{Where: expr.And(expr.Eq("layer", "tbox"), expr.Gt("seq", first),
		expr.Ne("version", version)), Order: []expr.Order{expr.Asc("seq")}, Limit: 1, Cols: []string{"seq"}})
	if err != nil || len(next) == 0 {
		return noLimit, err
	}
	return store.Int(next[0], "seq") - 1, nil
}

// replay folds the ops recorded by txAt from the start.
func (s *Store) replay(ctx context.Context, version, txAt, day string) (*state, error) {
	log, err := s.tboxLog(ctx, expr.Le("created_at", txAt))
	if err != nil {
		return nil, err
	}
	o, found, err := foldLog(log, version, day)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &KeyError{Key: "unknown ontology version " + version}
	}
	return &state{o: o}, nil
}

// after returns the ops that follow a state up to limit. It is false when the op the state ends with is not in the
// log, because the log was replaced or the transaction the state was read in did not commit.
func (s *Store) after(ctx context.Context, st *state, limit int64) ([]store.Row, bool, error) {
	where := expr.And(expr.Eq("layer", "tbox"), expr.Ge("seq", st.seq))
	if limit != noLimit {
		where = expr.And(where, expr.Le("seq", limit))
	}
	rows, err := s.St.Rows(ctx, OpLog, store.Query{Where: where, Order: []expr.Order{expr.Asc("seq")},
		Cols: []string{"seq", "op", "author_kind", "version", "changeset_id", "created_at"}})
	if err != nil || st.seq == 0 {
		return rows, true, err
	}
	if len(rows) == 0 || store.Int(rows[0], "seq") != st.seq || stampOf(rows[0]) != st.stamp {
		return nil, false, nil
	}
	return rows[1:], true, nil
}

// stateAt returns the state that covers the log up to limit, for a day. The usual read finds it in memory and asks
// the log only whether there is anything newer. Otherwise one reader of the scope brings the state up to date and
// those who came meanwhile share the result.
func (s *Store) stateAt(ctx context.Context, limit int64, day string) (*state, error) {
	if w := s.writer(ctx); w != nil {
		return s.writerState(ctx, w, limit, day)
	}
	sc := s.St.Scope()
	st, seen, err := s.look(ctx, limit, day)
	if st != nil || err != nil {
		return st, err
	}
	done, err := s.states.take(ctx, "read "+sc.Key())
	if err != nil {
		return nil, err
	}
	defer done()
	if st := s.states.best(sc, limit, day); st != nil && st.seq >= seen {
		return st, nil
	}
	if st, err = s.load(ctx, s.states.best(sc, limit, day), limit, day); err != nil {
		return nil, err
	}
	s.states.put(sc, st, day, limit == noLimit)
	return st, nil
}

// look returns the state in memory when it covers the log up to limit, else nil and the last op there is.
func (s *Store) look(ctx context.Context, limit int64, day string) (*state, int64, error) {
	st := s.states.best(s.St.Scope(), limit, day)
	if st != nil {
		rows, ok, err := s.after(ctx, st, limit)
		if err != nil || ok && len(rows) == 0 {
			return st, 0, err
		}
		if ok {
			return nil, store.Int(rows[len(rows)-1], "seq"), nil
		}
		s.states.drop(s.St.Scope(), st)
	}
	seen, err := s.edge(ctx, "max", expr.Le("seq", limit))
	return nil, seen, err
}

// writerState is stateAt inside a writer's transaction, which sees ops that nobody else does: the state goes to the
// cache only when the transaction commits.
func (s *Store) writerState(ctx context.Context, w *writing, limit int64, day string) (*state, error) {
	base := w.best(limit, day)
	if base == nil {
		base = s.states.best(w.scope, limit, day)
	}
	st, err := s.load(ctx, base, limit, day)
	if err == nil && limit == noLimit {
		w.keep(st, day)
	}
	return st, err
}

// load makes the state that covers the log up to limit from a state in memory (nil for none), else the nearest
// stored copy, else from nothing.
func (s *Store) load(ctx context.Context, base *state, limit int64, day string) (*state, error) {
	if base != nil {
		if rows, ok, err := s.after(ctx, base, limit); err != nil || ok {
			return advanced(base, rows, day, err)
		}
	}
	st, err := s.stored(ctx, limit, day)
	if err != nil {
		return nil, err
	}
	if st != nil {
		if rows, ok, err := s.after(ctx, st, limit); err != nil || ok {
			return advanced(st, rows, day, err)
		}
	}
	rows, _, err := s.after(ctx, emptyState(), limit)
	if st, err = advanced(emptyState(), rows, day, err); err != nil {
		return nil, err
	}
	if limit == noLimit && s.writer(ctx) == nil {
		s.keepReplayed(ctx, st, rows)
	}
	return st, nil
}

// keysOf gives each of some days a key: two days with one key have the same ontology, as Ontology reads it for a valid
// time. An empty day is a read of now, which shows elements that no longer apply otherwise than a read for a valid
// time, so it has a key of its own.
func (s *Store) keysOf(ctx context.Context, days []string) ([]string, error) {
	keys := make([]string, len(days))
	var st *state
	for i, day := range days {
		if day == "" {
			keys[i] = "now"
			continue
		}
		day = instant(day)
		if st == nil || !st.holds(day) {
			var err error
			if st, err = s.stateAt(ctx, noLimit, day); err != nil {
				return nil, err
			}
		}
		from, to := st.around(day)
		keys[i] = from + " " + to
	}
	return keys, nil
}

// keepReplayed stores the copy that a reader missed, so that the next one need not replay the whole log too. That is so
// after snapshotFormat was raised, and once a planned change has taken effect, until the next write. A state for
// another day than today is not stored, there is one copy for an op. The copy only saves time, so the read goes on
// when it cannot be stored. It takes no lock: another process may have stored the same copy meanwhile, and one that a
// writer has passed goes with the next write.
func (s *Store) keepReplayed(ctx context.Context, st *state, rows []store.Row) {
	if st.seq == 0 || !st.holds(bitemporal.Today()) {
		return
	}
	err := s.St.InTx(ctx, func(ctx context.Context) error {
		row, err := s.copyOf(ctx, st, func(seq int64) int {
			return len(slices.DeleteFunc(slices.Clone(rows), func(r store.Row) bool {
				return store.Int(r, "seq") <= seq
			}))
		})
		if err != nil {
			return err
		}
		if _, err := s.St.Delete(ctx, snapshots, expr.And(expr.Eq("seq", st.seq),
			expr.Le("format", snapshotFormat))); err != nil {
			return err
		}
		return s.St.InsertMany(ctx, snapshots, []store.Row{row})
	})
	if err != nil && !errors.Is(err, db.ErrDuplicate) && ctx.Err() == nil {
		slog.WarnContext(ctx, "the ontology copy of a read was not stored", "scope", s.St.Scope().Key(), "error", err)
	}
}

// advanced is advance for rows that may have failed to load.
func advanced(st *state, rows []store.Row, day string, err error) (*state, error) {
	if err != nil {
		return nil, err
	}
	return st.advance(rows, day)
}

// errGone is a copy that was thinned out or replaced between finding and reading it.
var errGone = errors.New("the ontology copy is gone")

// stored reads the newest stored copy that covers no more than limit and holds for a day, nil when there is none.
func (s *Store) stored(ctx context.Context, limit int64, day string) (*state, error) {
	for range 3 {
		st, err := s.newestCopy(ctx, limit, day)
		if !errors.Is(err, errGone) {
			return st, err
		}
	}
	return nil, nil
}

// newestCopy finds the copy for stored by its columns, then reads its body.
func (s *Store) newestCopy(ctx context.Context, limit int64, day string) (*state, error) {
	metas, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Le("seq", limit),
		expr.Eq("format", snapshotFormat)), Order: []expr.Order{expr.Desc("seq")},
		Cols: []string{"seq", "version", "stamp", "holds_from", "holds_to"}})
	if err != nil {
		return nil, err
	}
	for _, m := range metas {
		st := &state{seq: store.Int(m, "seq"), stamp: store.Str(m, "stamp"),
			from: store.Str(m, "holds_from"), to: store.Str(m, "holds_to")}
		if !st.holds(day) {
			continue
		}
		rows, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Eq("seq", st.seq),
			expr.Eq("format", snapshotFormat), expr.Eq("stamp", st.stamp), expr.Eq("holds_from", st.from),
			expr.Eq("holds_to", st.to)), Cols: []string{"body"}})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, errGone
		}
		st.o, err = readBody(store.Str(rows[0], "body"), store.Str(m, "version"), st.seq)
		return st, err
	}
	return nil, nil
}

// readBody reads the ontology of a copy.
func readBody(text, version string, seq int64) (*Ontology, error) {
	var b body
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		return nil, err
	}
	o := New()
	for _, c := range b.Classes {
		c.normalize()
		o.setClass(c)
	}
	for _, p := range b.Properties {
		p.normalize()
		o.setProperty(p)
	}
	var err error
	o.Version, err = parseVersion(version)
	o.Seq = seq
	return o, err
}

// writeSnapshot stores the whole ontology as it is after a run of ops, in the run's transaction. The copy before it
// goes, unless it is an anchor: anchors are spaced so that all copies together grow with the log, not with its
// square, and a read of an old version replays a bounded stretch. Copies of an earlier format go too, since
// nobody reads them.
func (s *Store) writeSnapshot(ctx context.Context, ops int) error {
	st, err := s.stateAt(ctx, noLimit, bitemporal.Today())
	if err != nil {
		return err
	}
	row, err := s.copyOf(ctx, st, func(int64) int { return ops })
	if err != nil {
		return err
	}
	if _, err := s.St.Delete(ctx, snapshots, expr.Or(expr.Eq("anchor", false), expr.Ge("seq", st.seq),
		expr.Lt("format", snapshotFormat))); err != nil {
		return err
	}
	return s.St.InsertMany(ctx, snapshots, []store.Row{row})
}

// copyOf makes the row of a state. It is an anchor when enough ops passed since the last one. opsAfter counts the ops
// after the copy before it.
func (s *Store) copyOf(ctx context.Context, st *state, opsAfter func(seq int64) int) (store.Row, error) {
	prev, err := s.St.Rows(ctx, snapshots, store.Query{Where: expr.And(expr.Lt("seq", st.seq),
		expr.Eq("format", snapshotFormat)), Order: []expr.Order{expr.Desc("seq")}, Limit: 1,
		Cols: []string{"seq", "anchor", "since"}})
	if err != nil {
		return nil, err
	}
	since, anchor := 0, true
	if len(prev) > 0 {
		if !store.Bool(prev[0], "anchor") {
			since = int(store.Int(prev[0], "since"))
		}
		since += opsAfter(store.Int(prev[0], "seq"))
		anchor = since >= max(anchorEvery, weight(st)/2)
	}
	text, err := json.Marshal(body{Classes: st.o.ClassList(), Properties: st.o.PropertyList()})
	return store.Row{"seq": st.seq, "format": snapshotFormat, "version": st.o.VersionString(), "stamp": st.stamp,
		"anchor": anchor, "since": since, "holds_from": st.from, "holds_to": st.to, "body": string(text)}, err
}
