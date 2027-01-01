// Package pg is the Postgres adapter of kit/db, on pgx. Each domain owns a Postgres schema: its pool has search_path
// set to it, so a statement names its own tables only, and its migrations (plain SQL files embedded in the binary) run
// in it and are noted in its table migrations. Every transaction sets the caller's scope as session settings
// that row-level security checks, and every statement names the scope too.
package pg

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// DB is the pool of one domain's schema.
type DB struct {
	Pool    *pgxpool.Pool
	schema  string
	uncount func()                      // stops reporting the connections
	known   atomic.Pointer[[]migration] // the files of this program, once Migrate has run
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
	db.RegisterUpgrader("postgres", upgrader{})
	db.RegisterUpgrader("postgresql", upgrader{})
}

// Open connects to url with search_path set to schema, creating the schema when it is missing.
func Open(ctx context.Context, url, schema string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	named(cfg.ConnConfig)
	cfg.ConnConfig.Tracer = tracer{schema}
	d := &DB{schema: schema}
	cfg.AfterConnect = d.fits
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := ensureSchema(ctx, pool, schema); err != nil {
		pool.Close()
		return nil, err
	}
	d.Pool = pool
	d.uncount = telemetry.AddGaugeSource(d.connections)
	return d, nil
}

// ensureSchema creates the schema when it is missing. Two of these statements at once can fail in Postgres, so it runs
// under the lock of the upgrades.
func ensureSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var there bool
	err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&there)
	if err != nil || there {
		return err
	}
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return locked(ctx, conn, func() error { return makeSchema(ctx, conn, schema) })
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
		switch {
		case o.scope == s:
			return fn(ctx, o.tx)
		case db.Looks(ctx):
			return d.look(ctx, o.tx, s, fn)
		}
		return db.ErrOtherScope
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

// look reads another scope inside an open transaction. It does so behind a savepoint that is always rolled back, which
// also brings back the scope of the transaction and its right to write. It takes no second connection, for which
// callers that each hold one could wait for each other.
func (d *DB) look(ctx context.Context, outer pgx.Tx, s scope.Scope, fn func(ctx context.Context, tx pgx.Tx) error) (
	err error) {
	tx, err := outer.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if back := tx.Rollback(context.WithoutCancel(ctx)); err == nil {
			err = back
		}
	}()
	if _, err := tx.Exec(ctx, "SELECT set_config('argus.tenant', $1, true), set_config('argus.namespace', $2, true), "+
		"set_config('transaction_read_only', 'on', true)", s.Tenant, s.Namespace); err != nil {
		return err
	}
	return fn(context.WithValue(ctx, txKey{d}, open{tx, s}), tx)
}

// InTx runs fn in a transaction confined to a scope.
func (d *DB) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) error {
	return d.Raw(ctx, s, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &tx{pg: raw, scope: s})
	})
}

// The files that make the tables of a schema: reading them, and what the first line of one says about older programs.

// migration is one file. After one that is not additive, programs from before it cannot work with the schema.
type migration struct {
	version  int64
	name     string
	sql      string
	additive bool
}

// additiveMark starts the first line of a file that programs from before it do not notice.
const additiveMark = "-- additive:"

var (
	comments = regexp.MustCompile(`(?m)--.*$`)
	// adds are the statements that such a file may have.
	adds = regexp.MustCompile(`(?is)^(CREATE TABLE|CREATE INDEX|SELECT scope_wall\(|ALTER TABLE \S+ ADD )`)
	// binds are the words that make a new column more than an addition.
	binds = regexp.MustCompile(`(?i)\b(DROP|ALTER COLUMN|RENAME|CONSTRAINT|UNIQUE|PRIMARY|CHECK|REFERENCES)\b`)
	never = regexp.MustCompile(`(?i)\bNOT NULL\b`)
	given = regexp.MustCompile(`(?i)\bDEFAULT\b`)
)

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
	b, err := fs.ReadFile(f, name)
	if err != nil {
		return migration{}, err
	}
	m := migration{version: version, name: name, sql: string(b), additive: strings.HasPrefix(string(b), additiveMark)}
	if strings.Contains(m.sql, "+goose") {
		return m, errors.New("it has marks of goose, and all of a file is run here")
	}
	if m.additive {
		return m, onlyAdds(m.sql)
	}
	return m, nil
}

// onlyAdds refuses a file that says it is additive and does more than add tables, indexes and columns that an older
// program can leave out.
func onlyAdds(sql string) error {
	for s := range strings.SplitSeq(comments.ReplaceAllString(sql, ""), ";") {
		s = strings.Join(strings.Fields(s), " ")
		column := strings.HasPrefix(strings.ToUpper(s), "ALTER")
		must := len(never.FindAllString(s, -1)) > len(given.FindAllString(s, -1))
		if s != "" && !adds.MatchString(s) || column && (binds.MatchString(s) || must) {
			return fmt.Errorf("it says %q, and an older argus would notice this: %s", additiveMark, s)
		}
	}
	return nil
}

// The row operations as SQL. Values travel as positional parameters, encoded by the kind of their column.

// batch is how many rows one INSERT carries.
const batch = 500

// tx is one Postgres transaction in a scope.
type tx struct {
	pg    pgx.Tx
	scope scope.Scope
}

// quote quotes an identifier.
func quote(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

// quoted quotes and joins column names.
func quoted(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = quote(c)
	}
	return strings.Join(out, ", ")
}

// scoped adds the scope to a filter, except on a table read across scopes. A time in the filter that is none is left
// for Postgres to refuse.
func scoped(s scope.Scope, t *db.Table, where expr.Expr) expr.Expr {
	if c, err := db.CanonExpr(t, where); err == nil {
		where = c
	}
	if t.Global {
		return expr.And(where)
	}
	return expr.And(expr.Eq("tenant", s.Tenant), expr.Eq("namespace", s.Namespace), where)
}

// selectSQL builds a SELECT.
func selectSQL(s scope.Scope, t *db.Table, q db.Query, args *[]any) string {
	cols := q.Cols
	if len(cols) == 0 {
		cols = t.Names()
		if t.Global {
			cols = append([]string{"tenant", "namespace"}, cols...)
		}
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s%s", quoted(cols), quote(t.Name),
		where(scoped(s, t, q.Where), args), order(q.Order, filled(t.Key, q.Where)))
	if q.Limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", q.Limit)
	}
	return sql
}

// Explain is the SELECT of a query with its values written in. It is never run.
func (d *DB) Explain(s scope.Scope, t *db.Table, q db.Query) string {
	var args []any
	sql := selectSQL(s, t, q, &args)
	for i := len(args); i > 0; i-- {
		lit := "'" + strings.ReplaceAll(fmt.Sprint(args[i-1]), "'", "''") + "'"
		sql = strings.ReplaceAll(sql, fmt.Sprintf("$%d", i), lit)
	}
	return sql
}

// kindOf is the kind of a result column by name.
type kindOf func(name string) db.ColType

// rows runs a statement that returns rows.
func (x *tx) rows(ctx context.Context, sql string, args []any, kind kindOf) ([]db.Row, error) {
	rows, err := x.pg.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, kind)
}

// Select returns the rows that match a query.
func (x *tx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	var args []any
	return x.rows(ctx, selectSQL(x.scope, t, q, &args), args, t.TypeOf)
}

// aggSQL renders one aggregate. Sums keep the kind of their column.
func aggSQL(t *db.Table, a db.Agg) string {
	if a.Col == "" {
		return "count(*)"
	}
	switch a.Fn {
	case "min", "max":
		return a.Fn + "(" + quote(a.Col) + ")"
	case "sum":
		cast := "float8"
		if t.TypeOf(a.Col) == db.Integer {
			cast = "bigint"
		}
		return "coalesce(sum(" + quote(a.Col) + "), 0)::" + cast
	}
	return "count(" + quote(a.Col) + ")"
}

// onlyEnds tells whether every aggregate is the smallest or the largest value of a column.
func onlyEnds(aggs []db.Agg) bool {
	for _, a := range aggs {
		if a.Col == "" || a.Fn != "min" && a.Fn != "max" {
			return false
		}
	}
	return len(aggs) > 0
}

// endsSQL reads the smallest or largest values of a scope from the ends of their indexes. Asked for as aggregates,
// Postgres reads every row of the scope while it has no statistics of a table that grows quickly.
func endsSQL(t *db.Table, cond string, aggs []db.Agg) string {
	cols := make([]string, len(aggs))
	for i, a := range aggs {
		dir := "ASC"
		if a.Fn == "max" {
			dir = "DESC"
		}
		c := quote(a.Col)
		cols[i] = fmt.Sprintf("(SELECT %s FROM %s WHERE %s AND %s IS NOT NULL ORDER BY %s %s LIMIT 1) AS a%d",
			c, quote(t.Name), cond, c, c, dir, i)
	}
	return "SELECT " + strings.Join(cols, ", ")
}

// Aggregate computes aggregates per combination of the by columns.
func (x *tx) Aggregate(ctx context.Context, t *db.Table, w expr.Expr, by []string, aggs ...db.Agg) ([]db.Group,
	error) {
	cols, kinds := make([]string, 0, len(by)+len(aggs)), map[string]db.ColType{}
	for i, c := range by {
		kinds[fmt.Sprintf("k%d", i)] = t.TypeOf(c)
		cols = append(cols, fmt.Sprintf("%s AS k%d", quote(c), i))
	}
	for i, a := range aggs {
		kinds[fmt.Sprintf("a%d", i)] = t.TypeOf(a.Col)
		cols = append(cols, fmt.Sprintf("%s AS a%d", aggSQL(t, a), i))
	}
	var args []any
	cond := where(scoped(x.scope, t, w), &args)
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(cols, ", "), quote(t.Name), cond)
	if len(by) > 0 {
		sql += " GROUP BY " + quoted(by)
	}
	if w == nil && len(by) == 0 && onlyEnds(aggs) {
		sql = endsSQL(t, cond, aggs)
	}
	rows, err := x.rows(ctx, sql, args, func(name string) db.ColType { return kinds[name] })
	if err != nil {
		return nil, err
	}
	out := make([]db.Group, len(rows))
	for i, r := range rows {
		for j := range by {
			out[i].Keys = append(out[i].Keys, r[fmt.Sprintf("k%d", j)])
		}
		for j := range aggs {
			out[i].Aggs = append(out[i].Aggs, r[fmt.Sprintf("a%d", j)])
		}
	}
	return out, nil
}

// whole lists every column that this program knows by name. A later version may add others while this one runs, and
// a statement with * that was prepared before then fails.
func whole(t *db.Table) string {
	return quoted(append([]string{"tenant", "namespace"}, t.Names()...))
}

// insertSQL builds an INSERT of rows that share the same columns.
func (x *tx) insertSQL(t *db.Table, cols []string, rows []db.Row, args *[]any) string {
	groups := make([]string, len(rows))
	for i, r := range rows {
		ph := make([]string, 0, len(cols)+2)
		for _, v := range []any{x.scope.Tenant, x.scope.Namespace} {
			*args = append(*args, v)
			ph = append(ph, fmt.Sprintf("$%d", len(*args)))
		}
		for _, c := range cols {
			*args = append(*args, encode(t, c, r[c]))
			ph = append(ph, fmt.Sprintf("$%d", len(*args)))
		}
		groups[i] = "(" + strings.Join(ph, ", ") + ")"
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES %s", quote(t.Name),
		quoted(append([]string{"tenant", "namespace"}, cols...)), strings.Join(groups, ", "))
}

// Insert writes rows and returns them as stored.
func (x *tx) Insert(ctx context.Context, t *db.Table, cols []string, rows []db.Row) ([]db.Row, error) {
	var out []db.Row
	for start := 0; start < len(rows); start += batch {
		var args []any
		sql := x.insertSQL(t, cols, rows[start:min(len(rows), start+batch)], &args) + " RETURNING " + whole(t)
		got, err := x.rows(ctx, sql, args, t.TypeOf)
		if err != nil {
			return nil, fmt.Errorf("insert into %s: %w", t.Name, plain(err))
		}
		out = append(out, got...)
	}
	return out, nil
}

// InsertNew writes the rows that break no key or unique index.
func (x *tx) InsertNew(ctx context.Context, t *db.Table, cols []string, rows []db.Row) (int, error) {
	n := 0
	for start := 0; start < len(rows); start += batch {
		var args []any
		sql := x.insertSQL(t, cols, rows[start:min(len(rows), start+batch)], &args) + " ON CONFLICT DO NOTHING"
		tag, err := x.pg.Exec(ctx, sql, args...)
		if err != nil {
			return n, fmt.Errorf("insert into %s: %w", t.Name, err)
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// updateSQL builds an UPDATE.
func (x *tx) updateSQL(t *db.Table, w expr.Expr, vals db.Row, args *[]any) string {
	cols := make([]string, 0, len(vals))
	for c := range vals {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	sets := make([]string, len(cols))
	for i, c := range cols {
		*args = append(*args, encode(t, c, vals[c]))
		sets[i] = fmt.Sprintf("%s = $%d", quote(c), len(*args))
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", quote(t.Name), strings.Join(sets, ", "),
		where(scoped(x.scope, t, w), args))
}

// Update sets values on the matching rows and returns them.
func (x *tx) Update(ctx context.Context, t *db.Table, w expr.Expr, vals db.Row) ([]db.Row, error) {
	var args []any
	sql := x.updateSQL(t, w, vals, &args) + " RETURNING " + whole(t)
	rows, err := x.rows(ctx, sql, args, t.TypeOf)
	if err != nil {
		return nil, fmt.Errorf("update %s: %w", t.Name, plain(err))
	}
	return rows, nil
}

// Set sets values on the matching rows and counts them.
func (x *tx) Set(ctx context.Context, t *db.Table, w expr.Expr, vals db.Row) (int, error) {
	var args []any
	sql := x.updateSQL(t, w, vals, &args)
	tag, err := x.pg.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("update %s: %w", t.Name, plain(err))
	}
	return int(tag.RowsAffected()), nil
}

// Delete removes the matching rows and returns their keys.
func (x *tx) Delete(ctx context.Context, t *db.Table, w expr.Expr) ([]string, error) {
	var args []any
	sql := fmt.Sprintf("DELETE FROM %s WHERE %s RETURNING %s::text", quote(t.Name),
		where(scoped(x.scope, t, w), &args), quote(t.KeyCol()))
	rows, err := x.pg.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("delete from %s: %w", t.Name, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Lock takes an advisory lock until the transaction ends.
func (x *tx) Lock(ctx context.Context, name string, shared bool) error {
	fn := "pg_advisory_xact_lock"
	if shared {
		fn = "pg_advisory_xact_lock_shared"
	}
	_, err := x.pg.Exec(ctx, "SELECT "+fn+"(hashtextextended($1, 0))", name)
	return err
}

// noLock is the code of a lock that did not come free within lock_timeout.
const noLock = "55P03"

// LockWithin takes an advisory lock alone within a wait. The try is a savepoint, so that running out of time leaves the
// transaction as it was, and the limit does not outlive it.
func (x *tx) LockWithin(ctx context.Context, name string, wait time.Duration) (bool, error) {
	err := pgx.BeginFunc(ctx, x.pg, func(try pgx.Tx) error {
		_, err := try.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)",
			fmt.Sprintf("%dms", max(1, wait.Milliseconds())))
		if err != nil {
			return err
		}
		if err := (&tx{pg: try, scope: x.scope}).Lock(ctx, name, false); err != nil {
			return err
		}
		_, err = try.Exec(ctx, "SET LOCAL lock_timeout = DEFAULT")
		return err
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == noLock {
		return false, nil
	}
	return err == nil, err
}

// plain wraps a broken key or unique index in db.ErrDuplicate.
func plain(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return fmt.Errorf("%w: %w", db.ErrDuplicate, err)
	}
	return err
}

// collect reads every row of a result into maps.
func collect(rows pgx.Rows, kind kindOf) ([]db.Row, error) {
	defer rows.Close()
	fields := rows.FieldDescriptions()
	var out []db.Row
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		r := make(db.Row, len(fields))
		for i, f := range fields {
			r[f.Name] = decode(kind(f.Name), vals[i])
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// decode turns driver values into the value kinds rows hold.
func decode(kind db.ColType, v any) any {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case float32:
		return float64(x)
	case time.Time:
		if db.Timed(kind) {
			return db.TimeText(kind, x)
		}
		return x.UTC()
	}
	return v
}

// encode prepares a value for a column. A string bound for a JSON column is sent as a JSON string, since the
// driver would take its text for JSON. Times travel as text too, and Postgres reads them in UTC. A text is cleaned.
func encode(t *db.Table, col string, v any) any {
	kind := t.TypeOf(col)
	if v == "" && db.Timed(kind) {
		return nil
	}
	if s, ok := v.(string); ok && kind == db.Text {
		return db.CleanText(s)
	}
	if v == nil || kind != db.JSON {
		return v
	}
	n := db.Normalize(v)
	if s, ok := n.(string); ok {
		b, _ := json.Marshal(s)
		return string(b)
	}
	return n
}

// What the database reports: a span for the statements of something that is traced, how long each statement took, and
// the open connections. A span carries the statement as written, with its placeholders and never their values.

// tracer reports every statement.
type tracer struct{ schema string }

// endKey carries the function that ends the report of a statement.
type endKey struct{}

// TraceQueryStart begins the report, when telemetry is on.
func (t tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !telemetry.Enabled() {
		return ctx
	}
	start := time.Now()
	ctx, end := telemetry.Span(ctx, "postgres.query", d.SQL, map[string]string{"schema": t.schema})
	return context.WithValue(ctx, endKey{}, func(err error) {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		end(err)
		telemetry.Timed(ctx, "argus.db.latency", start, map[string]string{"schema": t.schema,
			"operation": operation(d.SQL), "outcome": telemetry.OutcomeOf(err)})
	})
}

// TraceQueryEnd ends it with the statement's outcome.
func (t tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if end, ok := ctx.Value(endKey{}).(func(error)); ok {
		end(d.Err)
	}
}

// operations are the statements a metric tells apart.
var operations = []string{"select", "with", "insert", "update", "delete", "copy", "begin", "commit", "rollback"}

// operation is the first word of a statement for a metric, or other.
func operation(sql string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(sql), " ")
	if word = strings.ToLower(word); slices.Contains(operations, word) {
		return word
	}
	return "other"
}

// connections reports the open connections of the pool.
func (d *DB) connections() {
	s := d.Pool.Stat()
	for state, n := range map[string]int32{"used": s.AcquiredConns(), "idle": s.IdleConns()} {
		telemetry.Gauge("argus.db.connections", float64(n), map[string]string{"schema": d.schema, "state": state})
	}
}

// Bringing tables up to date. Everything that a program needs is compared with what the database noted, and what is
// missing runs in one transaction, so a database is wholly at one version or at the other. A program whose files are
// older than the database goes on when all that it does not know was additive. Else it is refused, and those that run
// already lose their connections.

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

// Fits asks in one statement whether a newer argus changed a schema of the program in a way that this one cannot work
// with, since each schema refuses its own connections only.
func (d *DB) Fits(ctx context.Context, parts []db.Part) error {
	var sql []string
	var newer []note
	known := map[string]bool{}
	for _, p := range parts {
		sql = append(sql, fmt.Sprintf("SELECT '%s/' || version || '_', %s FROM %s.migrations m WHERE %s", p.Schema,
			noteColumns, quote(p.Schema), noteOneWay))
		for _, f := range p.Files {
			names, err := fs.Glob(f, "*.sql")
			if err != nil {
				return err
			}
			for _, name := range names {
				number, _, _ := strings.Cut(name, "_")
				known[p.Schema+"/"+strings.TrimLeft(number, "0")+"_"] = true
			}
		}
	}
	rows, err := d.Pool.Query(ctx, strings.Join(sql, " UNION ALL "))
	if err != nil {
		return err
	}
	var at string
	var n note
	_, err = pgx.ForEachRow(rows, []any{&at, &n.Version, &n.Name, &n.At, &n.Program, &n.OneWay}, func() error {
		if !known[at] {
			newer = append(newer, n)
		}
		return nil
	})
	return errors.Join(err, refused(newer))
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

// The columns of a note, whatever the table of an older argus has.
const (
	noteOneWay  = "coalesce((to_jsonb(m) ->> 'one_way')::boolean, true)"
	noteColumns = "version, name, applied_at, coalesce(to_jsonb(m) ->> 'program', ''), " + noteOneWay
)

// noted reads the notes of a schema.
func noted(ctx context.Context, on runner, schema string) ([]note, error) {
	rows, err := on.Query(ctx, "SELECT "+noteColumns+" FROM "+quote(schema)+".migrations m ORDER BY version")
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

// Bringing a schema of v0.3.0 over to the tables of today. Those schemas grew over many files, whose numbers
// are in the table goose_db_version. The old schema is moved aside, the first migrations make the tables as in a new
// database, the rows are copied, and the old schema goes.

const (
	// firstTables is the number of the file that makes the first tables of a schema. What a later file changes is not
	// in the rows of an old schema yet, so it runs after they were copied.
	firstTables = 100
	// upgradeFile holds what a domain does to its rows after they were copied. {old} stands for the old schema.
	upgradeFile = "upgrade.sql"
)

// oldest is the last file of each schema in v0.3.0. Schemas that came later have none.
var oldest = map[string]int64{"access": 2, "alerts": 101, "answertests": 110, "argus_ops": 3,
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

// bringOver replaces a schema of v0.3.0.
func (s step) bringOver(ctx context.Context, tx pgx.Tx, version string) error {
	after, err := readUpgrades(s.files)
	if err != nil {
		return err
	}
	old := s.schema + "_before"
	if err := aside(ctx, tx, s.schema, old); err != nil {
		return err
	}
	if err := makeNotes(ctx, tx, s.schema); err != nil {
		return err
	}
	later := slices.IndexFunc(s.todo, func(m migration) bool { return m.version > firstTables })
	if later < 0 {
		later = len(s.todo)
	}
	for _, m := range s.todo[:later] {
		if err := m.apply(ctx, tx, s.schema, version); err != nil {
			return err
		}
	}
	if err := copyRows(ctx, tx, s.schema, old, strings.ReplaceAll(after, "{old}", quote(old))); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DROP SCHEMA "+quote(old)+" CASCADE"); err != nil {
		return err
	}
	for _, m := range s.todo[later:] {
		if err := m.apply(ctx, tx, s.schema, version); err != nil {
			return err
		}
	}
	return nil
}

// recent refuses a database from before v0.3.0. It looks at every schema, so that none was changed when one is refused.
func recent(ctx context.Context, on runner) error {
	for schema, want := range oldest {
		table := quote(schema) + ".goose_db_version"
		if there, err := exists(ctx, on, table); err != nil {
			return err
		} else if !there {
			continue
		}
		var last int64
		if err := on.QueryRow(ctx, "SELECT coalesce(max(version_id), 0) FROM "+table).Scan(&last); err != nil {
			return err
		}
		if last < want {
			return fmt.Errorf("%w: it is from before v0.3.0. Start argus v0.3.0 on it once, and then this one",
				db.ErrOlder)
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

// Filters and sort keys as SQL.

// where renders a filter, appending its values to args. A nil filter is true.
func where(e expr.Expr, args *[]any) string {
	switch x := e.(type) {
	case nil:
		return "TRUE"
	case expr.Cmp:
		*args = append(*args, x.Val)
		return fmt.Sprintf("%s %s $%d", quote(x.Col), x.Op, len(*args))
	case expr.Null:
		if x.Not {
			return quote(x.Col) + " IS NOT NULL"
		}
		return quote(x.Col) + " IS NULL"
	case expr.OneOf:
		return oneOf(x, args)
	case expr.Listed:
		return listed(x, args)
	case expr.Within:
		*args = append(*args, x.Name)
		return fmt.Sprintf("EXISTS (SELECT 1 FROM jsonb_array_elements(%s -> $%d) AS items(%s) WHERE %s)", quote(x.Col),
			len(*args), quote(expr.Item), where(x.Where, args))
	case expr.Junction:
		return junction(x, args)
	case expr.Negation:
		return "(" + where(x.Of, args) + ") IS NOT TRUE"
	}
	panic(fmt.Sprintf("pg: no SQL for filter %T", e))
}

// oneOf renders a membership test as = ANY of an array parameter. A field of a JSON column compares as text, with its
// name written out, so that an index on it is used.
func oneOf(x expr.OneOf, args *[]any) string {
	if len(x.Vals) == 0 {
		return "FALSE"
	}
	col := quote(x.Col)
	if x.Field != "" {
		col = fmt.Sprintf("(%s->>'%s')", col, strings.ReplaceAll(x.Field, "'", "''"))
	}
	*args = append(*args, x.Vals)
	return fmt.Sprintf("%s = ANY($%d)", col, len(*args))
}

// listed renders a test of the texts under a name in a JSON column. Whether there are any, and whether one is a value
// letter for letter, a GIN index on the column answers.
func listed(x expr.Listed, args *[]any) string {
	arg := func(v any) string {
		*args = append(*args, v)
		return fmt.Sprintf("$%d", len(*args))
	}
	col := quote(x.Col)
	if x.Name != "" && x.Test == expr.Has {
		return col + " ? " + arg(x.Name)
	}
	parts := make([]string, 0, len(x.Vals))
	if x.Name != "" && x.Test == expr.Is {
		for _, v := range x.Vals {
			parts = append(parts, fmt.Sprintf("%s @> jsonb_build_object(%s::text, jsonb_build_array(%s::text))", col,
				arg(x.Name), arg(v)))
		}
		return "(" + cmp.Or(strings.Join(parts, " OR "), "FALSE") + ")"
	}
	if x.Test == expr.Has {
		parts = append(parts, "TRUE")
	}
	for _, v := range x.Vals {
		parts = append(parts, passes(x.Test, v, arg))
	}
	texts := "jsonb_each(" + col + ") n, jsonb_array_elements_text(n.value) t"
	if x.Name != "" {
		texts = "jsonb_array_elements_text(" + col + " -> " + arg(x.Name) + ") t"
	}
	return "EXISTS (SELECT 1 FROM " + texts + " WHERE " + cmp.Or(strings.Join(parts, " OR "), "FALSE") + ")"
}

// passes renders the test of one text t against a value.
func passes(test expr.Test, v string, arg func(v any) string) string {
	op := ">="
	if test == expr.UpTo {
		op = "<="
	}
	switch {
	case test == expr.Is:
		return "t = " + arg(v)
	case test == expr.Contains:
		return "strpos(lower(t), lower(" + arg(v) + ")) > 0"
	case expr.IsNumber(v):
		return fmt.Sprintf("CASE WHEN t ~ '%s' THEN t::numeric %s %s::text::numeric ELSE FALSE END", expr.NumberShape,
			op, arg(v))
	case expr.IsDate(v):
		return fmt.Sprintf(`(t ~ '%s' AND left(t, %d) COLLATE "C" %s %s)`, expr.DateShape, len(v), op, arg(v))
	}
	return "FALSE"
}

// junction renders AND or OR over the parts.
func junction(j expr.Junction, args *[]any) string {
	op, none := " AND ", "TRUE"
	if j.Any {
		op, none = " OR ", "FALSE"
	}
	if len(j.Items) == 0 {
		return none
	}
	parts := make([]string, len(j.Items))
	for i, e := range j.Items {
		parts[i] = "(" + where(e, args) + ")"
	}
	return strings.Join(parts, op)
}

// order renders sort keys the way expr.Sort orders rows: nulls first ascending, last descending. An index has them the
// other way round, so Postgres cannot read rows in its order and sorts them all, for every page anew. That is why nulls
// are left out for a column that has none in the rows that are asked for.
func order(keys []expr.Order, filled map[string]bool) string {
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, len(keys))
	for i, o := range keys {
		way, nulls := " ASC", " NULLS FIRST"
		if o.Desc {
			way, nulls = " DESC", " NULLS LAST"
		}
		if filled[o.Col] {
			nulls = ""
		}
		parts[i] = quote(o.Col) + way + nulls
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

// filled are the columns that have a value in every row that passes a filter: the key, and those that the filter
// compares with a value.
func filled(key string, e expr.Expr) map[string]bool {
	out := map[string]bool{key: true}
	mark(e, out)
	return out
}

// mark notes the columns that a filter compares with a value, in each part that a row has to pass.
func mark(e expr.Expr, out map[string]bool) {
	switch x := e.(type) {
	case expr.Cmp:
		out[x.Col] = true
	case expr.Null:
		if x.Not {
			out[x.Col] = true
		}
	case expr.Junction:
		if x.Any {
			return
		}
		for _, part := range x.Items {
			mark(part, out)
		}
	}
}
