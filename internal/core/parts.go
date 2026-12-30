// The schemas of every domain with the files that make their tables, for upgrades of the whole database.

package core

import (
	"io/fs"

	access "github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	accesspg "github.com/gstamatakis95/argus-knowledge-base/internal/access/store/pg"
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

// Parts lists every schema that core works in.
func Parts() []db.Part {
	return []db.Part{
		{Schema: jobs.Schema, Files: []fs.FS{jobspg.Migrations()}},
		{Schema: settings.Schema, Files: settings.Migrations()},
		{Schema: registry.Schema, Files: registry.Migrations()},
		{Schema: "ingest", Files: ingest.Migrations()},
		{Schema: "knowledge", Files: knowledge.Migrations()},
		{Schema: "extraction", Files: extraction.Migrations()},
		{Schema: llmgateway.Schema, Files: llmgateway.Migrations()},
		{Schema: review.DBSchema, Files: review.Migrations()},
		{Schema: search.DBSchema, Files: search.Migrations()},
		{Schema: alerts.Schema, Files: alerts.Migrations()},
		{Schema: align.Schema, Files: align.Migrations()},
		{Schema: reasoner.Schema, Files: reasoner.Migrations()},
		{Schema: rules.Schema, Files: rules.Migrations()},
		{Schema: answertests.Schema, Files: answertests.Migrations()},
		{Schema: livedocs.Schema, Files: livedocs.Migrations()},
		{Schema: clusters.Schema, Files: clusters.Migrations()},
		{Schema: records.Schema, Files: records.Migrations()},
		{Schema: taxonomies.Schema, Files: taxonomies.Migrations()},
		{Schema: access.Schema, Files: []fs.FS{accesspg.Migrations()}},
	}
}
