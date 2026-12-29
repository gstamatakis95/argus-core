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
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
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

// schemas lists every schema but that of the access domain, whose store migrates itself. A domain's own migrations come
// after the store's base.
func schemas() []schema {
	base := store.Migrations()
	return []schema{
		{jobs.Schema, []fs.FS{jobspg.Migrations()}},
		{settings.Schema, settings.Migrations()},
		{registry.Schema, []fs.FS{base, registry.Migrations()}},
		{"ingest", []fs.FS{base, ingest.Migrations()}},
		{"knowledge", []fs.FS{base, knowledge.Migrations()}},
		{"extraction", []fs.FS{base, extraction.Migrations()}},
		{llmgateway.Schema, []fs.FS{base, llmgateway.Migrations()}},
		{review.DBSchema, []fs.FS{base, review.Migrations()}},
		{search.DBSchema, []fs.FS{base, search.Migrations()}},
		{alerts.Schema, []fs.FS{base, alerts.Migrations()}},
		{align.Schema, []fs.FS{base, align.Migrations()}},
		{reasoner.Schema, []fs.FS{base, reasoner.Migrations()}},
		{rules.Schema, []fs.FS{base, rules.Migrations()}},
		{answertests.Schema, []fs.FS{base, answertests.Migrations()}},
		{livedocs.Schema, []fs.FS{base, livedocs.Migrations()}},
		{clusters.Schema, []fs.FS{base, clusters.Migrations()}},
		{records.Schema, []fs.FS{base, records.Migrations()}},
		{taxonomies.Schema, []fs.FS{base, taxonomies.Migrations()}},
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
