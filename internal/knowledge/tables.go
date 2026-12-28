// The tables of the knowledge schema, as the store reads, versions and snapshots them. Entities and assertions are
// world kinds, so a read at a valid time hides what did not hold then.

package knowledge

import (
	"context"
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the knowledge schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Entities are the things the knowledge base knows about.
var Entities = &store.Table{Name: "entities", World: true, IDPrefix: "ent",
	Defaults: store.Row{"status": "active", "locked": false}, Index: []string{"norm", "class_id"}, Columns: store.Cols(
		"id", store.Text, "class_id", store.Text, "name", store.Text, "norm", store.Text, "aliases", store.JSON,
		"status", store.Text, "merged_into", store.Text, "origin", store.Text, "locked", store.Boolean,
		"ontology_version", store.Text, "created_at", store.Stamp, "valid_from", store.Moment,
		"valid_to", store.Moment)}

// Mentions are the places in a document where an entity is named.
var Mentions = &store.Table{Name: "mentions", IDPrefix: "men", ValidOf: docValid,
	Index: []string{"entity_id", "doc_id"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "start", store.Integer, "end", store.Integer, "text", store.Text,
		"entity_id", store.Text, "class_id", store.Text)}

// Assertions are the facts: a subject, a property and an object entity or a value, on both time axes.
var Assertions = &store.Table{Name: "assertions", World: true, IDPrefix: "ass", SnapshotFix: liveAtTheTime,
	Defaults: store.Row{"assertion_status": "asserted", "locked": false},
	Index:    []string{"subject_id", "object_id"}, Past: []string{"subject_id", "object_id"},
	Columns: store.Cols(
		"id", store.Text, "subject_id", store.Text, "property_id", store.Text, "object_id", store.Text,
		"value", store.JSON, "value_norm", store.Text, "assertion_status", store.Text, "confidence", store.Real,
		"status", store.Text, "speaker", store.Text, "valid_from", store.Moment, "valid_to", store.Moment,
		"ontology_version", store.Text, "origin", store.Text, "locked", store.Boolean, "features", store.JSON,
		"run_id", store.Text, "created_at", store.Stamp, "merged_into", store.Text)}

// Evidence is the exact text a fact or entity was read from.
var Evidence = &store.Table{Name: "evidence", IDPrefix: "evi", ValidOf: docValid,
	Index: []string{"target_id", "doc_id"}, Past: []string{"target_id"}, Columns: store.Cols(
		"id", store.Text, "target_kind", store.Text, "target_id", store.Text, "doc_id", store.Text,
		"revision", store.Integer, "start", store.Integer, "end", store.Integer, "quote", store.Text,
		"speaker", store.Text, "context", store.Text, "says_from", store.Text, "says_to", store.Text,
		"dated", store.Boolean)}

// EntityMerges records every merge and exactly which rows it re-pointed, so it can be undone.
var EntityMerges = &store.Table{Name: "entity_merges", IDPrefix: "ent", Columns: store.Cols(
	"id", store.Text, "source_id", store.Text, "target_id", store.Text, "score", store.Real, "evidence", store.JSON,
	"moved", store.JSON, "status", store.Text, "author_kind", store.Text, "author", store.Text,
	"undone_by", store.Text, "undone_at", store.Stamp, "created_at", store.Stamp)}

// FactLinks records which fact ended another one and why.
var FactLinks = &store.Table{Name: "fact_links", IDPrefix: "fac", Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "a_id", store.Text, "b_id", store.Text, "reason", store.Text,
	"detail", store.Text, "confidence", store.Real, "ended_at", store.Moment, "status", store.Text,
	"author_kind", store.Text, "author", store.Text, "undone_by", store.Text, "undone_at", store.Stamp,
	"created_at", store.Stamp)}

// EntitySummaries are the quote-backed summaries, every version kept.
var EntitySummaries = &store.Table{Name: "entity_summaries", IDPrefix: "ent",
	Defaults: store.Row{"stale": false, "locked": false, "dropped": 0}, Index: []string{"entity_id"},
	Columns: store.Cols(
		"id", store.Text, "entity_id", store.Text, "version", store.Integer, "current", store.Boolean,
		"text", store.Text, "sentences", store.JSON, "proof_count", store.Integer, "fact_count", store.Integer,
		"source_hash", store.Text, "stale", store.Boolean, "locked", store.Boolean, "origin", store.Text,
		"author", store.Text, "dropped", store.Integer, "created_at", store.Stamp)}

// Oplog is the append-only ABox log: every change to entities and facts, in order.
var Oplog = &store.Table{Name: "oplog", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "layer", store.Text, "changeset_id", store.Text, "op", store.JSON, "inverse", store.JSON,
	"author_kind", store.Text, "author", store.Text, "version", store.Text, "created_at", store.Stamp)}

// factFolds records what each fold of duplicate facts did, in order, so it can be taken apart.
var factFolds = &store.Table{Name: "fact_folds", Key: "seq", Serial: true, Unversioned: true,
	Index: []string{"survivor_id"}, Columns: store.Cols(
		"seq", store.Integer, "survivor_id", store.Text, "undo", store.JSON, "created_at", store.Stamp)}

// tables lists every table of the schema.
var tables = []*store.Table{Entities, Mentions, Assertions, Evidence, EntityMerges, FactLinks, EntitySummaries,
	factFolds, Oplog}

// liveAtTheTime shows a fact that was later superseded as live at a moment it held.
func liveAtTheTime(r store.Row) {
	if store.Str(r, "status") == "superseded" {
		r["status"] = "committed"
	}
}

type docsKey struct{}

// withDocs puts the document source on a context, for the valid time of mentions and evidence.
func withDocs(ctx context.Context, d Docs) context.Context {
	return context.WithValue(ctx, docsKey{}, d)
}

// docValid is the valid interval of a row cut from a document: from the day the source was said or written.
func docValid(ctx context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	d, _ := ctx.Value(docsKey{}).(Docs)
	did := store.Str(r, "doc_id")
	if d == nil || did == "" {
		return tx, ""
	}
	docs, err := d.Documents(ctx, []string{did})
	if err != nil {
		return tx, ""
	}
	if doc, ok := docs[did]; ok {
		if start := doc.Start(); start != "" {
			return start, ""
		}
		if doc.CreatedAt != "" {
			return doc.CreatedAt, ""
		}
	}
	return tx, ""
}
