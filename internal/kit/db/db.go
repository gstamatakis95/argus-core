// Package db is the database as the domains see it: rows of tables, in a scope, inside a transaction. Nothing here
// names a product. An adapter implements DB and Tx (about ten row operations) and registers the URL schemes it
// answers, so the database is chosen by its URL: postgres:// is db/pg, memory:// is db/mem. Everything above, the
// bitemporal store included, is written against these interfaces and runs on any adapter that passes db/dbtest.
package db

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Row is one row: column name to value.
type Row = expr.Row

// ColType is the kind of value a column holds.
type ColType int

const (
	// Text holds strings.
	Text ColType = iota
	// Integer holds whole numbers, read back as int64.
	Integer
	// Real holds float64.
	Real
	// Boolean holds true or false.
	Boolean
	// JSON holds any decoded JSON value.
	JSON
	// Time holds a time.Time, in UTC and to the microsecond.
	Time
	// Stamp holds an instant, which rows carry as ISO-8601 text in UTC to the microsecond.
	Stamp
	// Moment holds a point of valid time: like Stamp, but an instant at midnight UTC is the date alone.
	Moment
)

// Column is one column of a table.
type Column struct {
	Name string
	Type ColType
}

// Table is what an adapter needs to know of a table. Every table also has the columns tenant and namespace, which
// are part of its key and of every unique set of columns.
type Table struct {
	Name    string
	Columns []Column
	// Key is the column that identifies a row in its scope.
	Key string
	// Serial marks a key the database numbers itself, rising with every row.
	Serial bool
	// Global marks a table read across scopes, which holds no tenant data. One without a Key has one row per scope.
	Global bool
	// Unique lists further sets of columns that no two rows of a scope share.
	Unique [][]string
	// Index lists columns that rows are often looked up by, for adapters without a schema of their own.
	Index []string
}

// TypeOf returns the kind of a column, Text when it is unknown.
func (t *Table) TypeOf(col string) ColType {
	for _, c := range t.Columns {
		if c.Name == col {
			return c.Type
		}
	}
	return Text
}

// KeyCol is the column that Delete names the deleted rows by: the key, or the namespace of a table without one.
func (t *Table) KeyCol() string {
	return cmp.Or(t.Key, "namespace")
}

// Names lists the column names.
func (t *Table) Names() []string {
	out := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		out[i] = c.Name
	}
	return out
}

// Query selects rows: a filter, sort keys, a limit (0 is none) and the columns to return (empty is all).
type Query struct {
	Where expr.Expr
	Order []expr.Order
	Limit int
	Cols  []string
}

// Agg is one aggregate over a column: count, min, max or sum (count with no column counts rows).
type Agg struct {
	Fn  string
	Col string
}

// Group is one distinct combination of the grouping columns and the aggregates of its rows.
type Group struct {
	Keys []any
	Aggs []any
}

// Tx is a transaction confined to one scope. Rows it returns belong to the caller.
type Tx interface {
	// Select returns the rows that match a query.
	Select(ctx context.Context, t *Table, q Query) ([]Row, error)
	// Aggregate computes aggregates per combination of the by columns. Without by there is one group, also when
	// no row matches.
	Aggregate(ctx context.Context, t *Table, where expr.Expr, by []string, aggs ...Agg) ([]Group, error)
	// Insert writes rows with the named columns and returns them as stored.
	Insert(ctx context.Context, t *Table, cols []string, rows []Row) ([]Row, error)
	// InsertNew writes the rows whose key, and every unique set, is not taken, and says how many it wrote.
	InsertNew(ctx context.Context, t *Table, cols []string, rows []Row) (int, error)
	// Update sets values on the matching rows and returns them as they are after the change.
	Update(ctx context.Context, t *Table, where expr.Expr, vals Row) ([]Row, error)
	// Set is Update for callers that only need to know how many rows changed.
	Set(ctx context.Context, t *Table, where expr.Expr, vals Row) (int, error)
	// Delete removes the matching rows and returns their keys as text.
	Delete(ctx context.Context, t *Table, where expr.Expr) ([]string, error)
	// Lock takes a named lock until the transaction ends. Shared holders exclude only exclusive ones.
	Lock(ctx context.Context, name string, shared bool) error
	// LockWithin takes a named lock alone if it comes free within a wait, and says whether it did. The transaction
	// goes on either way. While it waits, new shared holders queue behind it, as they do behind Lock.
	LockWithin(ctx context.Context, name string, wait time.Duration) (bool, error)
}

// DB is the database of one domain: a named schema with tables of its own.
type DB interface {
	// Engine names the product the rows are in, for a status page.
	Engine() string
	// Schema names the domain's schema.
	Schema() string
	// Migrate brings the schema's tables up to date with the given migration files, merged in version order.
	Migrate(ctx context.Context, fsys ...fs.FS) error
	// InTx runs fn in a transaction confined to a scope, committed when fn returns nil. Inside fn the context
	// carries the transaction, so a nested InTx on the same schema joins it. It must be for the same scope, else it
	// fails with ErrOtherScope, unless the context is Looking. After a write that broke a key the transaction can
	// only end, and is undone.
	InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx Tx) error) error
	// Explain shows, for people to read, the statement a query would run.
	Explain(s scope.Scope, t *Table, q Query) string
	// Ping checks the connection.
	Ping(ctx context.Context) error
	// Drop removes the schema and everything in it.
	Drop(ctx context.Context) error
	// Close releases the connections.
	Close()
}

// lookingKey is the context key of Looking.
type lookingKey struct{}

// Looking is a context that may read another scope inside a transaction, such as the list of namespaces, which is in
// the default one. The transaction goes on in its own scope afterwards, and what it reads there it cannot change.
func Looking(ctx context.Context) context.Context { return context.WithValue(ctx, lookingKey{}, true) }

// Looks tells whether a context is Looking.
func Looks(ctx context.Context) bool {
	on, _ := ctx.Value(lookingKey{}).(bool)
	return on
}

// Opener opens one schema of the database a URL names, creating the schema when it is missing.
type Opener func(ctx context.Context, url, schema string) (DB, error)

var (
	// ErrNoURL is returned when no database URL is configured.
	ErrNoURL = errors.New("no database URL: set ARGUS_DATABASE_URL (memory:// needs no server)")
	// ErrDuplicate is wrapped by an insert that would break a key or a unique set.
	ErrDuplicate = errors.New("duplicate row")
	// ErrOtherScope is returned for a transaction of one scope inside a transaction of another.
	ErrOtherScope = errors.New("a transaction cannot change its tenant or namespace")
	// ErrLooking is returned for a write to another scope by a context that only looks there.
	ErrLooking = errors.New("another tenant or namespace can only be read here")

	openersMu sync.RWMutex
	openers   = map[string]Opener{}
	schemaRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
)

// Register makes an adapter answer a URL scheme. Adapters call it when they are imported.
func Register(scheme string, o Opener) {
	openersMu.Lock()
	defer openersMu.Unlock()
	openers[scheme] = o
}

// Open opens a schema with the adapter the URL's scheme names.
func Open(ctx context.Context, url, schema string) (DB, error) {
	if url == "" {
		return nil, ErrNoURL
	}
	if !schemaRe.MatchString(schema) {
		return nil, fmt.Errorf("bad schema name %q", schema)
	}
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	o := openers[scheme]
	openersMu.RUnlock()
	if o == nil {
		return nil, fmt.Errorf("no database adapter for %s://", scheme)
	}
	return o(ctx, url, schema)
}

// nul is the one character that Postgres refuses in a text and in JSON.
const nul = "\x00"

// CleanText leaves NUL characters out of a text and puts the replacement character for what is not UTF-8.
// Every adapter cleans what it writes, since an answer from outside may hold both.
func CleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), nul, "")
}

// cleanJSON is CleanText for every name and text in a decoded JSON value.
func cleanJSON(v any) any {
	switch x := v.(type) {
	case string:
		return CleanText(x)
	case []any:
		for i, e := range x {
			x[i] = cleanJSON(e)
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[CleanText(k)] = cleanJSON(e)
		}
		return out
	}
	return v
}

// Normalize rounds a value through JSON, so a value written and the same value read back compare equal.
func Normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	if bytes.Contains(b, []byte(`\u0000`)) {
		return cleanJSON(out)
	}
	return out
}

// Aggregates over rows in memory, for adapters and for reads of the past.

// Aggregate computes one aggregate over rows of a table.
func Aggregate(t *Table, rows []Row, a Agg) any {
	switch a.Fn {
	case "min", "max":
		return extreme(rows, a)
	case "sum":
		return sum(t, rows, a.Col)
	}
	n := int64(0)
	for _, r := range rows {
		if a.Col == "" || r[a.Col] != nil {
			n++
		}
	}
	return n
}

// extreme is the smallest or largest value of a column, nil without one.
func extreme(rows []Row, a Agg) any {
	var best any
	for _, r := range rows {
		v := r[a.Col]
		if v == nil {
			continue
		}
		d, ok := expr.Compare(v, best)
		if best == nil || (ok && ((a.Fn == "max" && d > 0) || (a.Fn == "min" && d < 0))) {
			best = v
		}
	}
	return best
}

// sum adds a column up: int64 for a column of whole numbers, else float64.
func sum(t *Table, rows []Row, col string) any {
	var whole int64
	var real float64
	for _, r := range rows {
		switch v := r[col].(type) {
		case int64:
			whole += v
		case float64:
			real += v
		}
	}
	if t.TypeOf(col) == Integer {
		return whole
	}
	return real + float64(whole)
}

// The first moment a table of a scope knows of.

// Earliest is the oldest value of a time column in a scope, zero when there is no row.
func Earliest(ctx context.Context, d DB, s scope.Scope, t *Table, col string) (time.Time, error) {
	var at time.Time
	err := d.InTx(ctx, s, func(ctx context.Context, tx Tx) error {
		got, err := tx.Aggregate(ctx, t, nil, nil, Agg{Fn: "min", Col: col})
		if err == nil && len(got) > 0 {
			at, _ = got[0].Aggs[0].(time.Time)
		}
		return err
	})
	return at, err
}

// Times in rows. A row holds a time as ISO-8601 text in UTC, which compares and prints as it is. A database holds a
// real timestamp. These helpers give both adapters one written form, so a value reads back the same from either.

// Timed tells whether a kind of column holds a time that rows carry as text.
func Timed(kind ColType) bool {
	return kind == Stamp || kind == Moment
}

// TimeText is a database's timestamp as a row of the kind holds it.
func TimeText(kind ColType, t time.Time) string {
	s := bitemporal.Micros(t)
	if kind == Moment {
		return bitemporal.Day(s)
	}
	return s
}

// Canon writes a value of a timed column in the one form it reads back in. Empty text is no time. A text
// is cleaned, and values of other columns pass through.
func Canon(kind ColType, v any) (any, error) {
	s, ok := v.(string)
	if ok && kind == Text {
		return CleanText(s), nil
	}
	if !ok || !Timed(kind) {
		return v, nil
	}
	if s == "" {
		return nil, nil
	}
	c, err := bitemporal.Canon(s)
	if err != nil {
		return nil, err
	}
	if kind == Moment {
		return bitemporal.Day(c), nil
	}
	return c, nil
}

// CanonExpr is a filter with the times it compares with in the form the rows have. Empty text comes before every
// time, so later than nothing means having a time at all.
func CanonExpr(t *Table, e expr.Expr) (expr.Expr, error) {
	switch x := e.(type) {
	case expr.Cmp:
		if x.Val == "" && Timed(t.TypeOf(x.Col)) && (x.Op == ">" || x.Op == ">=") {
			return expr.NotNull(x.Col), nil
		}
		v, err := Canon(t.TypeOf(x.Col), x.Val)
		x.Val = v
		return x, err
	case expr.OneOf:
		return canonOneOf(t, x)
	case expr.Listed:
		x.Name, x.Vals = CleanText(x.Name), slices.Clone(x.Vals)
		for i, v := range x.Vals {
			x.Vals[i] = CleanText(v)
		}
		return x, nil
	case expr.Within:
		of, err := CanonExpr(t, x.Where)
		x.Name, x.Where = CleanText(x.Name), of
		return x, err
	case expr.Junction:
		items := make([]expr.Expr, len(x.Items))
		for i, it := range x.Items {
			c, err := CanonExpr(t, it)
			if err != nil {
				return nil, err
			}
			items[i] = c
		}
		x.Items = items
		return x, nil
	case expr.Negation:
		of, err := CanonExpr(t, x.Of)
		x.Of = of
		return x, err
	}
	return e, nil
}

// canonOneOf is a membership test with its times and texts in the form the rows have. No row is at no time, so empty
// text drops out there. A field of a JSON column is compared as text.
func canonOneOf(t *Table, x expr.OneOf) (expr.Expr, error) {
	kind := t.TypeOf(x.Col)
	if x.Field != "" {
		kind = Text
	}
	if kind != Text && !Timed(kind) {
		return x, nil
	}
	vals := make([]any, 0, len(x.Vals))
	for _, v := range x.Vals {
		c, err := Canon(kind, v)
		if err != nil {
			return nil, err
		}
		if c != nil {
			vals = append(vals, c)
		}
	}
	x.Vals = vals
	return x, nil
}

// Upgrades of a whole database. A program names the schemas it needs with the files that make their tables. The adapter
// of the database tells what is missing, and brings all of it up to date at once or changes nothing.

var (
	// ErrNewer is wrapped when a newer argus changed the database in a way that this one cannot work with.
	ErrNewer = fault.Unavailable("a newer argus changed this database")
	// ErrOlder is wrapped when the database is from before the oldest version that can be upgraded.
	ErrOlder = errors.New("this database is too old")
)

// Part is one schema and the files that make its tables, as DB.Migrate takes them.
type Part struct {
	Schema string
	Files  []fs.FS
}

// State is how a database compares with a program.
type State struct {
	// Version changed the tables last. It is empty for a new database and for one that kept no note of it.
	Version string `json:"changed_by"`
	// New tells that there is nothing in the database yet.
	New bool `json:"new"`
	// Pending are the files that an upgrade would run, as schema/file.
	Pending []string `json:"pending"`
	// Newer are the files that a newer argus ran and this one does not know.
	Newer []string `json:"newer"`
	// OneWay tells that older versions cannot work with the database once Pending has run.
	OneWay bool `json:"one_way"`
}

// Upgrader is what an adapter offers whose databases outlive a program.
type Upgrader interface {
	// State compares without changing anything. When this program cannot use the database, the error says why.
	State(ctx context.Context, url string, parts []Part) (State, error)
	// Upgrade brings every part up to date in one transaction. version is noted beside what it changed.
	Upgrade(ctx context.Context, url, version string, parts []Part) error
}

// Comparer is what a database offers that a newer program may change while this one runs.
type Comparer interface {
	// Fits fails with ErrNewer when a newer argus changed any of the parts in a way that this program cannot work with.
	Fits(ctx context.Context, parts []Part) error
}

// upgraders are the adapters that offer it, by URL scheme.
var upgraders = map[string]Upgrader{}

// RegisterUpgrader makes an adapter answer for the databases of a URL scheme.
func RegisterUpgrader(scheme string, u Upgrader) {
	openersMu.Lock()
	defer openersMu.Unlock()
	upgraders[scheme] = u
}

// upgraderOf is the one for a URL, nil for a database that starts empty with every program.
func upgraderOf(url string) Upgrader {
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	defer openersMu.RUnlock()
	return upgraders[scheme]
}

// Look compares the database a URL names with the parts of a program.
func Look(ctx context.Context, url string, parts []Part) (State, error) {
	if url == "" {
		return State{}, ErrNoURL
	}
	if u := upgraderOf(url); u != nil {
		return u.State(ctx, url, parts)
	}
	return State{New: true}, nil
}

// Upgrade brings the database a URL names up to date with the parts of a program.
func Upgrade(ctx context.Context, url, version string, parts []Part) error {
	if url == "" {
		return ErrNoURL
	}
	if u := upgraderOf(url); u != nil {
		return u.Upgrade(ctx, url, version, parts)
	}
	return nil
}
