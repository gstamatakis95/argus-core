// The name that keeps the documents of one database apart from those of others in the same search engine.

package search

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// indexName is the table with the name, one row in the default scope.
var indexName = &db.Table{Name: "index_name", Unique: [][]string{{"tenant", "namespace"}},
	Columns: []db.Column{{Name: "name"}}}

// NameOf is the prefix of a database's search indexes. The first process to ask makes it, and it stays.
func NameOf(ctx context.Context, d db.DB) (string, error) {
	name := ""
	err := d.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		fresh := db.Row{"name": "argus-" + strings.ToLower(rand.Text()[:12])}
		if _, err := tx.InsertNew(ctx, indexName, indexName.Names(), []db.Row{fresh}); err != nil {
			return err
		}
		rows, err := tx.Select(ctx, indexName, db.Query{})
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return errors.New("the search index of this database has no name")
		}
		name = store.Str(rows[0], "name")
		return nil
	})
	return name, err
}
