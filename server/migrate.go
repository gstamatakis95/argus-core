// Upgrades of the database from outside a running server: what one would do, and doing it before the processes start.

package server

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// Database is how a database compares with this version of core.
type Database = db.State

// ErrNewer is wrapped when a newer argus changed the database in a way that this version cannot work with.
var ErrNewer = db.ErrNewer

// Schemas names every Postgres schema core works in, for whoever grants a role its rights.
func Schemas() []string {
	all := core.Parts()
	out := make([]string, len(all))
	for i, p := range all {
		out[i] = p.Schema
	}
	return out
}

// Look compares a database with this version and changes nothing. The error says why this version cannot use the
// database, and the comparison is there all the same.
func Look(ctx context.Context, url string) (Database, error) {
	return db.Look(ctx, url, core.Parts())
}

// Migrate brings a database up to date in one transaction. The version of the program is noted beside what it changed.
func Migrate(ctx context.Context, url, version string) error {
	return db.Upgrade(ctx, url, version, core.Parts())
}
