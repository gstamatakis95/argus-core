// Package jobstest gives tests a work queue: in memory by default, and in a Postgres schema of its own when
// ARGUS_TEST_DATABASE_URL is set.
package jobstest

import (
	"os"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/pg"
)

// Store opens an empty queue.
func Store(t testing.TB) jobs.Store {
	t.Helper()
	if os.Getenv("ARGUS_TEST_DATABASE_URL") == "" {
		return mem.New()
	}
	return pg.Of(dbtest.Postgres(t, pg.Migrations()))
}
