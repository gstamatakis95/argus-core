// Package dbtest gives tests a fresh Postgres schema. Tests that need Postgres are skipped unless
// ARGUS_TEST_DATABASE_URL names a server (CI runs one as a service).
package dbtest

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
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
