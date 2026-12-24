// Package demo fills an empty database with sample data (argus demo): the synthetic corpus of a gold set, the planted
// scenario or the dated calls of a benchmark, a small team with work in flight, alerts, rules and mappings. It goes
// through the domains as a person or a source would. It is the only package outside benchmarks that reads their data.
package demo

import (
	"context"
	"encoding/json"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// Options say what the demo seeds.
type Options struct {
	GoldDir  string // the folder of the gold sets (benchmarks/gold)
	Domain   string // saas_support, insurance_claims, knowledge or temporal
	Alerts   bool   // also seed the alerts demo
	Backdate bool   // temporal only: learn each call the day after it took place
	Team     bool   // make the demo team members like any other, and not only names on what they did
	Log      func(format string, args ...any)
}

// seeder fills the scope of a context.
type seeder struct {
	*core.Domains
	o Options
}

// Seed fills an empty scope with the sample corpus and the demo team. A scope with documents is left as it is.
func Seed(ctx context.Context, all *core.Domains, o Options) error {
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	d := seeder{all, o}
	if n, err := d.Docs.Count(ctx, documents.Query{}); err != nil || n > 0 {
		if n > 0 {
			d.o.Log("this database already has documents, serving it as it is")
		}
		return err
	}
	if err := d.data(ctx); err != nil {
		return err
	}
	if d.o.Alerts {
		got, err := d.Alerts.SeedDemo(ctx, callReader{d: d})
		if err != nil {
			return err
		}
		b, _ := json.Marshal(got)
		d.o.Log("alerts: %s", b)
	}
	if err := d.rules(ctx); err != nil {
		return err
	}
	a, err := d.Aligner.For(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	if st, err := a.State(ctx); err != nil || st != nil {
		return err
	}
	st, err := a.Refresh(ctx, "demo")
	if err == nil {
		d.o.Log("alignment: %d candidate mappings", st.Suggestions)
	}
	return err
}

// data seeds the domain's data and its team.
func (d seeder) data(ctx context.Context) error {
	switch {
	case d.o.Domain == "knowledge":
		return d.knowledge(ctx)
	case d.o.Domain == "temporal" && d.o.Backdate:
		return d.backdated(ctx)
	case d.o.Domain == "temporal":
		return d.temporal(ctx)
	}
	return d.goldSet(ctx)
}
