// Tests of migrations that change rows, which only a server has.

package taxonomies

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestOldFilingsKnowTheirOtherPlaces marks the documents with several places in one taxonomy, in every scope, also when
// the role that migrates is held by row-level security. The policy holds again afterwards.
func TestOldFilingsKnowTheirOtherPlaces(t *testing.T) {
	ctx, old := context.Background(), fstest.MapFS{}
	for _, name := range []string{"00100_taxonomies.sql", "00101_taxonomy_work.sql"} {
		b, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	d := dbtest.Postgres(t, store.Migrations(), old)
	cols := []string{"id", "taxonomy_id", "subject_id", "doc_id", "score", "found_by", "quote", "from_at", "to_at",
		"day", "step"}
	scopes := []scope.Scope{{Tenant: "a", Namespace: "one"}, {Tenant: "b", Namespace: "one"}}
	each := func(do func(ctx context.Context, tx db.Tx) error) {
		t.Helper()
		for _, s := range scopes {
			if err := d.InTx(ctx, s, do); err != nil {
				t.Fatal(err)
			}
		}
	}
	each(func(ctx context.Context, tx db.Tx) error {
		var rows []db.Row
		for _, r := range [][4]string{{"1", "t1", "x", "both"}, {"2", "t1", "y", "both"}, {"3", "t1", "x", "once"},
			{"4", "t2", "z", "once"}} {
			rows = append(rows, db.Row{"id": r[0], "taxonomy_id": r[1], "subject_id": r[2], "doc_id": r[3],
				"score":    1.0,
				"found_by": byArgus, "quote": "",
				"from_at": int64(0), "to_at": int64(0), "day": "", "step": int64(1)})
		}
		_, err := tx.Insert(ctx, filings.Spec(), cols, rows)
		return err
	})
	if err := d.Migrate(ctx, store.Migrations(), Migrations()); err != nil {
		t.Fatal(err)
	}
	each(func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, filings.Spec(), db.Query{Where: expr.Eq("several", true)})
		if err == nil && (len(rows) != 2 || rows[0]["doc_id"] != "both" || rows[1]["doc_id"] != "both") {
			t.Errorf("in several places are %v", rows)
		}
		return err
	})
	forced := false
	err := d.Pool.QueryRow(ctx, `SELECT relforcerowsecurity FROM pg_class WHERE relname = 'filings'
		AND relnamespace = $1::regnamespace`, d.Schema()).Scan(&forced)
	if err != nil || !forced {
		t.Errorf("the table is not walled for its owner, %v", err)
	}
}
