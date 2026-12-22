// The demo: sample data to look around in, and what the browser suites run against.

package server

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/gateway"
)

// Demo says what to seed.
type Demo struct {
	// GoldDir is the folder of the gold sets (benchmarks/gold in a checkout of argus-core).
	GoldDir string
	// Domain is saas_support, insurance_claims, knowledge or temporal.
	Domain string
	// Backdate learns each call the day after it took place (temporal only).
	Backdate bool
	// Log gets a line per step (nothing).
	Log func(format string, args ...any)
}

// Seed fills the context's scope, the default one when it has none, with the demo; a scope that has documents is
// left as it is.
func (s *Server) Seed(ctx context.Context, d Demo) error {
	return s.d.Demo(ctx, gateway.DemoOptions{GoldDir: d.GoldDir, Domain: d.Domain, Backdate: d.Backdate,
		Alerts: alerts.DemoEnabled(), Log: d.Log})
}
