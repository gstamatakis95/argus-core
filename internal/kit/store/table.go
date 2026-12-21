// Table definitions. The SQL migration of a domain is the schema; a Table tells the store how to read, version and
// snapshot it: its columns and their kinds, its key, and which columns are hashed or dropped in versions.

package store

import (
	"context"
	"slices"
)

// ColType is the kind of value a column holds.
type ColType int

const (
	// Text is a text column (strings and ISO-8601 times).
	Text ColType = iota
	// Integer is a bigint column.
	Integer
	// Real is a double precision column.
	Real
	// Boolean is a boolean column.
	Boolean
	// JSON is a jsonb column.
	JSON
)

// Column is one column of a table.
type Column struct {
	Name string
	Type ColType
}

// ValidFunc derives the valid interval of a row that does not state one.
type ValidFunc func(ctx context.Context, s *Store, r Row, tx string) (from, to string)

// Table describes one table of a domain.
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

// colType returns the kind of a column, Text when unknown.
func (t *Table) colType(col string) ColType {
	for _, c := range t.Columns {
		if c.Name == col {
			return c.Type
		}
	}
	return Text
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
		out = append(out, Column{Name: pairs[i].(string), Type: pairs[i+1].(ColType)})
	}
	return out
}
