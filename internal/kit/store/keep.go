// Keeping what a request changed, so that it can be shown before it is done and taken back after. A Record lists every
// versioned thing that was changed under its context, with the versions that were open before and those it wrote. Try
// does something and takes it back at once. Restore puts one thing back as it was.

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Kept is one thing that was changed: its state before and after, nil where there was none, the versions that were open
// before and the ones that were written.
type Kept struct {
	Schema string         `json:"schema"`
	Kind   string         `json:"kind"`
	ID     string         `json:"id"`
	Was    []string       `json:"was"`
	Own    []string       `json:"own"`
	Gone   bool           `json:"gone,omitempty"`
	Old    map[string]any `json:"-"`
	New    map[string]any `json:"-"`
	// From and To are the days the thing holds in the world, before and after.
	From [2]string `json:"-"`
	To   [2]string `json:"-"`
	in   scope.Scope
}

// FieldsChanged lists the fields of a thing that a change gave another value, and the days it holds under "valid".
func FieldsChanged(k Kept) map[string]any {
	out := changedFields(k.Old, k.New)
	if k.From != k.To && k.To != [2]string{} {
		out["valid"] = bitemporal.Change{From: []any{loose.NilIfBlank(k.From[0]), loose.NilIfBlank(k.From[1])},
			To: []any{loose.NilIfBlank(k.To[0]), loose.NilIfBlank(k.To[1])}}
	}
	return out
}

// Record is what was changed under a context.
type Record struct {
	mu   sync.Mutex
	list []*Kept
	at   map[keptKey]*Kept
}

// keptKey is a thing of one scope.
type keptKey struct {
	schema, kind, id string
	in               scope.Scope
}

type recordKey struct{}

// Keeping returns a context that keeps a record of what is changed under it. A transaction that fails leaves nothing
// in it.
func Keeping(ctx context.Context) (context.Context, *Record) {
	r := &Record{at: map[keptKey]*Kept{}}
	return context.WithValue(ctx, recordKey{}, r), r
}

// Changes lists what was changed, in the order it was first touched. What ended as it was is left out.
func (r *Record) Changes() []Kept {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Kept, 0, len(r.list))
	for _, k := range r.list {
		if len(k.Was) > 0 || !k.Gone {
			out = append(out, *k)
		}
	}
	return out
}

// add merges what one transaction changed.
func (r *Record) add(ks []*Kept) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range ks {
		key := keptKey{k.Schema, k.Kind, k.ID, k.in}
		had := r.at[key]
		if had == nil {
			r.at[key] = k
			r.list = append(r.list, k)
			continue
		}
		had.Own = append(had.Own, k.Own...)
		had.New, had.Gone, had.To = k.New, k.Gone, k.To
	}
}

// keep notes what an emitter does to one thing.
func (e *emitter) keep(ctx context.Context, it Item, mine []Row, wrote []Row) {
	if ctx.Value(recordKey{}) == nil {
		return
	}
	k := &Kept{Schema: e.s.db.Schema(), Kind: e.kind, ID: it.ID, New: it.Data, Gone: it.Data == nil, in: e.s.scope}
	for _, o := range mine {
		k.Was = append(k.Was, Str(o, "vid"))
	}
	if o := pickOpen(mine, e.at); o != nil {
		k.Old, k.From = Map(o, "data"), [2]string{Str(o, "valid_from"), Str(o, "valid_to")}
	}
	for _, w := range wrote {
		k.Own = append(k.Own, Str(w, "vid"))
		k.To = [2]string{Str(w, "valid_from"), Str(w, "valid_to")}
	}
	g := e.s.group(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.kept = append(g.kept, k)
}

// keepAll adds what a transaction changed to the record of a context.
func (g *group) keepAll(ctx context.Context) {
	r, _ := ctx.Value(recordKey{}).(*Record)
	if r == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	r.add(g.kept)
	g.kept = nil
}

// KeptSoFar lists what was changed under a context that keeps a record, with what the open transaction changed until
// now. It is for a transaction that writes down its own changes, and fails as a whole.
func (s *Store) KeptSoFar(ctx context.Context) []Kept {
	r, _ := ctx.Value(recordKey{}).(*Record)
	if r == nil {
		return nil
	}
	if g := s.group(ctx); g != nil {
		g.keepAll(ctx)
	}
	return r.Changes()
}

// errTried takes a tried transaction back.
var errTried = errors.New("tried, and taken back")

// Try runs fn in one transaction, puts what it changed in the record of the context and takes all of it back. What fn
// asks other systems for, such as a job, is not taken back, so fn must not do that.
func (s *Store) Try(ctx context.Context, fn func(ctx context.Context) error) error {
	err := s.tx(ctx, func(ctx context.Context, _ db.Tx) error {
		if err := fn(ctx); err != nil {
			return err
		}
		s.group(ctx).keepAll(ctx)
		return errTried
	})
	if errors.Is(err, errTried) {
		return nil
	}
	return err
}

// MovedOn is a thing that somebody changed after the change that is to be taken back. When UsedBy is set nobody changed
// it, and it is what came to need the thing since.
type MovedOn struct {
	Kind, ID, By, UsedBy string
}

// Error says who changed it, or what needs it.
func (m *MovedOn) Error() string {
	if m.UsedBy != "" {
		return fmt.Sprintf("%s is in use by %s", m.ID, m.UsedBy)
	}
	return fmt.Sprintf("%s %s was changed again later, by %s", m.Kind, m.ID, m.By)
}

// Unwrap is the kind of refusal it is.
func (m *MovedOn) Unwrap() error { return fault.ErrConflict }

// Restore puts a thing back as it was before a change: the versions that were open then are believed again, and its row
// says what they say. Nothing is lost, as with every write. It returns MovedOn when somebody else changed the thing
// since, unless force is set.
func (s *Store) Restore(ctx context.Context, k Kept, force bool) error {
	if err := writable(ctx); err != nil {
		return err
	}
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		found, err := s.openVersions(ctx, tx, k.Kind, []string{k.ID})
		if err != nil {
			return err
		}
		opens := found[k.ID]
		known, err := tx.Select(ctx, Versions.Spec(), Query{Where: expr.In("vid", append(slices.Clone(k.Was),
			k.Own...)...)})
		if err != nil {
			return err
		}
		if by := changedSince(k, opens, known); by != "" && !force {
			return &MovedOn{Kind: k.Kind, ID: k.ID, By: by}
		}
		was := slices.DeleteFunc(known, func(v Row) bool { return !slices.Contains(k.Was, Str(v, "vid")) })
		slices.SortFunc(was, func(a, b Row) int {
			return cmp.Compare(bitemporal.Lo(Str(a, "valid_from")), bitemporal.Lo(Str(b, "valid_from")))
		})
		return s.putBack(ctx, tx, k, opens, was)
	})
}

// changedSince names who changed a thing after a change, empty when nobody did. known are the versions the change
// replaced and wrote. One that says the same as such a version is no change: somebody undid what came after.
func changedSince(k Kept, opens, known []Row) string {
	mine := k.Gone
	for _, o := range opens {
		i := slices.IndexFunc(known, func(v Row) bool {
			return Str(v, "valid_from") == Str(o, "valid_from") && Str(v, "valid_to") == Str(o, "valid_to") &&
				reflect.DeepEqual(v["data"], o["data"])
		})
		if i >= 0 {
			mine = mine || slices.Contains(k.Own, Str(known[i], "vid"))
		} else {
			if by := Str(o, "author"); by != "" {
				return by
			}
			return "somebody"
		}
	}
	if !mine {
		return "somebody"
	}
	return ""
}

// putBack writes the versions and the row of Restore.
func (s *Store) putBack(ctx context.Context, tx db.Tx, k Kept, opens, was []Row) error {
	at, err := s.tick(ctx, tx, k.Kind, []string{k.ID})
	if err != nil {
		return err
	}
	e := emitter{s: s, kind: k.Kind, tx: at, actor: actorOf(ctx), at: bitemporal.Today()}
	for _, o := range opens {
		if !slices.Contains(k.Was, Str(o, "vid")) {
			e.close = append(e.close, Str(o, "vid"))
		}
	}
	last := pickOpen(opens, e.at)
	it := Item{ID: k.ID}
	for _, w := range was {
		it.Data = Map(w, "data")
		if Str(w, "tx_to") != "" {
			e.newVersion(ctx, k.ID, it.Data, Str(w, "valid_from"), Str(w, "valid_to"), last)
		}
	}
	s.noteChanges(ctx, k.Kind, []Item{it}, map[string][]Row{k.ID: opens})
	e.keep(ctx, it, opens, e.add)
	if err := s.putRow(ctx, tx, s.tables[k.Kind], k.ID, it.Data); err != nil {
		return err
	}
	return e.flush(ctx, tx)
}

// putRow makes the row of a thing say what a version says, or takes it out when there is none. What versions leave out,
// such as the hash of a token, stays as the row has it.
func (s *Store) putRow(ctx context.Context, tx db.Tx, t *Table, id string, data map[string]any) error {
	if t == nil {
		return nil
	}
	is := expr.Eq(t.KeyCol(), id)
	if data == nil {
		_, err := tx.Delete(ctx, t.Spec(), is)
		return err
	}
	row := Copy(data)
	if err := s.hydrate(ctx, t, []Row{row}); err != nil {
		return err
	}
	vals := Row{}
	for _, c := range t.Columns {
		if v, ok := row[c.Name]; ok && c.Name != t.KeyCol() {
			vals[c.Name] = v
		}
	}
	got, err := tx.Update(ctx, t.Spec(), is, vals)
	if err != nil || len(got) > 0 {
		return err
	}
	vals[t.KeyCol()] = data[t.KeyCol()]
	cols := make([]string, 0, len(vals))
	for _, c := range t.names() {
		if _, ok := vals[c]; ok {
			cols = append(cols, c)
		}
	}
	_, err = tx.Insert(ctx, t.Spec(), cols, []Row{vals})
	return err
}
