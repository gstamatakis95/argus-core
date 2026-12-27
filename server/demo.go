// The demo: sample data to look around in, and what the browser suites run against.

package server

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/demo"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Demo says what to seed.
type Demo struct {
	// GoldDir is the folder of the gold sets (benchmarks/gold in a checkout of argus-core).
	GoldDir string
	// Domain is saas_support, insurance_claims, knowledge or temporal.
	Domain string
	// Backdate learns each call the day after it took place (temporal only).
	Backdate bool
	// NoAlerts leaves out the watches and the calls that raise alerts.
	NoAlerts bool
	// Team makes the invented people of the demo members like any other. Without it they are only names on what they
	// did.
	Team bool
	// Log gets a line per step (nothing).
	Log func(format string, args ...any)
}

// Seed fills the context's scope, the default one when it has none, with the demo. A scope that has documents is
// left as it is.
func (s *Server) Seed(ctx context.Context, d Demo) error {
	if err := s.d.Search.Touch(ctx, scope.Of(ctx)); err != nil {
		return err
	}
	return demo.Seed(ctx, s.d, demo.Options{GoldDir: d.GoldDir, Domain: d.Domain, Backdate: d.Backdate,
		Alerts: !d.NoAlerts, Team: d.Team, Log: d.Log})
}
