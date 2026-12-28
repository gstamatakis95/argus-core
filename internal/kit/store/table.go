// Table definitions. The SQL migration of a domain is the schema. A Table tells the store how to read, version and
// snapshot it: its columns and their kinds, its key, the values a new row starts
// with, and which columns are hashed or dropped in versions.

package store

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// colType is the kind of value a column holds.
type colType = db.ColType

// The kinds of column.
const (
	Text    = db.Text
	Integer = db.Integer
	Real    = db.Real
	Boolean = db.Boolean
	JSON    = db.JSON
	Stamp   = db.Stamp
	Moment  = db.Moment
)

// Column is one column of a table.
type Column = db.Column

// Query selects rows: a filter, sort keys, a limit (0 is none) and the columns to return (empty is all).
type Query = db.Query

// ValidFunc derives the valid interval of a row that does not state one.
type ValidFunc func(ctx context.Context, s *Store, r Row, tx string) (from, to string)

// Table describes one table of a domain. Past names the text columns that the version log has an index on, so that a
// read of the past by one of them needs no whole snapshot.
type Table struct {
	Name        string
	Columns     []Column
	Key         string
	Unversioned bool
	Serial      bool
	World       bool
	Hashed      []string
	Dropped     []string
	ValidOf     ValidFunc
	SnapshotFix func(Row)
	IDPrefix    string
	Defaults    Row
	Index       []string
	Unique      [][]string
	Past        []string
}

// Spec describes the table to a database adapter.
func (t *Table) Spec() *db.Table {
	return &db.Table{Name: t.Name, Columns: t.Columns, Key: t.KeyCol(), Serial: t.Serial, Index: t.Index,
		Unique: t.Unique}
}

// Has tells whether the table has a column.
func (t *Table) Has(col string) bool {
	return slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == col })
}

// KeyCol is the key column: Key, or "id".
func (t *Table) KeyCol() string {
	if t.Key != "" {
		return t.Key
	}
	return "id"
}

// Versioned tells whether writes to the table append versions.
func (t *Table) Versioned() bool {
	return !t.Unversioned
}

// prefix is the id prefix of new rows: IDPrefix, or the first three letters of the name.
func (t *Table) prefix() string {
	if t.IDPrefix != "" {
		return t.IDPrefix
	}
	return t.Name[:min(3, len(t.Name))]
}

// names lists the column names.
func (t *Table) names() []string {
	out := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		out[i] = c.Name
	}
	return out
}

// Cols builds a column list from name and type pairs, for compact table definitions.
func Cols(pairs ...any) []Column {
	out := make([]Column, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Column{Name: pairs[i].(string), Type: pairs[i+1].(colType)})
	}
	return out
}
