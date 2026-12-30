// Tests of the migrator on a real server: a fresh schema, late files, two starters at once, and files that fail.

package pg_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
)

// files makes a file system of migrations from names and texts.
func files(pairs ...string) fstest.MapFS {
	out := fstest.MapFS{}
	for i := 0; i < len(pairs); i += 2 {
		out[pairs[i]] = &fstest.MapFile{Data: []byte(pairs[i+1])}
	}
	return out
}

// ants, bees and cats are three migrations that fail when they run twice.
var (
	ants = files("00001_ants.sql", "-- Ants; and more.\n\nCREATE TABLE ants (id text);\n")
	bees = files("00002_bees.sql", "CREATE FUNCTION two() RETURNS integer LANGUAGE plpgsql AS $$\nBEGIN\n"+
		"  PERFORM 1;\n  RETURN 2;\nEND $$;\nCREATE TABLE bees AS SELECT two() AS n;\n")
	cats = files("00100_cats.sql", "CREATE TABLE cats (id text);\n")
)

// must fails the test on an error.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// has checks which versions are noted, in the order they were applied, and which tables exist.
func has(t *testing.T, d *pg.DB, versions []int64, tables ...string) {
	t.Helper()
	var got []int64
	var names []string
	err := d.Pool.QueryRow(context.Background(), `SELECT
		(SELECT array_agg(version ORDER BY applied_at) FROM migrations),
		(SELECT array_agg(tablename::text ORDER BY tablename) FROM pg_tables
		  WHERE schemaname = current_schema() AND tablename <> 'migrations')`).Scan(&got, &names)
	must(t, err)
	if !slices.Equal(got, versions) || !slices.Equal(names, tables) {
		t.Errorf("versions %v and tables %v, want %v and %v", got, names, versions, tables)
	}
}

// TestMigrateFresh applies the files in order, once, and a file with a lower number that comes later.
func TestMigrateFresh(t *testing.T) {
	ctx, d := context.Background(), dbtest.Postgres(t, cats, ants)
	has(t, d, []int64{1, 100}, "ants", "cats")
	for range 2 {
		must(t, d.Migrate(ctx, ants, bees, cats))
	}
	has(t, d, []int64{1, 100, 2}, "ants", "bees", "cats")
}

// empty opens a new schema that nothing has migrated.
func empty(t *testing.T) *pg.DB {
	t.Helper()
	dbtest.Server(t)
	d, err := pg.Open(context.Background(), dbtest.Database(t), "fresh")
	must(t, err)
	t.Cleanup(d.Close)
	return d
}

// TestMigrateTogether starts several processes on one empty schema.
func TestMigrateTogether(t *testing.T) {
	ctx, d := context.Background(), empty(t)
	slow := files("00003_slow.sql", "SELECT pg_sleep(0.2);\nCREATE TABLE slow (id text);\n")
	ended := make(chan error)
	for range 4 {
		go func() { ended <- d.Migrate(ctx, ants, bees, slow) }()
	}
	for range 4 {
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
	has(t, d, []int64{1, 2, 3}, "ants", "bees", "slow")
}

// TestOpenTogether opens a schema that is not there from several processes at once.
func TestOpenTogether(t *testing.T) {
	dbtest.Server(t)
	url, ended := dbtest.Database(t), make(chan error)
	for round := range 15 {
		for range 4 {
			go func() {
				d, err := pg.Open(context.Background(), url, fmt.Sprintf("round%d", round))
				if err == nil {
					d.Close()
				}
				ended <- err
			}()
		}
		for range 4 {
			if err := <-ended; err != nil {
				t.Errorf("round %d: %v", round, err)
			}
		}
	}
}

// TestMigrateGivesTheLockBack checks that nobody waits for a migrator that is done, also after one that was stopped.
func TestMigrateGivesTheLockBack(t *testing.T) {
	d := dbtest.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := d.Migrate(ctx, files("00001_slow.sql", "SELECT pg_sleep(20);\n")); err == nil {
		t.Error("a migrator that was stopped says that it is done")
	}
	soon, cancelSoon := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelSoon()
	must(t, d.Migrate(soon, ants))
	has(t, d, []int64{1}, "ants")
}

// TestMigrateBroken changes nothing when one file fails, names it, and goes on once the file is right.
func TestMigrateBroken(t *testing.T) {
	ctx, d := context.Background(), dbtest.Postgres(t)
	broken := files("00002_bees.sql", "CREATE TABLE bees (id text);\nINSERT INTO nowhere VALUES (1);\n")
	err := d.Migrate(ctx, ants, broken, cats)
	if err == nil || !strings.Contains(err.Error(), "00002_bees.sql") || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("a broken file gave %v", err)
	}
	if there := one(t, d, "SELECT count(*)::text FROM pg_tables WHERE schemaname = current_schema()"); there != "0" {
		t.Errorf("%s tables are left", there)
	}
	must(t, d.Migrate(ctx, ants, bees, cats))
	has(t, d, []int64{1, 2, 100}, "ants", "bees", "cats")
}

// TestMigrateRefusesFiles checks that no file runs when one of them cannot be read.
func TestMigrateRefusesFiles(t *testing.T) {
	ctx, d := context.Background(), empty(t)
	for name, text := range map[string]string{"bees.sql": "SELECT 1;\n", "x_bees.sql": "SELECT 1;\n",
		"00000_bees.sql": "SELECT 1;\n", "00001_bees.sql": "SELECT 1;\n",
		"00003_bees.sql": "-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 2;\n"} {
		if err := d.Migrate(ctx, ants, files(name, text)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s gave %v", name, err)
		}
	}
	var tables int
	must(t, d.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname = 'fresh'").Scan(&tables))
	if tables != 0 {
		t.Errorf("%d tables were made", tables)
	}
}
