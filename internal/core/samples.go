// The samples in the program: what loads one, and who gets the first one without asking.

package core

import (
	"context"
	"log/slog"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/samples"
)

// openSamples opens what fills a namespace with a sample, which goes through every other domain.
func (d *Domains) openSamples(_ context.Context, o Options) error {
	load := (&samples.Loader{Settings: d.Settings, Registry: d.RegStore, Ingest: d.Ingest,
		Knowledge: d.Knowledge, Extraction: d.Extraction, Alerts: d.Alerts, Aligner: d.Aligner, Docs: d.Docs,
		Review: d.Review, Access: d.Access, Records: d.Records, Clusters: d.Clusters, Taxonomies: d.Taxonomies,
		LiveDocs: d.LiveDocs, Reasoner: d.Reasoner, Rules: d.Rules, Tests: d.Tests}).Load
	if !o.Config.NoSample {
		d.Access.Opened = d.greet
	}
	d.Namespaces.Fill = func(ctx context.Context, sc scope.Scope, id, by string) error {
		return load(LearnHere(ctx), sc, id, by)
	}
	return nil
}

// Welcome loads the first sample for a tenant that nobody used yet, beside its empty default namespace. by is who will
// find the alerts of the sample. It tells whether it did, which is once per tenant at most.
func (d *Domains) Welcome(ctx context.Context, tenant, by string) (bool, error) {
	s := samples.All()[0]
	return d.Namespaces.Welcome(ctx, tenant, s.ID, s.Title, by)
}

// greet is Welcome for a workspace that somebody just made. The workspace is there without a sample too, so a failure
// is only logged.
func (d *Domains) greet(ctx context.Context, tenant, by string) {
	if _, err := d.Welcome(ctx, tenant, by); err != nil {
		slog.WarnContext(ctx, "a new workspace has no sample", "error", err)
	}
}
