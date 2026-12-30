// Package pg keeps the access domain in Postgres: one schema on the pool and the migrator of
// kit/db/pg, and transactions that bind the caller to the session settings the row-level security policies read.
package pg

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
)

//go:embed migrations/*.sql
var migrations embed.FS

// DB is the access schema.
type DB struct {
	*pg.DB
	follow bool
}

// init answers the postgres:// schemes.
func init() {
	open := func(ctx context.Context, url string) (store.Store, error) {
		d, err := Open(ctx, url, store.Schema)
		if err != nil {
			return nil, err
		}
		if skips, err := d.SkipsRowSecurity(ctx); err == nil && skips {
			slog.InfoContext(ctx, "the database role skips row-level security, "+
				"a plain role adds a second wall between workspaces")
		}
		return d, nil
	}
	store.Register("postgres", open)
	store.Register("postgresql", open)
}

// Open connects with search_path set to schema, creating the schema when it is missing.
func Open(ctx context.Context, url, schema string) (*DB, error) {
	d, err := pg.Open(ctx, url, schema)
	if err != nil {
		return nil, err
	}
	return &DB{DB: d}, nil
}

// Follow keeps every later change of a grant in the outbox.
func (d *DB) Follow() { d.follow = true }

// Migrations are the files that make the tables.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Migrate applies the pending migrations.
func (d *DB) Migrate(ctx context.Context) error {
	return d.DB.Migrate(ctx, Migrations())
}

// tx is a transaction bound to a tenant and a person.
type tx struct {
	tx     pgx.Tx
	follow bool
}

// Tx runs fn in a transaction bound to b. Settings are local to the transaction, so a pooled connection never
// carries one caller's scope into the next.
func (d *DB) Tx(ctx context.Context, b store.Bind, fn func(store.Tx) error) error {
	return d.begin(ctx, b, func(p pgx.Tx) error { return fn(&tx{p, d.follow}) })
}

// begin runs fn in a bound transaction and gives the errors of Postgres the store's names.
func (d *DB) begin(ctx context.Context, b store.Bind, fn func(pgx.Tx) error) error {
	p, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = p.Rollback(ctx) }()
	_, err = p.Exec(ctx, `SELECT set_config('argus.tenant', $1, true), set_config('argus.user', $2, true),
		set_config('argus.email', $3, true), set_config('argus.token', $4, true)`, b.Tenant, b.User, b.Email, b.Token)
	if err != nil {
		return err
	}
	if err := fn(p); err != nil {
		return named(err)
	}
	return named(p.Commit(ctx))
}

// named adds the store's error to one of Postgres that the caller can put right.
func named(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Code {
	case "23505":
		return fmt.Errorf("%w: %w", store.ErrExists, err)
	case "23514", "23503", "42501":
		return fmt.Errorf("%w: %w", store.ErrNotAllowed, err)
	}
	return err
}

// SkipsRowSecurity tells whether the role is a superuser or has BYPASSRLS, which leaves the wall between tenants to
// the queries alone.
func (d *DB) SkipsRowSecurity(ctx context.Context) (bool, error) {
	var skips bool
	err := d.Pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).
		Scan(&skips)
	return skips, err
}

// changed runs a write that must find a row.
func (t *tx) changed(ctx context.Context, sql string, args ...any) error {
	tag, err := t.tx.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return err
}

var _ store.Store = (*DB)(nil)
