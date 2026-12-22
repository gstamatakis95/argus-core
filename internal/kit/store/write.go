// Writes. Each one changes the live table and appends versions in the same database transaction.

package store

import (
	"context"
	"fmt"
	"sort"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Insert writes one row and returns its key. A missing id and created_at are filled in.
func (s *Store) Insert(ctx context.Context, t *Table, r Row) (string, error) {
	if err := s.InsertMany(ctx, t, []Row{r}); err != nil {
		return "", err
	}
	return fmt.Sprint(r[t.KeyCol()]), nil
}

// InsertMany writes rows, filling in ids and created_at, and versions them as new things.
func (s *Store) InsertMany(ctx context.Context, t *Table, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	if err := writable(ctx); err != nil {
		return err
	}
	cols := s.fillNew(ctx, t, rows)
	return s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		stored, err := tx.Insert(ctx, t.Spec(), cols, rows)
		if err != nil {
			return err
		}
		if t.Serial {
			for i := range rows {
				rows[i][t.KeyCol()] = stored[i][t.KeyCol()]
			}
		}
		if !t.Versioned() {
			return nil
		}
		return s.record(ctx, tx, t, stored, nil, true, "")
	})
}

// txFor is the transaction a write to a table needs: under the write lock when it appends versions, or rows that are
// followed by their serial key, so that inside Settled no lower key is still to come.
func (s *Store) txFor(t *Table) func(context.Context, func(context.Context, db.Tx) error) error {
	if t.Versioned() || t.Serial {
		return s.writing
	}
	return s.tx
}

// fillNew gives rows an id, created_at and the table's defaults where they are missing, and returns the union of
// their columns.
func (s *Store) fillNew(ctx context.Context, t *Table, rows []Row) []string {
	seen := map[string]bool{}
	for _, r := range rows {
		if t.Has("id") && !t.Serial && r["id"] == nil {
			r["id"] = textutil.NewIDIn(ctx, t.prefix())
		}
		if t.Has("created_at") && r["created_at"] == nil {
			r["created_at"] = Now()
		}
		for k, v := range t.Defaults {
			if _, ok := r[k]; !ok {
				r[k] = v
			}
		}
		for k := range r {
			if k != "tenant" && k != "namespace" && t.Has(k) {
				seen[k] = true
			}
		}
	}
	return sortedKeys(seen)
}

// Update changes the matching rows and returns how many changed. Nothing is lost: the earlier state stays in the
// version log. A non-empty effective day says the change happened in the world on that day (history then shows
// the old state until it and the new state from it), as opposed to correcting what was wrong.
func (s *Store) Update(ctx context.Context, t *Table, where expr.Expr, effective string, vals Row) (int, error) {
	if err := writable(ctx); err != nil {
		return 0, err
	}
	effective, err := s.effectiveDay(t, effective, vals)
	if err != nil {
		return 0, err
	}
	n := 0
	err = s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Update(ctx, t.Spec(), where, vals)
		if err != nil {
			return err
		}
		n = len(rows)
		if !t.Versioned() || n == 0 {
			return nil
		}
		return s.record(ctx, tx, t, rows, nil, false, effective)
	})
	return n, err
}

// effectiveDay normalises an effective date, refuses one in the future and sets valid_from from it.
func (s *Store) effectiveDay(t *Table, effective string, vals Row) (string, error) {
	if effective == "" {
		return "", nil
	}
	e, err := bitemporal.NormTime(effective)
	if err != nil {
		return "", err
	}
	if e > bitemporal.Today() {
		return "", fmt.Errorf("an effective date in the future is not supported for rows, state it as a fact " +
			"with valid_from")
	}
	if _, ok := vals["valid_from"]; t.Has("valid_from") && !ok {
		vals["valid_from"] = e
	}
	return e, nil
}

// Delete removes the matching rows from current belief, their versions stay, closed on the transaction axis.
func (s *Store) Delete(ctx context.Context, t *Table, where expr.Expr) (int, error) {
	if err := writable(ctx); err != nil {
		return 0, err
	}
	n := 0
	err := s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		ids, err := tx.Delete(ctx, t.Spec(), where)
		if err != nil {
			return err
		}
		n = len(ids)
		if !t.Versioned() || n == 0 {
			return nil
		}
		return s.record(ctx, tx, t, nil, ids, false, "")
	})
	return n, err
}

// KVGet reads a value of the key-value table, def when it is missing.
func (s *Store) KVGet(ctx context.Context, key string, def any) (any, error) {
	rows, err := s.Rows(ctx, KV, Query{Where: expr.Eq("key", key)})
	if err != nil || len(rows) == 0 {
		return def, err
	}
	return rows[0]["value"], nil
}

// KVSet writes a value of the key-value table. Two first writes of one key can run at once: the one that finds the key
// taken after all changes it.
func (s *Store) KVSet(ctx context.Context, key string, value any) error {
	if err := writable(ctx); err != nil {
		return err
	}
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		set := func() (int, error) { return s.Update(ctx, KV, expr.Eq("key", key), "", Row{"value": value}) }
		if n, err := set(); err != nil || n > 0 {
			return err
		}
		row := Row{"key": key, "value": value}
		n, err := tx.InsertNew(ctx, KV.Spec(), KV.names(), []Row{row})
		if err != nil {
			return err
		}
		if n == 0 {
			_, err = set()
			return err
		}
		return s.record(ctx, tx, KV, []Row{row}, nil, true, "")
	})
}

// sortedKeys returns the keys of a map in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
