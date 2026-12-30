// The name that keeps the documents of one database apart from those of others in the same search engine.

package search

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// What the kv table of the search schema holds.
const (
	nameKey  = "index.name"  // the name, in the default scope
	stateKey = "index.state" // how far the index of a scope follows the graph
)

// kv is that table.
var kv = store.PlainKV.Spec()

// NameOf is the prefix of a database's search indexes. The first process to ask makes it, and it stays.
func NameOf(ctx context.Context, d db.DB) (string, error) {
	name := ""
	err := d.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		fresh := db.Row{"key": nameKey, "value": "argus-" + strings.ToLower(rand.Text()[:12])}
		if _, err := tx.InsertNew(ctx, kv, kv.Names(), []db.Row{fresh}); err != nil {
			return err
		}
		rows, err := tx.Select(ctx, kv, db.Query{Where: expr.Eq("key", nameKey)})
		if err != nil {
			return err
		}
		if len(rows) != 1 || store.Str(rows[0], "value") == "" {
			return errors.New("the search index of this database has no name")
		}
		name = store.Str(rows[0], "value")
		return nil
	})
	return name, err
}
