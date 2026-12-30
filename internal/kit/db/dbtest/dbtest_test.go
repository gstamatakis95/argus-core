// Both adapters against the contract.

package dbtest_test

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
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

// TestNoServer checks that a server that does not answer gives an error and no database, so a caller that closes what
// it has opened so far can tell.
func TestNoServer(t *testing.T) {
	d, err := db.Open(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable", "test")
	if err == nil || d != nil {
		t.Fatalf("got %v, %v", d, err)
	}
}
