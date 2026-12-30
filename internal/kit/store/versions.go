// Appending versions. A plain change is a correction: the open version is closed at the transaction time and the
// new state takes over its valid interval. With an effective day the change happened in the world: the open
// version is replaced by two, the old state up to that day and the new state from it, both believed from now on.
// A thing can therefore have several open versions, whose valid intervals never overlap.

package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Item is one change to append: the id of a thing, its new state (nil for a removal) and its valid interval. An
// interval nobody stated (noStart, noEnd) is the one the thing has already.
type Item struct {
	ID        string
	Data      map[string]any
	ValidFrom string
	ValidTo   string
	noStart   bool
	noEnd     bool
}

// over fills in the interval that nobody stated from the open version the change applies to, if there is one.
func (it Item) over(o Row) Item {
	if o != nil && it.noStart {
		it.ValidFrom = Str(o, "valid_from")
	}
	if o != nil && it.noEnd {
		it.ValidTo = Str(o, "valid_to")
	}
	return it
}

// clean is the state of a row as a version stores it: dropped columns left out, hashed columns replaced by the
// hash of their text (the text goes to blobs), and every value rounded through JSON.
func clean(t *Table, r Row, blobs map[string]string) map[string]any {
	d := map[string]any{}
	for k, v := range r {
		if k == "tenant" || k == "namespace" || slices.Contains(t.Dropped, k) {
			continue
		}
		d[k] = v
	}
	for _, col := range t.Hashed {
		v, ok := d[col].(string)
		delete(d, col)
		if !ok {
			d[col+"_sha"] = nil
			continue
		}
		sum := sha256.Sum256([]byte(v))
		h := hex.EncodeToString(sum[:])
		d[col+"_sha"] = h
		if blobs != nil {
			blobs[h] = v
		}
	}
	m, _ := Normalize(d).(map[string]any)
	return m
}

// record appends versions for rows written to a table and for keys removed from it. fresh skips the lookup of open
// versions, for things that are new.
func (s *Store) record(ctx context.Context, tx db.Tx, t *Table, after []Row, gone []string, fresh bool,
	effective string) error {
	ids := append(make([]string, 0, len(after)+len(gone)), gone...)
	for _, r := range after {
		ids = append(ids, toString(r[t.KeyCol()]))
	}
	opens := map[string][]Row{}
	if !fresh {
		var err error
		if opens, err = s.openVersions(ctx, tx, t.Name, ids); err != nil {
			return err
		}
	}
	at, err := s.tick(ctx, tx, t.Name, ids)
	if err != nil {
		return err
	}
	text := map[string]string{}
	items := make([]Item, 0, len(after)+len(gone))
	for _, r := range after {
		from, to := s.validOf(ctx, t, r, at)
		noStart := from == at && !t.Has("valid_from")
		items = append(items, Item{ID: toString(r[t.KeyCol()]), Data: clean(t, r, text), ValidFrom: from, ValidTo: to,
			noStart: noStart, noEnd: noStart && t.ValidOf == nil})
	}
	for _, g := range gone {
		items = append(items, Item{ID: g})
	}
	if err := s.saveBlobs(ctx, tx, text); err != nil {
		return err
	}
	return s.emit(ctx, tx, t.Name, items, opens, at, effective)
}

// validOf is the valid interval of a row: its own valid_from and valid_to, the table's rule, or from the moment
// it was made.
func (s *Store) validOf(ctx context.Context, t *Table, r Row, tx string) (string, string) {
	if t.Has("valid_from") {
		return Str(r, "valid_from"), Str(r, "valid_to")
	}
	if t.ValidOf != nil {
		return t.ValidOf(ctx, s, r, tx)
	}
	for _, k := range []string{"at", "created_at"} {
		if v := Str(r, k); v != "" {
			return v, ""
		}
	}
	return tx, ""
}

// saveBlobs stores text by its hash, once.
func (s *Store) saveBlobs(ctx context.Context, tx db.Tx, text map[string]string) error {
	rows := make([]Row, 0, len(text))
	for _, h := range basic.SortedKeys(text) {
		rows = append(rows, Row{"sha": h, "text": text[h]})
	}
	_, err := tx.InsertNew(ctx, Blobs.Spec(), Blobs.names(), rows)
	return err
}

// Emit appends versions of one kind of thing at transaction time txAt (a new tick when empty), for things that have
// no table of their own. A time other than TxOf is outside the promise of Settled, as Backdated is.
func (s *Store) Emit(ctx context.Context, kind string, items []Item, txAt, effective string) error {
	if len(items) == 0 {
		return nil
	}
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.ID
		}
		opens, err := s.openVersions(ctx, tx, kind, ids)
		if err != nil {
			return err
		}
		at, err := s.tick(ctx, tx, kind, ids)
		if err != nil {
			return err
		}
		if txAt != "" && txAt != at && !s.gave(ctx, txAt) {
			s.given(ctx, txAt)
			at = txAt
		}
		return s.emit(ctx, tx, kind, items, opens, at, effective)
	})
}

// emit appends versions in a transaction, in place of the open ones.
func (s *Store) emit(ctx context.Context, tx db.Tx, kind string, items []Item, opens map[string][]Row,
	txAt, effective string) error {
	s.noteChanges(ctx, kind, items, opens)
	e := emitter{s: s, kind: kind, tx: txAt, actor: actorOf(ctx), effective: effective, at: effective}
	if e.at == "" {
		e.at = bitemporal.Today()
	}
	for _, it := range items {
		added, closed := len(e.add), len(e.close)
		if err := e.item(ctx, tx, it, opens[it.ID]); err != nil {
			return err
		}
		if len(e.add) > added || len(e.close) > closed || same(opens[it.ID], e.tx) {
			e.keep(ctx, it, opens[it.ID], e.add[added:])
		}
	}
	return e.flush(ctx, tx)
}

// same tells whether a version of a thing began at a time, so that a write at that time changes it in place.
func same(mine []Row, tx string) bool {
	return slices.ContainsFunc(mine, func(o Row) bool { return Str(o, "tx_from") == tx })
}

// openVersions returns the open versions of the things being changed.
func (s *Store) openVersions(ctx context.Context, tx db.Tx, kind string, ids []string) (map[string][]Row, error) {
	out := map[string][]Row{}
	for start := 0; start < len(ids); start += 400 {
		w := expr.And(expr.Eq("kind", kind), expr.In("id", ids[start:min(len(ids), start+400)]...),
			expr.IsNull("tx_to"))
		got, err := tx.Select(ctx, Versions.Spec(), Query{Where: w})
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out[Str(r, "id")] = append(out[Str(r, "id")], r)
		}
	}
	return out, nil
}

type emitter struct {
	s         *Store
	kind      string
	tx        string
	at        string
	effective string
	actor     *Actor
	close     []string
	add       []Row
}

// item decides what one change does to the open versions of its thing.
func (e *emitter) item(ctx context.Context, tx db.Tx, it Item, mine []Row) error {
	if it.Data == nil {
		for _, o := range mine {
			e.close = append(e.close, Str(o, "vid"))
		}
		return nil
	}
	o := pickOpen(mine, e.at)
	it = it.over(o)
	if o == nil {
		e.newVersion(ctx, it.ID, it.Data, it.ValidFrom, it.ValidTo, nil)
		return nil
	}
	if reflect.DeepEqual(Map(o, "data"), it.Data) &&
		(e.effective != "" || (Str(o, "valid_from") == it.ValidFrom && Str(o, "valid_to") == it.ValidTo)) {
		return nil
	}
	if e.effective != "" && bitemporal.Lo(Str(o, "valid_from")) < e.effective &&
		e.effective < bitemporal.Hi(Str(o, "valid_to")) {
		e.split(ctx, it, o)
		return nil
	}
	if Str(o, "tx_from") == e.tx {
		_, err := tx.Set(ctx, Versions.Spec(), expr.Eq("vid", Str(o, "vid")), Row{"data": it.Data,
			"valid_from": loose.NilIfBlank(it.ValidFrom), "valid_to": loose.NilIfBlank(it.ValidTo)})
		o["data"], o["valid_from"], o["valid_to"] = it.Data, loose.NilIfBlank(it.ValidFrom),
			loose.NilIfBlank(it.ValidTo)
		return err
	}
	e.close = append(e.close, Str(o, "vid"))
	e.newVersion(ctx, it.ID, it.Data, it.ValidFrom, it.ValidTo, o)
	return nil
}

// split replaces an open version by the old state up to the effective day and the new state from it.
func (e *emitter) split(ctx context.Context, it Item, o Row) {
	e.close = append(e.close, Str(o, "vid"))
	old := map[string]any{}
	maps.Copy(old, Map(o, "data"))
	if _, ok := old["valid_to"]; ok {
		old["valid_to"] = e.effective
	}
	e.newVersion(ctx, it.ID, old, Str(o, "valid_from"), e.effective, o)
	e.newVersion(ctx, it.ID, it.Data, e.effective, Str(o, "valid_to"), o)
}

// pickOpen chooses the open version a change applies to: the one valid at the moment, else the latest.
func pickOpen(mine []Row, at string) Row {
	for _, x := range mine {
		if bitemporal.Contains(Str(x, "valid_from"), Str(x, "valid_to"), at) {
			return x
		}
	}
	if len(mine) == 0 {
		return nil
	}
	sorted := append([]Row(nil), mine...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return bitemporal.Lo(Str(sorted[i], "valid_from")) < bitemporal.Lo(Str(sorted[j], "valid_from"))
	})
	return sorted[len(sorted)-1]
}

// newVersion queues a version to insert.
func (e *emitter) newVersion(ctx context.Context, id string, data map[string]any, from, to string, prev Row) {
	kind, author, reason := "system", "pipeline", ""
	if v, ok := data["origin"].(string); ok && v != "" {
		kind = v
	}
	if e.actor != nil {
		kind, author, reason = cmp.Or(e.actor.Kind, kind), cmp.Or(e.actor.Author, author), e.actor.Reason
	}
	if len(reason) > 200 {
		reason = strings.ToValidUTF8(reason[:200], "")
	}
	r := Row{"vid": textutil.NewIDIn(ctx, "v"), "kind": e.kind, "id": id, "valid_from": loose.NilIfBlank(from),
		"valid_to": loose.NilIfBlank(to), "tx_from": e.tx, "tx_to": nil, "data": data, "author_kind": kind,
		"author": author,
		"reason": loose.NilIfBlank(reason), "prev_vid": nil}
	if prev != nil {
		r["prev_vid"] = prev["vid"]
	}
	e.add = append(e.add, r)
}

// flush closes the replaced versions and inserts the new ones.
func (e *emitter) flush(ctx context.Context, tx db.Tx) error {
	for start := 0; start < len(e.close); start += 400 {
		_, err := tx.Set(ctx, Versions.Spec(), expr.In("vid", e.close[start:min(len(e.close), start+400)]...),
			Row{"tx_to": e.tx})
		if err != nil {
			return err
		}
	}
	if len(e.add) == 0 {
		return nil
	}
	n, err := tx.InsertNew(ctx, Versions.Spec(), Versions.names(), e.add)
	if err == nil && n != len(e.add) {
		err = db.ErrDuplicate
	}
	return err
}

// toString formats a key value.
func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	}
	return expr.Format(v)
}

// Redact rewrites the state kept in the versions a filter keeps, for erasing words that must not stay. redact gets a
// version's kind and state and returns the new state and the hashes of stored text to delete with it. The versions
// themselves stay, so counts and intervals still add up. It cannot be undone. Redacted changes with it, which tells
// every process that what it keeps of the past may hold erased words.
func (s *Store) Redact(ctx context.Context, where expr.Expr, redact func(kind string, data map[string]any) (
	map[string]any, []string)) (int, error) {
	n := 0
	err := s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		vs, err := tx.Select(ctx, Versions.Spec(), Query{Where: where, Cols: []string{"vid", "kind", "data"}})
		if err != nil {
			return err
		}
		for _, v := range vs {
			data, shas := redact(Str(v, "kind"), Map(v, "data"))
			if len(shas) > 0 {
				if _, err := tx.Delete(ctx, Blobs.Spec(), expr.In("sha", shas...)); err != nil {
					return err
				}
			}
			if _, err := tx.Set(ctx, Versions.Spec(), expr.Eq("vid", Str(v, "vid")), Row{"data": data}); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return nil
		}
		s.changesPast(ctx)
		return s.KVSet(ctx, redactedKey, Now())
	})
	return n, err
}

// redactedKey is where the time of the last Redact is kept.
const redactedKey = "store.redacted"

// Redacted says when words were last erased from the scope's log, by any process, and is empty when none ever were.
// Whoever keeps something made of the past drops it when this changes.
func (s *Store) Redacted(ctx context.Context) (string, error) {
	rows, err := s.liveRows(ctx, KV, Query{Where: expr.Eq("key", redactedKey)})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return Str(rows[0], "value"), nil
}
