// The demo: sample data to look around in, and what the browser suites run against.

package server

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/demo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Demo says what to seed.
type Demo struct {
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
	return demo.Seed(ctx, s.d, demo.Options{Domain: d.Domain, Backdate: d.Backdate,
		Alerts: !d.NoAlerts, Team: d.Team, Log: d.Log})
}

// Welcome loads the sample for whoever comes first, by the name of by, beside the empty default namespace. It does so
// once, and only where nobody did anything yet, so call it before Seed. A new workspace gets its sample by itself.
func (s *Server) Welcome(ctx context.Context, by string) error {
	_, err := s.d.Welcome(ctx, scope.Of(ctx).Tenant, by)
	return err
}
