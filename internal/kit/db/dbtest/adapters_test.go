// Both adapters against the contract.

package dbtest_test

import (
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/db/mem"
)

// TestMemory runs the contract in memory.
func TestMemory(t *testing.T) {
	dbtest.Run(t, func(t *testing.T) db.DB {
		return mem.Open("memory://"+t.Name(), "contract")
	})
}

// TestPostgres runs the contract on the test server.
func TestPostgres(t *testing.T) {
	dbtest.Run(t, func(t *testing.T) db.DB { return dbtest.Postgres(t, dbtest.Migrations) })
}
