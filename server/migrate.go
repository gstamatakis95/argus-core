// Migrations: every domain's schema and the queue's, applied in one go before the processes start.

package server

import (
	"context"
	"fmt"
	"io/fs"

	access "github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	jobspg "github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
)

// schema is one Postgres schema and its migrations.
type schema struct {
	name string
	fs   []fs.FS
}

// schemas lists every schema but that of the access domain, whose store migrates itself.
func schemas() []schema {
	return []schema{
		{jobs.Schema, []fs.FS{jobspg.Migrations()}},
		{settings.Schema, settings.Migrations()},
		{registry.Schema, registry.Migrations()},
		{"ingest", ingest.Migrations()},
		{"knowledge", knowledge.Migrations()},
		{"extraction", extraction.Migrations()},
		{llmgateway.Schema, llmgateway.Migrations()},
		{review.DBSchema, review.Migrations()},
		{search.DBSchema, search.Migrations()},
		{alerts.Schema, alerts.Migrations()},
		{align.Schema, align.Migrations()},
		{reasoner.Schema, reasoner.Migrations()},
		{rules.Schema, rules.Migrations()},
		{answertests.Schema, answertests.Migrations()},
		{livedocs.Schema, livedocs.Migrations()},
		{clusters.Schema, clusters.Migrations()},
		{records.Schema, records.Migrations()},
		{taxonomies.Schema, taxonomies.Migrations()},
	}
}

// Schemas names every Postgres schema core works in, for whoever grants a role its rights.
func Schemas() []string {
	all := schemas()
	out := make([]string, len(all), len(all)+1)
	for i, s := range all {
		out[i] = s.name
	}
	return append(out, access.Schema)
}

// Migrate applies every pending migration.
func Migrate(ctx context.Context, url string) error {
	if url == "" {
		return db.ErrNoURL
	}
	for _, s := range schemas() {
		if err := migrate(ctx, url, s); err != nil {
			return fmt.Errorf("migrate %s: %w", s.name, err)
		}
	}
	st, err := access.Open(ctx, url)
	if err != nil {
		return fmt.Errorf("migrate %s: %w", access.Schema, err)
	}
	st.Close()
	return nil
}

// migrate applies one schema's migrations.
func migrate(ctx context.Context, url string, s schema) error {
	d, err := db.Open(ctx, url, s.name)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Migrate(ctx, s.fs...)
}
