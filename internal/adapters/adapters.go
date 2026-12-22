// Package adapters links every database and queue adapter core ships into a program. The URL then decides which
// one runs: postgres:// needs a server, memory:// needs nothing. A new adapter is one more import here.
package adapters

import (
	_ "github.com/gstamatakis95/argus-core/internal/kit/db/mem"   // memory:// for the domains' tables
	_ "github.com/gstamatakis95/argus-core/internal/kit/db/pg"    // postgres:// for the domains' tables
	_ "github.com/gstamatakis95/argus-core/internal/kit/jobs/mem" // memory:// for the work queue
	_ "github.com/gstamatakis95/argus-core/internal/kit/jobs/pg"  // postgres:// for the work queue
)
