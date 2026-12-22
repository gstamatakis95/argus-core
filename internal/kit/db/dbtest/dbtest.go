// Package dbtest gives tests a fresh Postgres schema. Tests that need Postgres are skipped unless
// ARGUS_TEST_DATABASE_URL names a server (CI runs one as a service).
package dbtest

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
)

// URL returns the test server's URL, skipping the test when none is configured.
func URL(t testing.TB) string {
	t.Helper()
	u := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("ARGUS_TEST_DATABASE_URL is not set")
	}
	return u
}

// Schema opens a new schema with the migrations applied and drops it when the test ends.
func Schema(t testing.TB, migrations ...fs.FS) *db.DB {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t_%x", rand.Uint64())
	d, err := db.Open(ctx, URL(t), name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{name}.Sanitize()+" CASCADE")
		d.Close()
	})
	if err := d.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	return d
}

// Database makes an empty database, drops it when the test ends and returns its URL, for tests that open several
// schemas.
func Database(t testing.TB) string {
	t.Helper()
	base := URL(t)
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := db.Open(ctx, base, "public")
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("db_%x", rand.Uint64())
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
