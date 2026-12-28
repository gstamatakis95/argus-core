// What a purge of deleted sources erases from the registry: what discovery quoted from them as the reason for a class
// or a property.

package registry

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// PurgeQuotes takes the quotes of some documents out of the evidence of proposed changes, as it is now and in every
// earlier version. The number of documents that supported a change stays.
func (s *Store) PurgeQuotes(ctx context.Context, docIDs []string) error {
	return s.St.InTx(ctx, func(ctx context.Context) error {
		rows, err := s.St.RawRows(ctx, ChangeOps, store.Query{Cols: []string{"id", "evidence"}})
		if err != nil {
			return err
		}
		var ids []string
		for _, r := range rows {
			left := quotesLeft(r, docIDs)
			if len(left) == len(store.List(r, "evidence")) {
				continue
			}
			ids = append(ids, store.Str(r, "id"))
			if _, err := s.St.Update(ctx, ChangeOps, expr.Eq("id", store.Str(r, "id")), "",
				store.Row{"evidence": left}); err != nil {
				return err
			}
		}
		if len(ids) == 0 {
			return nil
		}
		_, err = s.St.Redact(ctx, expr.And(expr.Eq("kind", ChangeOps.Name), expr.In("id", ids...)),
			func(_ string, data map[string]any) (map[string]any, []string) {
				data["evidence"] = quotesLeft(data, docIDs)
				return data, nil
			})
		return err
	})
}

// quotesLeft is the evidence of a proposed change without the quotes of some documents.
func quotesLeft(row map[string]any, docIDs []string) []any {
	return slices.DeleteFunc(slices.Clone(store.List(row, "evidence")), func(e any) bool {
		m, _ := e.(map[string]any)
		return slices.Contains(docIDs, store.Str(m, "doc_id"))
	})
}
