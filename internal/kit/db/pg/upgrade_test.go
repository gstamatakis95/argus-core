// Tests of upgrades of a whole database, and of an older argus on a database that a newer one changed.

package pg_test

import (
	"context"
	"errors"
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
