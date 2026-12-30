// The demo subcommand: fill a fresh database with the sample corpus through the Go domains, then serve it.

package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	demos "github.com/gstamatakis95/argus-knowledge-base/internal/demo"
)

// demo seeds the demo data and serves the result unless --serve=false. The sample goes first, since the demo data makes
// the installation one that is used.
func demo(ctx context.Context, args []string, out io.Writer) error {
	var domain string
	var serveAfter, backdate, withAlerts, team bool
	s, err := parse("demo", args, func(fs *flag.FlagSet, s *setup) {
		serving(fs, s)
		fs.StringVar(&domain, "domain", "saas_support", "saas_support | insurance_claims | knowledge | temporal")
		fs.BoolVar(&backdate, "backdate", false,
			"temporal only: learn each call the day after it took place, so questions about past belief have an answer")
		fs.BoolVar(&withAlerts, "alerts", true, "add watches and a few calls that raise alerts")
		fs.BoolVar(&team, "team", false,
			"make the invented people of the demo members, to try how several people work together")
		fs.BoolVar(&serveAfter, "serve", true, "serve the workbench after seeding")
	})
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := s.greet(ctx, d); err != nil {
		return err
	}
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	if err := demos.Seed(ctx, d, demos.Options{Domain: domain, Alerts: withAlerts,
		Backdate: backdate, Team: team, Log: logf}); err != nil {
		return err
	}
	if !serveAfter {
		return nil
	}
	return runServer(ctx, d, s)
}
