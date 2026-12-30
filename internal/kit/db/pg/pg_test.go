// Pg is the Postgres adapter of kit/db, on pgx. Each domain owns a Postgres schema: its pool has search_path
// set to it, so a statement names its own tables only, and its migrations (plain SQL files embedded in the binary) run
// in it and are noted in its table migrations. Every transaction sets the caller's scope as session settings
// that row-level security checks, and every statement names the scope too.

package pg_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
)

// Tests of the migrator on a real server: a fresh schema, late files, two starters at once, and files that fail.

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

// Tests of upgrades of a whole database, and of an older argus on a database that a newer one changed.

// legs is a file that an older argus does not notice, and wings one that it does.
var (
	legs = files("00101_legs.sql",
		"-- additive: nobody reads it yet\nALTER TABLE ants ADD legs int NOT NULL DEFAULT 6;\n")
	wings = files("00102_wings.sql", "ALTER TABLE ants DROP COLUMN id;\nALTER TABLE ants ADD wings int;\n")
)

// zoo are the parts of a program: the schema one with some files, and the schema two that never changes.
func zoo(one ...fstest.MapFS) []db.Part {
	out := []db.Part{{Schema: "one"}, {Schema: "two", Files: []fs.FS{bees}}}
	for _, f := range one {
		out[0].Files = append(out[0].Files, f)
	}
	return out
}

// state looks at a database that the program can use.
func state(t *testing.T, url string, parts []db.Part) db.State {
	t.Helper()
	st, err := db.Look(t.Context(), url, parts)
	must(t, err)
	return st
}

// TestUpgradeDatabase follows a database through three versions, and asks an older one at each step.
func TestUpgradeDatabase(t *testing.T) {
	dbtest.Server(t)
	ctx, url := t.Context(), dbtest.Database(t)
	first, second, third := zoo(ants), zoo(ants, legs), zoo(ants, legs, wings)
	if st := state(t, url, first); !st.New || st.OneWay || len(st.Pending) != 2 {
		t.Errorf("an empty database is %+v", st)
	}
	must(t, db.Upgrade(ctx, url, "v1", first))
	if st := state(t, url, first); st.New || st.Version != "v1" || len(st.Pending) != 0 {
		t.Errorf("after v1 it is %+v", st)
	}
	if st := state(t, url, second); st.OneWay || !slices.Equal(st.Pending, []string{"one/00101_legs.sql"}) {
		t.Errorf("v2 would find %+v", st)
	}
	must(t, db.Upgrade(ctx, url, "v2", second))
	must(t, db.Upgrade(ctx, url, "v1", first))
	if st := state(t, url, first); st.Version != "v2" || !slices.Equal(st.Newer, []string{"one/00101_legs.sql"}) {
		t.Errorf("v1 finds %+v after v2", st)
	}
	if st := state(t, url, third); !st.OneWay {
		t.Errorf("v3 would find %+v", st)
	}
	must(t, db.Upgrade(ctx, url, "v3", third))
	tooOld(t, db.Upgrade(ctx, url, "v2", second))
	_, err := db.Look(ctx, url, second)
	tooOld(t, err)
}

// tooOld checks that an older version was refused, and told to start v3.
func tooOld(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, db.ErrNewer) || !strings.Contains(err.Error(), "Start v3 or a later one") {
		t.Errorf("an older version got %v", err)
	}
}

// TestUpgradeAllOrNothing checks that a file that fails in one schema leaves the others as they were too.
func TestUpgradeAllOrNothing(t *testing.T) {
	dbtest.Server(t)
	ctx, url := t.Context(), dbtest.Database(t)
	must(t, db.Upgrade(ctx, url, "v1", zoo(ants)))
	broken := zoo(ants, wings)
	broken[1].Files = append(broken[1].Files, files("00100_bad.sql", "SELECT 1/0;\n"))
	broken = append(broken, db.Part{Schema: "three", Files: []fs.FS{cats}})
	err := db.Upgrade(ctx, url, "v2", broken)
	if err == nil || !strings.Contains(err.Error(), "schema two") ||
		!strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("it gave %v", err)
	}
	if st := state(t, url, broken); st.Version != "v1" || len(st.Pending) != 3 {
		t.Errorf("it left %+v", st)
	}
	d, err := pg.Open(ctx, url, "public")
	must(t, err)
	defer d.Close()
	if n := one(t, d, "SELECT count(*)::text FROM pg_namespace WHERE nspname = 'three'"); n != "0" {
		t.Error("the new schema is left")
	}
}

// TestUpgradeUnderARunningProgram checks that a program that runs goes on after an addition, and is stopped with the
// reason by a change that it cannot work with. A program that is not argus keeps its connection.
func TestUpgradeUnderARunningProgram(t *testing.T) {
	dbtest.Server(t)
	ctx, url := t.Context(), dbtest.Database(t)
	must(t, db.Upgrade(ctx, url, "v1", zoo(ants)))
	running, err := pg.Open(ctx, url, "one")
	must(t, err)
	defer running.Close()
	must(t, running.Migrate(ctx, ants))
	other, err := pg.Open(ctx, url+"&application_name=psql", "public")
	must(t, err)
	defer other.Close()
	conn, err := other.Pool.Acquire(ctx)
	must(t, err)
	defer conn.Release()
	use := func() error {
		_, err := running.Pool.Exec(ctx, "INSERT INTO ants (id) VALUES ('a')")
		return err
	}
	must(t, use())
	must(t, db.Upgrade(ctx, url, "v2", zoo(ants, legs)))
	must(t, use())
	running.Pool.Reset()
	must(t, use())
	must(t, db.Upgrade(ctx, url, "v3", zoo(ants, legs, wings)))
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if err = use(); errors.Is(err, db.ErrNewer) {
			break
		}
		if err == nil || time.Now().After(end) {
			t.Fatalf("an old program that runs got %v", err)
		}
	}
	must(t, conn.Conn().Ping(ctx))
}

// TestOtherFileInItsPlace refuses a database that ran another file under the number of one of this program.
func TestOtherFileInItsPlace(t *testing.T) {
	dbtest.Server(t)
	ctx, url := t.Context(), dbtest.Database(t)
	must(t, db.Upgrade(ctx, url, "v1", zoo(ants)))
	err := db.Upgrade(ctx, url, "v2", zoo(files("00001_moths.sql", "CREATE TABLE moths (id text);\n")))
	if err == nil || !strings.Contains(err.Error(), "00001_moths.sql in its place") {
		t.Errorf("a file with the number of another one gave %v", err)
	}
}

// TestNotesOfBefore checks that a database whose notes do not say what older versions can do lets none of them in.
func TestNotesOfBefore(t *testing.T) {
	d, ctx := empty(t), context.Background()
	must(t, d.Migrate(ctx, ants, bees))
	_, err := d.Pool.Exec(ctx, "ALTER TABLE migrations DROP COLUMN program, DROP COLUMN one_way")
	must(t, err)
	must(t, d.Migrate(ctx, ants, bees))
	if err := d.Migrate(ctx, ants); !errors.Is(err, db.ErrNewer) {
		t.Errorf("a program without the second file got %v", err)
	}
	must(t, d.Migrate(ctx, ants, bees, cats))
	if got := one(t, d, "SELECT string_agg(one_way::text, ' ' ORDER BY version) FROM migrations"); got !=
		"true true true" {
		t.Errorf("the notes say %s", got)
	}
}

// Tests of the way from a schema of v0.3.0 to the tables of today, on a real server.

// farm is a schema as an earlier argus left it: a table that stays, one whose rows go somewhere else, and one that is
// not needed any more. The number 7 was given to an ant that is gone.
const farm = `CREATE TABLE goose_db_version (id serial PRIMARY KEY, version_id bigint NOT NULL,
		is_applied boolean NOT NULL);
	INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, true), (1, true), (103, true);
	CREATE TABLE ants (seq bigserial PRIMARY KEY, layer text NOT NULL, name text);
	INSERT INTO ants (layer, name) SELECT 'abox', 'ant ' || n FROM generate_series(1, 7) n;
	DELETE FROM ants WHERE seq = 7;
	ALTER TABLE ants ENABLE ROW LEVEL SECURITY;
	ALTER TABLE ants FORCE ROW LEVEL SECURITY;
	CREATE TABLE queen (name text);
	INSERT INTO queen VALUES ('Bee');
	CREATE TABLE unused (id text)`

// today are the files of the same schema now. The last one is newer than the first tables and changes copied rows.
var today = files("00001_kv.sql", "CREATE TABLE kv (key text PRIMARY KEY, value jsonb);\n",
	"00100_ants.sql", "CREATE TABLE ants (seq bigint PRIMARY KEY GENERATED BY DEFAULT AS IDENTITY,\n"+
		"  name text NOT NULL);\n"+
		"ALTER TABLE ants ENABLE ROW LEVEL SECURITY;\nALTER TABLE ants FORCE ROW LEVEL SECURITY;\n"+
		"CREATE POLICY own ON ants USING (name <> 'secret');\n",
	"00101_loud.sql", "ALTER TABLE ants ADD loud text;\nUPDATE ants SET loud = upper(name);\n",
	"upgrade.sql", "INSERT INTO kv SELECT 'queen', to_jsonb(name) FROM {old}.queen;\n")

// before makes the schema of an earlier argus.
func before(t *testing.T, more string) *pg.DB {
	t.Helper()
	d := empty(t)
	_, err := d.Pool.Exec(context.Background(), farm+";"+more)
	must(t, err)
	return d
}

// one reads a single text.
func one(t *testing.T, d *pg.DB, sql string) string {
	t.Helper()
	var out string
	must(t, d.Pool.QueryRow(context.Background(), sql).Scan(&out))
	return out
}

// TestUpgrade brings an old schema over: rows stay, the number of a new row is one that was never given, the wall is up
// again, and nothing of the old schema is left. A second start changes nothing.
func TestUpgrade(t *testing.T) {
	d := before(t, "")
	for range 2 {
		must(t, d.Migrate(context.Background(), today))
		has(t, d, []int64{1, 100, 101}, "ants", "kv")
	}
	for sql, want := range map[string]string{
		"SELECT string_agg(loud, ' ' ORDER BY seq) FROM ants":                    "ANT 1 ANT 2 ANT 3 ANT 4 ANT 5 ANT 6",
		"SELECT value #>> '{}' FROM kv WHERE key = 'queen'":                      "Bee",
		"INSERT INTO ants (name) VALUES ('new') RETURNING seq::text":             "8",
		"SELECT relforcerowsecurity::text FROM pg_class WHERE relname = 'ants'":  "true",
		"SELECT count(*)::text FROM pg_namespace WHERE nspname = 'fresh_before'": "0",
	} {
		if got := one(t, d, sql); got != want {
			t.Errorf("%s gave %q, want %q", sql, got, want)
		}
	}
}

// TestUpgradeThatFails leaves the old schema as it was, and says what is wrong.
func TestUpgradeThatFails(t *testing.T) {
	d := before(t, "INSERT INTO ants (layer) VALUES ('no name')")
	err := d.Migrate(context.Background(), today)
	if err == nil || !strings.Contains(err.Error(), "ants") {
		t.Errorf("a row that has no place gave %v", err)
	}
	if got := one(t, d, "SELECT count(*) || (SELECT name FROM queen) FROM ants"); got != "7Bee" {
		t.Errorf("the old schema holds %s", got)
	}
	if got := one(t, d, "SELECT count(*)::text FROM pg_namespace WHERE nspname = 'fresh_before'"); got != "0" {
		t.Error("a half of the upgrade is left")
	}
}

// TestUpgradeTooOld refuses a database that is older than v0.3.0 before it changes any schema.
func TestUpgradeTooOld(t *testing.T) {
	d := before(t, "CREATE SCHEMA review; CREATE TABLE review.goose_db_version AS SELECT 169::bigint AS version_id")
	err := d.Migrate(context.Background(), today)
	if err == nil || !strings.Contains(err.Error(), "Start argus v0.3.0 on it once") {
		t.Errorf("an old database gave %v", err)
	}
	if got := one(t, d, "SELECT name FROM queen"); got != "Bee" {
		t.Error("the schema was changed")
	}
	_, err = d.Pool.Exec(context.Background(), "UPDATE review.goose_db_version SET version_id = 170")
	must(t, err)
	must(t, d.Migrate(context.Background(), today))
}
