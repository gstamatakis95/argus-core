// Package db opens Postgres for one domain. Each domain owns a schema: its pool has search_path set to it, so a
// domain's SQL names its own tables only, and its goose migrations (plain SQL files embedded in the binary) run in
// it with their own version table. Every transaction sets the caller's scope as session settings that row-level
// security policies check.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

var schemaRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// DB is the pool of one domain's schema.
type DB struct {
	Pool   *pgxpool.Pool
	Schema string
}

// Open connects to url with search_path set to schema, creating the schema when it is missing.
func Open(ctx context.Context, url, schema string) (*DB, error) {
	if !schemaRe.MatchString(schema) {
		return nil, fmt.Errorf("bad schema name %q", schema)
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.Tracer = tracer{schema}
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

// Close closes the pool.
func (d *DB) Close() {
	d.Pool.Close()
}

// Migrate applies every pending migration of the given file systems, merged in version order, under a Postgres
// advisory lock so that replicas starting together do not race.
func (d *DB) Migrate(ctx context.Context, fsys ...fs.FS) error {
	merged, err := MergeFS(fsys...)
	if err != nil {
		return err
	}
	sqldb := stdlib.OpenDBFromPool(d.Pool)
	defer func() { _ = sqldb.Close() }()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqldb, merged, goose.WithSessionLocker(locker),
		goose.WithTableName("goose_db_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

// MergeFS joins the top-level .sql files of several file systems into one; two files with one name are an error.
func MergeFS(fsys ...fs.FS) (fs.FS, error) {
	out := fstest.MapFS{}
	for _, f := range fsys {
		entries, err := fs.ReadDir(f, ".")
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if _, dup := out[e.Name()]; dup {
				return nil, fmt.Errorf("migration %s appears twice", e.Name())
			}
			b, err := fs.ReadFile(f, e.Name())
			if err != nil {
				return nil, err
			}
			out[e.Name()] = &fstest.MapFile{Data: b}
		}
	}
	return out, nil
}

type txKey struct{ schema string }

// Querier is what both a pool and a transaction offer.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// InTx runs fn in a transaction confined to a scope. Inside fn the context carries the transaction, so a nested
// InTx on the same schema joins it instead of opening another.
func (d *DB) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := ctx.Value(txKey{d.Schema}).(pgx.Tx); ok {
		return fn(ctx, tx)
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
	if err := fn(context.WithValue(ctx, txKey{d.Schema}, tx), tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Ping checks the connection.
func (d *DB) Ping(ctx context.Context) error {
	return d.Pool.Ping(ctx)
}

// SQLDB opens a database/sql handle on the pool, for libraries that need one.
func (d *DB) SQLDB() *sql.DB {
	return stdlib.OpenDBFromPool(d.Pool)
}

// ErrNoURL is returned when no database URL is configured.
var ErrNoURL = errors.New("no database URL: set ARGUS_DATABASE_URL")
