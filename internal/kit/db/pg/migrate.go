// The migrator: applies the numbered .sql files of a schema that it has not seen yet, each in a transaction of its own,
// and keeps their numbers in the table migrations.

package pg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockID is the advisory lock of the migrations. Every version of argus takes the same one.
const lockID int64 = 4097083626

// How long a migrator waits for another one, and how long it tries to give the lock back.
const (
	lockWait   = 5 * time.Minute
	unlockWait = 5 * time.Second
)

// migration is one file.
type migration struct {
	version int64
	name    string
	sql     string
}

// Migrate applies every pending migration of the given file systems, merged in version order, one starter at a time.
// A schema of v0.3.0 is brought over first (upgrade.go).
func (d *DB) Migrate(ctx context.Context, fsys ...fs.FS) error {
	all, err := readMigrations(fsys...)
	if err != nil {
		return err
	}
	return alone(ctx, d.Pool, func(conn *pgx.Conn) error {
		if err := d.bringOver(ctx, conn, all, fsys); err != nil {
			return fmt.Errorf("bring over the schema %s of an earlier argus, which stays as it was: %w", d.schema, err)
		}
		table := quote(d.schema) + ".migrations"
		done, err := applied(ctx, conn, table)
		if err != nil {
			return err
		}
		for _, m := range all {
			if slices.Contains(done, m.version) {
				continue
			}
			err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return m.apply(ctx, tx, table) })
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// alone runs fn while no other process makes or migrates a schema of this database. It works on a connection of its
// own, whose end gives the lock back whatever happened. It also gives the lock back by itself, since a pooler between
// argus and Postgres may keep its own connection open.
func alone(ctx context.Context, pool *pgxpool.Pool, fn func(conn *pgx.Conn) error) error {
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer func() {
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockWait)
		defer cancel()
		_, _ = conn.Exec(last, "SELECT pg_advisory_unlock($1)", lockID)
		_ = conn.Close(last)
	}()
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	if _, err := conn.Exec(wait, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return fmt.Errorf("wait for another process that is migrating this database: %w", err)
	}
	return fn(conn)
}

// applied reads the versions a schema has, and makes the table for them the first time.
func applied(ctx context.Context, conn *pgx.Conn, table string) ([]int64, error) {
	if there, err := exists(ctx, conn, table); err != nil {
		return nil, err
	} else if !there {
		return nil, noted(ctx, conn, table)
	}
	rows, err := conn.Query(ctx, "SELECT version FROM "+table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// runner is a connection or a transaction.
type runner interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// exists tells whether there is a table with this name.
func exists(ctx context.Context, on runner, table string) (bool, error) {
	var there bool
	err := on.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&there)
	return there, err
}

// noted makes the table that the applied migrations are noted in.
func noted(ctx context.Context, on runner, table string) error {
	_, err := on.Exec(ctx, "CREATE TABLE "+table+" (version bigint PRIMARY KEY, name text NOT NULL, "+
		"applied_at timestamptz NOT NULL DEFAULT now())")
	return err
}

// apply runs a migration and notes it. The caller's transaction makes sure that a file that fails leaves nothing.
func (m migration) apply(ctx context.Context, tx pgx.Tx, table string) error {
	_, err := tx.Exec(ctx, m.sql)
	if err == nil {
		_, err = tx.Exec(ctx, "INSERT INTO "+table+" (version, name) VALUES ($1, $2)", m.version, m.name)
	}
	if err != nil {
		return fmt.Errorf("migration %s: %w", m.name, err)
	}
	return nil
}

// readMigrations reads the top-level .sql files of several file systems in the order of their versions. All of them are
// read before the first one runs.
func readMigrations(fsys ...fs.FS) ([]migration, error) {
	var out []migration
	for _, f := range fsys {
		names, err := fs.Glob(f, "*.sql")
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if name == upgradeFile {
				continue
			}
			m, err := readMigration(f, name)
			if err != nil {
				return nil, fmt.Errorf("migration %s: %w", name, err)
			}
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("migrations %s and %s have the same number", out[i-1].name, out[i].name)
		}
	}
	return out, nil
}

// readMigration reads one file, whose name starts with its version, as in 00100_things.sql.
func readMigration(f fs.FS, name string) (migration, error) {
	number, _, _ := strings.Cut(name, "_")
	version, err := strconv.ParseInt(number, 10, 64)
	if err != nil || version < 1 {
		return migration{}, errors.New("the name does not start with a number and _")
	}
	text, err := fs.ReadFile(f, name)
	if err == nil && strings.Contains(string(text), "+goose") {
		err = errors.New("it has marks of goose, and all of a file is run here")
	}
	return migration{version: version, name: name, sql: string(text)}, err
}
