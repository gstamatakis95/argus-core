// What a cloned namespace must not take over from its source as it was: the writing that was under way.

package livedocs

import (
	"context"
	"reflect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// CloseCloned gives every document of a clone a state of its own. What a section rests on is only known for the text
// of today. A clone of an earlier moment, whose text is another, starts without it, and the next change has the
// document written again.
func CloseCloned(ctx context.Context, from, to *store.Store) error {
	docs, err := byID(ctx, to, documents)
	if err != nil {
		return err
	}
	was, err := byID(ctx, from, texts)
	if err != nil {
		return err
	}
	now, err := byID(ctx, to, texts)
	if err != nil {
		return err
	}
	have, err := byID(ctx, to, states)
	if err != nil {
		return err
	}
	if _, err := to.Delete(ctx, states, expr.NotNull("id")); err != nil {
		return err
	}
	rows := make([]store.Row, 0, len(docs))
	for id := range docs {
		r := store.Row{"id": id, "status": ready, "again": false, "stale": false, "reasons": []any{},
			"sections": map[string]any{}}
		if s := have[id]; s != nil && reflect.DeepEqual(was[id]["body"], now[id]["body"]) {
			for _, c := range []string{"stale", "reasons", "sections", "checked_at", "written_at"} {
				r[c] = s[c]
			}
		}
		rows = append(rows, r)
	}
	return to.InsertMany(ctx, states, rows)
}
