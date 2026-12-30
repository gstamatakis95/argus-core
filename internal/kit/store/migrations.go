// The store's own migrations, which every domain applies before its own.

package store

import (
	"embed"
	"io/fs"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Wall is the migration that makes scope_wall(), for a domain that keeps its rows without a Store.
func Wall() fs.FS {
	return only{"00001_scope_wall.sql"}
}

// Migrations returns the migrations of a domain that keeps its rows in a Store: first the tables that a store of these
// tables needs, and then the domain's own, which are in the folder migrations.
func Migrations(own fs.FS, tables ...*Table) []fs.FS {
	base := only{"00001_scope_wall.sql", "00002_kv.sql"}
	if logs(tables) {
		base = append(base, "00003_versions.sql")
	}
	if hashes(tables) {
		base = append(base, "00004_blobs.sql")
	}
	return []fs.FS{base, Files(own)}
}

// Files is the folder migrations of a domain's embedded files.
func Files(own fs.FS) fs.FS {
	sub, err := fs.Sub(own, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// only is some of the store's migrations.
type only []string

// Open opens one of the files.
func (o only) Open(name string) (fs.File, error) {
	return Files(migrationFiles).Open(name)
}

// Glob names the files that match.
func (o only) Glob(string) ([]string, error) {
	return o, nil
}
