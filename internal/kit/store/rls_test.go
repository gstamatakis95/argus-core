// Tests of the second wall: row-level security stops a role that is not the owner from crossing scopes even when
// its SQL names no tenant at all.

package store_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// appRole creates a login role without superuser or BYPASSRLS rights and opens the schema as that role.
func appRole(t *testing.T, owner *pg.DB) *pg.DB {
	ctx := context.Background()
	stmts := []string{
		`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'argus_rls_test') THEN
		   CREATE ROLE argus_rls_test LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'argus_rls_test'; END IF; END $$`,
		"GRANT USAGE ON SCHEMA " + pgx.Identifier{owner.Schema()}.Sanitize() + " TO argus_rls_test",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + pgx.Identifier{owner.Schema()}.Sanitize() +
			" TO argus_rls_test",
	}
	for _, s := range stmts {
		if _, err := owner.Pool.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(dbtest.Server(t))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("argus_rls_test", "argus_rls_test")
	app, err := pg.Open(ctx, u.String(), owner.Schema())
	if err != nil {
		t.Fatalf("cannot connect as the test role: %v", err)
	}
	t.Cleanup(app.Close)
	return app
}

// TestRowLevelSecurity writes rows for two tenants and reads and writes as a plain role with raw SQL.
func TestRowLevelSecurity(t *testing.T) {
	ctx := context.Background()
	owner := dbtest.Postgres(t, store.Migrations(), testMigrations)
	app := appRole(t, owner)
	a, b := scope.Scope{Tenant: "a", Namespace: "default"}, scope.Scope{Tenant: "b", Namespace: "default"}
	for _, s := range []scope.Scope{a, b} {
		err := app.Raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO things (tenant, namespace, id, name) VALUES ($1, $2, $3, $3)",
				s.Tenant, s.Namespace, "x_"+s.Tenant)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err := app.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM things").Scan(&n)
	})
	if err != nil || n != 1 {
		t.Fatalf("tenant a sees %d rows (%v), want 1", n, err)
	}
	err = app.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO things (tenant, namespace, id) VALUES ('b', 'default', 'sneak')")
		return err
	})
	if err == nil {
		t.Fatal("tenant a wrote a row of tenant b")
	}
	err = app.Raw(ctx, b, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE things SET name = 'stolen'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var name string
	err = owner.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT name FROM things WHERE id = 'x_a'").Scan(&name)
	})
	if err != nil || name != "x_a" {
		t.Fatalf("tenant b changed tenant a's row: %q %v", name, err)
	}
}
