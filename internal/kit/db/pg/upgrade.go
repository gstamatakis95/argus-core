// Bringing a schema of v0.3.0 over to the tables of today. Those schemas grew over many files, whose numbers
// are in the table goose_db_version. The old schema is moved aside, the first migrations make the tables as in a new
// database, the rows are copied, and the old schema goes. All of it is one transaction, so when anything fails the old
// schema is as it was.

package pg

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	// firstTables is the number of the file that makes the first tables of a schema. What a later file changes is not
	// in the rows of an old schema yet, so it runs after they were copied.
	firstTables = 100
	// upgradeFile holds what a domain does to its rows after they were copied. {old} stands for the old schema.
	upgradeFile = "upgrade.sql"
)

// oldest is the last file of each schema in v0.3.0. Schemas that came later have none.
var oldest = map[string]int64{"access": 2, "alerts": 101, "align": 103, "answertests": 110, "argus_ops": 3,
	"clusters": 100, "extraction": 103, "ingest": 104, "knowledge": 105, "livedocs": 100, "llm": 6, "reasoner": 100,
	"records": 100, "registry": 102, "review": 170, "rules": 100, "search": 130, "settings": 100}

// sharedColumns lists the tables of a new schema in the order they were made, so that a table comes after those it
// refers to, each with the columns that the table of the same name in the old schema has too.
const sharedColumns = `SELECT c.relname, array_agg(quote_ident(a.attname) ORDER BY a.attnum)
	FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
	JOIN pg_class o ON o.relname = c.relname AND o.relkind = 'r' AND o.relnamespace = $2::regnamespace
	JOIN pg_attribute b ON b.attrelid = o.oid AND b.attname = a.attname AND NOT b.attisdropped
	WHERE c.relkind = 'r' AND c.relnamespace = $1::regnamespace GROUP BY c.oid ORDER BY c.oid`

// numbered lists the sequences of a new schema, each with the one of the same column in the old schema.
const numbered = `SELECT ARRAY[s.new, s.old] FROM (
	SELECT pg_get_serial_sequence(format('%I.%I', $1::text, c.relname), a.attname) AS new,
		CASE WHEN to_regclass(format('%I.%I', $2::text, c.relname)) IS NOT NULL
			THEN pg_get_serial_sequence(format('%I.%I', $2::text, c.relname), a.attname) END AS old
	FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
	WHERE c.relkind = 'r' AND c.relnamespace = quote_ident($1)::regnamespace) s
	WHERE s.new IS NOT NULL AND s.old IS NOT NULL`

// copied is a table to copy.
type copied struct {
	name string
	cols []string
}

// bringOver replaces the schema of an earlier argus. It does nothing to a new one.
func (d *DB) bringOver(ctx context.Context, conn *pgx.Conn, all []migration, fsys []fs.FS) error {
	if there, err := exists(ctx, conn, quote(d.schema)+".goose_db_version"); err != nil || !there {
		return err
	}
	if err := recent(ctx, conn); err != nil {
		return err
	}
	after, err := readUpgrades(fsys)
	if err != nil {
		return err
	}
	old := d.schema + "_before"
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := aside(ctx, tx, d.schema, old); err != nil {
			return err
		}
		table := quote(d.schema) + ".migrations"
		if err := noted(ctx, tx, table); err != nil {
			return err
		}
		for _, m := range all {
			if m.version > firstTables {
				continue
			}
			if err := m.apply(ctx, tx, table); err != nil {
				return err
			}
		}
		if err := copyRows(ctx, tx, d.schema, old, strings.ReplaceAll(after, "{old}", quote(old))); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DROP SCHEMA "+quote(old)+" CASCADE")
		return err
	})
}

// recent refuses a database from before v0.3.0. It looks at every schema, so that none was changed when one is refused.
func recent(ctx context.Context, conn *pgx.Conn) error {
	for schema, want := range oldest {
		table := quote(schema) + ".goose_db_version"
		if there, err := exists(ctx, conn, table); err != nil {
			return err
		} else if !there {
			continue
		}
		var last int64
		if err := conn.QueryRow(ctx, "SELECT coalesce(max(version_id), 0) FROM "+table).Scan(&last); err != nil {
			return err
		}
		if last < want {
			return errors.New("it is from before v0.3.0. Start argus v0.3.0 on it once, and then this one")
		}
	}
	return nil
}

// readUpgrades joins the upgrade files.
func readUpgrades(fsys []fs.FS) (string, error) {
	var out strings.Builder
	for _, f := range fsys {
		text, err := fs.ReadFile(f, upgradeFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		out.Write(text)
	}
	return out.String(), nil
}

// aside renames a schema and makes an empty one in its place. It locks the tables first, so that an argus that still
// runs on them writes nothing that is not copied.
func aside(ctx context.Context, tx pgx.Tx, schema, old string) error {
	var tables string
	err := tx.QueryRow(ctx, `SELECT string_agg(format('%I.%I', schemaname, tablename), ', ') FROM pg_tables
		WHERE schemaname = $1`, schema).Scan(&tables)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "LOCK TABLE "+tables+" IN ACCESS EXCLUSIVE MODE; ALTER SCHEMA "+quote(schema)+" RENAME TO "+
		quote(old)+"; CREATE SCHEMA "+quote(schema))
	return err
}

// copyRows copies the columns that both schemas have, runs what the domain does to them, and lets the numbers that
// Postgres gives go on where they were. Row-level security holds for the owner of a table too, so it is lifted for the
// owner meanwhile.
func copyRows(ctx context.Context, tx pgx.Tx, schema, old, after string) error {
	rows, err := tx.Query(ctx, sharedColumns, quote(schema), quote(old))
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c copied, err error) {
		return c, r.Scan(&c.name, &c.cols)
	})
	if err != nil {
		return err
	}
	if _, err := lift(ctx, tx, old); err != nil {
		return err
	}
	walled, err := lift(ctx, tx, schema)
	if err != nil {
		return err
	}
	for _, t := range tables {
		cols := strings.Join(t.cols, ", ")
		name := "." + quote(t.name)
		_, err := tx.Exec(ctx, "INSERT INTO "+quote(schema)+name+" ("+cols+
			") OVERRIDING SYSTEM VALUE SELECT "+cols+" FROM "+quote(old)+name)
		if err != nil {
			return fmt.Errorf("copy %s: %w", t.name, err)
		}
	}
	if _, err := tx.Exec(ctx, after); err != nil {
		return err
	}
	if err := goOn(ctx, tx, schema, old); err != nil {
		return err
	}
	for _, name := range walled {
		_, err := tx.Exec(ctx, "ALTER TABLE "+quote(schema)+"."+quote(name)+" FORCE ROW LEVEL SECURITY")
		if err != nil {
			return err
		}
	}
	return nil
}

// lift lets the owner of the tables of a schema see all of their rows, and names the tables where that was not so.
func lift(ctx context.Context, tx pgx.Tx, schema string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT relname FROM pg_class WHERE relnamespace = $1::regnamespace AND relkind = 'r'
		AND relforcerowsecurity`, quote(schema))
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		_, err := tx.Exec(ctx, "ALTER TABLE "+quote(schema)+"."+quote(name)+" NO FORCE ROW LEVEL SECURITY")
		if err != nil {
			return nil, err
		}
	}
	return names, nil
}

// goOn sets the sequences of a schema to where those of the old one were, which may be past every row that is left.
func goOn(ctx context.Context, tx pgx.Tx, schema, old string) error {
	rows, err := tx.Query(ctx, numbered, schema, old)
	if err != nil {
		return err
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if _, err := tx.Exec(ctx, "SELECT setval($1::regclass, last_value, is_called) FROM "+p[1], p[0]); err != nil {
			return err
		}
	}
	return nil
}
