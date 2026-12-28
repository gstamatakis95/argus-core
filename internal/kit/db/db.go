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
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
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
	// fails with ErrOtherScope. After a write that broke a key the transaction can only end, and is undone.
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

// Opener opens one schema of the database a URL names, creating the schema when it is missing.
type Opener func(ctx context.Context, url, schema string) (DB, error)

var (
	// ErrNoURL is returned when no database URL is configured.
	ErrNoURL = errors.New("no database URL: set ARGUS_DATABASE_URL (memory:// needs no server)")
	// ErrDuplicate is wrapped by an insert that would break a key or a unique set.
	ErrDuplicate = errors.New("duplicate row")
	// ErrOtherScope is returned for a transaction of one scope inside a transaction of another.
	ErrOtherScope = errors.New("a transaction cannot change its tenant or namespace")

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
