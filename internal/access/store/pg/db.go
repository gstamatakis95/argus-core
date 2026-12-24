// Package pg keeps the access domain in Postgres: one schema, goose migrations embedded in
// the binary, and transactions that bind the caller to the session settings the row-level security policies read.
package pg

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/gstamatakis95/argus-core/internal/access/store"
)

//go:embed migrations/*.sql
var migrations embed.FS

var schemaRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// DB is the pool of the access schema.
type DB struct {
	Pool   *pgxpool.Pool
	Schema string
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
			slog.Info("the database role skips row-level security, a plain role adds a second wall between workspaces")
		}
		return d, nil
	}
	store.Register("postgres", open)
	store.Register("postgresql", open)
}

// Open connects with search_path set to schema, creating the schema when it is missing.
func Open(ctx context.Context, url, schema string) (*DB, error) {
	if !schemaRe.MatchString(schema) {
		return nil, fmt.Errorf("bad schema name %q", schema)
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := ensureSchema(ctx, pool, schema); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{Pool: pool, Schema: schema}, nil
}

// ensureSchema creates the schema when it is missing, so a role without CREATE rights can open one that exists.
func ensureSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var exists bool
	err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&exists)
	if err != nil || exists {
		return err
	}
	_, err = pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize())
	return err
}

// Follow keeps every later change of a grant in the outbox.
func (d *DB) Follow() { d.follow = true }

// Close closes the pool.
func (d *DB) Close() {
	d.Pool.Close()
}

// Migrate applies the pending migrations under a Postgres advisory lock, so replicas starting together do not race.
func (d *DB) Migrate(ctx context.Context) error {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	sqldb := stdlib.OpenDBFromPool(d.Pool)
	defer func() { _ = sqldb.Close() }()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqldb, sub,
		goose.WithSessionLocker(locker), goose.WithTableName(d.Schema+".goose_db_version"))
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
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
