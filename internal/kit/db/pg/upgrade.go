// Bringing tables up to date. Everything that a program needs is compared with what the database noted, and what is
// missing runs in one transaction, so a database is wholly at one version or at the other. A program whose files are
// older than the database goes on when all that it does not know was additive. Else it is refused, and those that run
// already lose their connections.

package pg

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// lockID is the advisory lock of the upgrades. Every version of argus takes the same one.
const lockID int64 = 4097083626

// How long an upgrade waits for another one, how long it tries to give the lock back, and how long it tries to get the
// tables that others use. It asks for a table only for a moment, then lets go of all it has and starts over after a
// pause. Else a program that holds one table while it wants the next would wait for the upgrade, and the upgrade for
// the program.
const (
	lockWait   = 5 * time.Minute
	unlockWait = 5 * time.Second
	tablesWait = time.Minute
	tableWait  = "SET LOCAL lock_timeout = '1s'"
	pause      = 200 * time.Millisecond
)

// program is the name that the connections of argus have in Postgres, or start with.
const program = "argus"

// stopOthers ends the connections of every other argus of this role. One that waits for the lock of the upgrades is a
// new one that starts.
const stopOthers = `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database()
	AND usename = current_user AND pid <> pg_backend_pid() AND application_name LIKE '` + program + `%'
	AND wait_event IS DISTINCT FROM 'advisory'`

// runner is a connection or a transaction.
type runner interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// note is what a schema remembers of a file that ran. Notes of before v0.4.0 know neither the program nor whether older
// ones can go on.
type note struct {
	Version int64
	Name    string
	At      time.Time
	Program string
	OneWay  bool
}

// step is what one schema lacks.
type step struct {
	schema string
	files  []fs.FS
	todo   []migration
	notes  []note
	newer  []note
	fresh  bool // the schema has no tables yet
	old    bool // the schema is one of v0.3.0
}

// upgrader answers for the databases on Postgres.
type upgrader struct{}

// State compares a database with a program.
func (upgrader) State(ctx context.Context, url string, parts []db.Part) (db.State, error) {
	conn, err := connect(ctx, url)
	if err != nil {
		return db.State{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, st, err := look(ctx, conn, parts)
	return st, err
}

// Upgrade brings a database up to date and ends the connections of programs that cannot work with it any more.
func (upgrader) Upgrade(ctx context.Context, url, version string, parts []db.Part) error {
	conn, err := connect(ctx, url)
	if err != nil {
		return err
	}
	return alone(ctx, conn, parts, func(steps []step, st db.State) error {
		slog.InfoContext(ctx, "upgrading the database", "from", st.Version, "to", version, "new", st.New,
			"files", len(st.Pending), "older_versions_can_go_on", !st.OneWay)
		if err := run(ctx, conn, version, steps); err != nil || !st.OneWay {
			return err
		}
		_, err := conn.Exec(ctx, stopOthers)
		return err
	})
}

// Migrate applies every pending migration of the given file systems to this schema alone.
func (d *DB) Migrate(ctx context.Context, fsys ...fs.FS) error {
	all, err := readMigrations(fsys...)
	if err != nil {
		return err
	}
	pooled, err := d.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	err = alone(ctx, conn, []db.Part{{Schema: d.schema, Files: fsys}}, func(steps []step, _ db.State) error {
		return run(ctx, conn, "", steps)
	})
	if err == nil && len(all) > 0 {
		d.known.Store(&all)
	}
	return err
}

// fits refuses a new connection to a schema that a newer argus changed since this one started.
func (d *DB) fits(ctx context.Context, conn *pgx.Conn) error {
	known := d.known.Load()
	if known == nil {
		return nil
	}
	notes, err := noted(ctx, conn, d.schema)
	if err != nil {
		return err
	}
	return refused(unknown(notes, *known))
}

// connect opens one connection.
func connect(ctx context.Context, url string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	named(cfg)
	return pgx.ConnectConfig(ctx, cfg)
}

// named sets what every connection of argus has.
func named(cfg *pgx.ConnConfig) {
	cfg.RuntimeParams["timezone"] = "UTC"
	if cfg.RuntimeParams["application_name"] == "" {
		cfg.RuntimeParams["application_name"] = program
	}
}

// alone runs fn with what the database lacks, if anything, while no other process upgrades it, and closes the
// connection. It looks before it asks for the lock, since most starts find nothing to do.
func alone(ctx context.Context, conn *pgx.Conn, parts []db.Part, fn func(steps []step, st db.State) error) error {
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, st, err := look(ctx, conn, parts); err != nil || len(st.Pending) == 0 {
		return err
	}
	return locked(ctx, conn, func() error {
		steps, st, err := look(ctx, conn, parts)
		if err != nil || len(st.Pending) == 0 {
			return err
		}
		return fn(steps, st)
	})
}

// locked runs fn under the lock of the upgrades. It gives the lock back by itself, since a pooler between argus and
// Postgres may keep its own connection open.
func locked(ctx context.Context, conn *pgx.Conn, fn func() error) error {
	defer func() {
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockWait)
		defer cancel()
		_, _ = conn.Exec(last, "SELECT pg_advisory_unlock($1)", lockID)
	}()
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	if _, err := conn.Exec(wait, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return fmt.Errorf("wait for another process that is upgrading this database: %w", err)
	}
	return fn()
}

// look finds out what each part lacks. It fails when this program cannot use the database, and tells its state also
// then.
func look(ctx context.Context, on runner, parts []db.Part) ([]step, db.State, error) {
	st := db.State{New: true, Pending: []string{}, Newer: []string{}}
	steps := make([]step, len(parts))
	var last time.Time
	var newer []note
	old := false
	for i, p := range parts {
		s, err := lacks(ctx, on, p)
		if err != nil {
			return nil, st, fmt.Errorf("schema %s: %w", p.Schema, err)
		}
		steps[i], old = s, old || s.old
		newer = append(newer, s.newer...)
		s.add(&st)
		for _, n := range s.notes {
			if n.At.After(last) {
				last, st.Version = n.At, n.Program
			}
		}
	}
	if old {
		st.Version = "v0.3.0"
		if err := recent(ctx, on); err != nil {
			st.Version = ""
			return nil, st, err
		}
	}
	return steps, st, refused(newer)
}

// add counts a step into the state of the database.
func (s step) add(st *db.State) {
	st.New = st.New && s.fresh
	for _, m := range s.todo {
		st.Pending = append(st.Pending, s.schema+"/"+m.name)
		st.OneWay = st.OneWay || s.old || !s.fresh && !m.additive
	}
	for _, n := range s.newer {
		st.Newer = append(st.Newer, s.schema+"/"+n.Name)
	}
}

// lacks compares one schema with its files.
func lacks(ctx context.Context, on runner, p db.Part) (step, error) {
	all, err := readMigrations(p.Files...)
	if err != nil {
		return step{}, err
	}
	s := step{schema: p.Schema, files: p.Files, todo: all}
	there, err := exists(ctx, on, quote(p.Schema)+".migrations")
	if err != nil {
		return s, err
	}
	if !there {
		s.old, err = exists(ctx, on, quote(p.Schema)+".goose_db_version")
		s.fresh = !s.old
		return s, err
	}
	if s.notes, err = noted(ctx, on, p.Schema); err != nil {
		return s, err
	}
	s.todo, s.newer = nil, unknown(s.notes, all)
	names := map[int64]string{}
	for _, n := range s.notes {
		names[n.Version] = n.Name
	}
	for _, m := range all {
		ran, ok := names[m.version]
		if ok && ran != m.name {
			return s, fmt.Errorf("the database ran %s, and this argus has %s in its place", ran, m.name)
		}
		if !ok {
			s.todo = append(s.todo, m)
		}
	}
	return s, nil
}

// unknown are the notes of files that a program does not have.
func unknown(notes []note, all []migration) []note {
	known := map[int64]bool{}
	for _, m := range all {
		known[m.version] = true
	}
	var out []note
	for _, n := range notes {
		if !known[n.Version] {
			out = append(out, n)
		}
	}
	return out
}

// refused is the error for files of a newer argus, nil when this program can go on without knowing them.
func refused(newer []note) error {
	for _, n := range newer {
		if n.OneWay {
			start := "the newest version"
			if n.Program != "" {
				start = n.Program + " or a later one"
			}
			return fmt.Errorf("%w: it ran %s, and this version cannot work with what that did. Start %s, "+
				"or restore the backup from before", db.ErrNewer, n.Name, start)
		}
	}
	return nil
}

// run brings the schemas up to date in one transaction, and tries again while others use the tables.
func run(ctx context.Context, conn *pgx.Conn, version string, steps []step) error {
	end := time.Now().Add(tablesWait)
	err := once(ctx, conn, version, steps)
	for inUse(err) && time.Now().Before(end) && ctx.Err() == nil {
		time.Sleep(pause)
		err = once(ctx, conn, version, steps)
	}
	if inUse(err) {
		return fmt.Errorf("nothing was changed, because another program uses a table. Stop every argus on this "+
			"database and try again: %w", err)
	}
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	return nil
}

// inUse tells whether a statement did not get a table. It waited too long (55P03), or two waited for each other
// (40P01).
func inUse(err error) bool {
	var said *pgconn.PgError
	return errors.As(err, &said) && (said.Code == "55P03" || said.Code == "40P01")
}

// once is one try of run.
func once(ctx context.Context, conn *pgx.Conn, version string, steps []step) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, tableWait); err != nil {
			return err
		}
		for _, s := range steps {
			if err := s.run(ctx, tx, version); err != nil {
				return fmt.Errorf("upgrade the schema %s: %w", s.schema, err)
			}
		}
		return nil
	})
}

// run brings one schema up to date.
func (s step) run(ctx context.Context, tx pgx.Tx, version string) error {
	if len(s.todo) == 0 {
		return nil
	}
	if s.fresh {
		if err := makeSchema(ctx, tx, s.schema); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+quote(s.schema)); err != nil {
		return err
	}
	if s.old {
		return s.bringOver(ctx, tx, version)
	}
	if err := makeNotes(ctx, tx, s.schema); err != nil {
		return err
	}
	for _, m := range s.todo {
		if err := m.apply(ctx, tx, s.schema, version); err != nil {
			return err
		}
	}
	return nil
}

// makeSchema makes a schema that is not there. A role without CREATE rights can use one that is.
func makeSchema(ctx context.Context, on runner, schema string) error {
	var there bool
	err := on.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&there)
	if err == nil && !there {
		_, err = on.Exec(ctx, "CREATE SCHEMA "+quote(schema))
	}
	return err
}

// exists tells whether there is a table with this name.
func exists(ctx context.Context, on runner, table string) (bool, error) {
	var there bool
	err := on.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&there)
	return there, err
}

// makeNotes makes the table migrations, or adds what it did not have before v0.4.0.
func makeNotes(ctx context.Context, on runner, schema string) error {
	table := quote(schema) + ".migrations"
	_, err := on.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+table+" (version bigint PRIMARY KEY, name text NOT NULL, "+
		"applied_at timestamptz NOT NULL DEFAULT now()); ALTER TABLE "+table+
		" ADD COLUMN IF NOT EXISTS program text NOT NULL DEFAULT '', "+
		"ADD COLUMN IF NOT EXISTS one_way boolean NOT NULL DEFAULT true")
	return err
}

// noted reads the notes of a schema.
func noted(ctx context.Context, on runner, schema string) ([]note, error) {
	rows, err := on.Query(ctx, `SELECT version, name, applied_at, coalesce(to_jsonb(m) ->> 'program', ''),
		coalesce((to_jsonb(m) ->> 'one_way')::boolean, true) FROM `+quote(schema)+`.migrations m ORDER BY version`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[note])
}

// apply runs a migration and notes it.
func (m migration) apply(ctx context.Context, tx pgx.Tx, schema, version string) error {
	_, err := tx.Exec(ctx, m.sql)
	if err == nil {
		_, err = tx.Exec(ctx, "INSERT INTO "+quote(schema)+".migrations (version, name, applied_at, program, one_way) "+
			"VALUES ($1, $2, clock_timestamp(), $3, $4)", m.version, m.name, version, !m.additive)
	}
	if err != nil {
		return fmt.Errorf("migration %s: %w", m.name, err)
	}
	return nil
}
