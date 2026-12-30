// Package pg is the Postgres adapter of kit/db, on pgx. Each domain owns a Postgres schema: its pool has search_path
// set to it, so a statement names its own tables only, and its migrations (plain SQL files embedded in the binary) run
// in it and are noted in its table migrations. Every transaction sets the caller's scope as session settings
// that row-level security checks, and every statement names the scope too.
package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// DB is the pool of one domain's schema.
type DB struct {
	Pool    *pgxpool.Pool
	schema  string
	uncount func() // stops reporting the connections
}

var _ db.DB = (*DB)(nil)

// init answers the two Postgres URL schemes.
func init() {
	opener := func(ctx context.Context, url, schema string) (db.DB, error) {
		d, err := Open(ctx, url, schema)
		if err != nil {
			return nil, err
		}
		return d, nil
	}
	db.Register("postgres", opener)
	db.Register("postgresql", opener)
}

// Open connects to url with search_path set to schema, creating the schema when it is missing.
func Open(ctx context.Context, url, schema string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	cfg.ConnConfig.Tracer = tracer{schema}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := ensureSchema(ctx, pool, schema); err != nil {
		pool.Close()
		return nil, err
	}
	d := &DB{Pool: pool, schema: schema}
	d.uncount = telemetry.AddGaugeSource(d.connections)
	return d, nil
}

// ensureSchema creates the schema when it is missing, so a role without CREATE rights can open one that exists.
// Two of these statements at once can fail in Postgres, so it runs under the lock of the migrations.
func ensureSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var exists bool
	err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&exists)
	if err != nil || exists {
		return err
	}
	return alone(ctx, pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+quote(schema))
		return err
	})
}

// Engine is postgresql.
func (d *DB) Engine() string {
	return "postgresql"
}

// Schema names the Postgres schema.
func (d *DB) Schema() string {
	return d.schema
}

// Close closes the pool.
func (d *DB) Close() {
	d.uncount()
	d.Pool.Close()
}

// Ping checks the connection.
func (d *DB) Ping(ctx context.Context) error {
	return d.Pool.Ping(ctx)
}

// Drop removes the schema and everything in it.
func (d *DB) Drop(ctx context.Context) error {
	_, err := d.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+quote(d.schema)+" CASCADE")
	return err
}

// txKey is the context key of a schema's open transaction.
type txKey struct{ d *DB }

// open is a transaction the context carries, with the scope its session settings name.
type open struct {
	tx    pgx.Tx
	scope scope.Scope
}

// Raw runs fn in a transaction confined to a scope, for statements only Postgres can answer (recursive walks,
// trigrams). It joins the transaction the context carries. Code outside an adapter package uses InTx.
func (d *DB) Raw(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if o, ok := ctx.Value(txKey{d}).(open); ok {
		if o.scope != s {
			return db.ErrOtherScope
		}
		return fn(ctx, o.tx)
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('argus.tenant', $1, true), set_config('argus.namespace', $2, true)",
		s.Tenant, s.Namespace); err != nil {
		return err
	}
	if err := fn(context.WithValue(ctx, txKey{d}, open{tx, s}), tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// InTx runs fn in a transaction confined to a scope.
func (d *DB) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) error {
	return d.Raw(ctx, s, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &tx{pg: raw, scope: s})
	})
}
