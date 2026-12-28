// Package dbtest gives tests a database. Schema and URL answer from memory, so a plain `go test ./...` needs no
// server. With ARGUS_TEST_DATABASE_URL set (CI runs the suite both ways) the same tests run on that server, each in
// a schema or database of its own. Run is the contract every adapter of kit/db must meet.
package dbtest

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
)

// Server returns the Postgres test server's URL, skipping the test when none is configured. It is for tests of what
// only Postgres does.
func Server(t testing.TB) string {
	t.Helper()
	u := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("ARGUS_TEST_DATABASE_URL is not set")
	}
	return u
}

// URL returns the test server's URL, or an empty database in memory when none is configured.
func URL(testing.TB) string {
	if u := os.Getenv("ARGUS_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return fresh("memory://u")
}

// Schema opens a new schema with the migrations applied and drops it when the test ends.
func Schema(t testing.TB, migrations ...fs.FS) db.DB {
	t.Helper()
	u := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if u == "" {
		return mem.Open(fresh("memory://t"), "test")
	}
	return on(t, u, migrations)
}

// Postgres opens a new schema on the test server, skipping the test when there is none.
func Postgres(t testing.TB, migrations ...fs.FS) *pg.DB {
	t.Helper()
	return on(t, Server(t), migrations).(*pg.DB)
}

// on opens a new schema on a server.
func on(t testing.TB, u string, migrations []fs.FS) db.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, u, fresh("t"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Drop(ctx)
		d.Close()
	})
	if err := d.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	return d
}

// fresh is a name nobody else uses.
func fresh(prefix string) string {
	return fmt.Sprintf("%s_%x", prefix, rand.Uint64())
}

// Database makes an empty database, drops it when the test ends and returns its URL, for tests that open several
// schemas.
func Database(t testing.TB) string {
	t.Helper()
	base := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if base == "" {
		return fresh("memory://db")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pg.Open(ctx, base, "public")
	if err != nil {
		t.Fatal(err)
	}
	name := fresh("db")
	if _, err := conn.Pool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Pool.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close()
	})
	u.Path = "/" + name
	return u.String()
}
