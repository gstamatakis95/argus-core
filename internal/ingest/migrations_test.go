// Tests of migrations that change rows, which only a server has.

package ingest

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// before is the migrations up to one, without it.
func before(t *testing.T, name string) fs.FS {
	t.Helper()
	entries, err := fs.ReadDir(Migrations(), ".")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, e := range entries {
		if e.Name() >= name {
			continue
		}
		b, err := fs.ReadFile(Migrations(), e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = &fstest.MapFile{Data: b}
	}
	return out
}

// TestOldEventsGetTheirSource checks that events from before the change feed learn their source in every scope, also
// when the role that migrates is held by row-level security, and that the policy holds again afterwards.
func TestOldEventsGetTheirSource(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Postgres(t, store.Migrations(), before(t, "00103_change_feed_sources.sql"))
	docs := &db.Table{Name: "documents", Key: "id", Columns: []db.Column{{Name: "id"}, {Name: "source_ref"}}}
	events := &db.Table{Name: "doc_events", Key: "doc_id", Columns: []db.Column{{Name: "kind"}, {Name: "doc_id"},
		{Name: "source_ref"}}}
	scopes := []scope.Scope{{Tenant: "a", Namespace: "one"}, {Tenant: "b", Namespace: "one"}}
	for _, s := range scopes {
		err := d.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Insert(ctx, docs, docs.Names(), []db.Row{{"id": "doc", "source_ref": "from " + s.Tenant}})
			if err != nil {
				return err
			}
			_, err = tx.Insert(ctx, events, []string{"kind", "doc_id"}, []db.Row{{"kind": "put", "doc_id": "doc"}})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Migrate(ctx, store.Migrations(), Migrations()); err != nil {
		t.Fatal(err)
	}
	for _, s := range scopes {
		err := d.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
			rows, err := tx.Select(ctx, events, db.Query{})
			if err == nil && (len(rows) != 1 || rows[0]["source_ref"] != "from "+s.Tenant) {
				t.Errorf("tenant %s has %v", s.Tenant, rows)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var forced int
	err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relnamespace = $1::regnamespace
		AND relname IN ('documents', 'doc_events') AND relforcerowsecurity`, d.Schema()).Scan(&forced)
	if err != nil || forced != 2 {
		t.Errorf("%d of 2 tables are walled for their owner, %v", forced, err)
	}
}
