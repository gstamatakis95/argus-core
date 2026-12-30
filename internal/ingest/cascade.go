// Removing a source. Deleting a document is a statement on the transaction axis: from now on it is no longer part of
// what we know. Nothing is erased: every revision of the source, its segments, chunks and PII map leave current
// belief (their versions get tx_to). The change feed says so, and whoever derived something from the document settles
// that on its own. Asking what was believed before the deletion still returns all of it. Purge additionally erases
// the stored text of the source from the version log, for the case where the content itself must go.

package ingest

import (
	"context"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Deletion is what deleting a document did: the revisions that went, and with purge how many versions lost their words.
type Deletion struct {
	Documents      []string `json:"documents"`
	SourceRef      string   `json:"-"`
	PurgedVersions *int     `json:"purged_versions,omitempty"`
}

// DeleteDocument deletes every revision of a document's source. author defaults to reviewer and kind to human.
func (g *Ingest) DeleteDocument(ctx context.Context, docID, author, kind string, purge bool) (*Deletion, error) {
	if author == "" {
		author = "reviewer"
	}
	if kind == "" {
		kind = "human"
	}
	doc, err := g.st.Get(ctx, docTable, docID)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fault.Missing(docID)
	}
	ref := store.Str(doc, "source_ref")
	out := &Deletion{SourceRef: ref}
	actx := g.Acting(ctx, kind, author, "source "+ref+" deleted", true)
	err = g.alone(actx, ref, false, func(ctx context.Context) error {
		return g.deleteSource(ctx, docID, out, purge)
	})
	if err != nil {
		return nil, err
	}
	g.changed(ctx)
	return out, nil
}

// deleteSource removes every revision the source has now and, with purge, erases their words. Both happen or neither
// does, so a purge that failed can be asked for again.
func (g *Ingest) deleteSource(ctx context.Context, docID string, out *Deletion, purge bool) error {
	docs, err := g.st.Rows(ctx, docTable, store.Query{Where: expr.Eq("source_ref", out.SourceRef),
		Cols: []string{"id"}})
	if err != nil {
		return err
	}
	if len(docs) == 0 {
		return fault.Missing(docID)
	}
	out.Documents = make([]string, len(docs))
	for i, d := range docs {
		out.Documents[i] = store.Str(d, "id")
	}
	if err := g.remove(ctx, out, purge); err != nil {
		return err
	}
	if err := g.uncancel(ctx, out.SourceRef); err != nil || !purge {
		return err
	}
	if err := g.purgeUploads(ctx, out.Documents); err != nil {
		return err
	}
	n, err := g.PurgeText(ctx, out.Documents)
	out.PurgedVersions = &n
	return err
}

// purgeUploads erases the title of the documents from the uploads that they came from, now and in earlier versions. The
// name of the file stays: it is the reference of the source.
func (g *Ingest) purgeUploads(ctx context.Context, docIDs []string) error {
	rows, err := g.st.Rows(ctx, runTable, store.Query{Where: expr.InField("stats", "doc_id", docIDs...)})
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = store.Str(r, "id")
		if _, err := g.st.Update(ctx, runTable, expr.Eq("id", ids[i]), "",
			store.Row{"stats": withoutTitle(store.Map(r, "stats"))}); err != nil {
			return err
		}
	}
	_, err = g.st.Redact(ctx, expr.And(expr.Eq("kind", runTable.Name), expr.In("id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			return merged(data, map[string]any{"stats": withoutTitle(store.Map(data, "stats"))}), nil
		})
	return err
}

// withoutTitle is what a purge leaves of what an upload became.
func withoutTitle(stats map[string]any) map[string]any {
	if !loose.Present(stats["title"]) {
		return stats
	}
	return merged(stats, map[string]any{"title": purged})
}

// remove deletes the documents and what is cut from them, and tells the feed.
func (g *Ingest) remove(ctx context.Context, d *Deletion, purge bool) error {
	ids := d.Documents
	for _, t := range []*store.Table{chunkTable, segmentTable, piiTable} {
		if _, err := g.st.Delete(ctx, t, expr.In("doc_id", ids...)); err != nil {
			return err
		}
	}
	if _, err := g.st.Delete(ctx, docTable, expr.In("id", ids...)); err != nil {
		return err
	}
	ev := make([]store.Row, len(ids))
	for i, id := range ids {
		ev[i] = event(ctx, documents.Deleted, id, d.SourceRef, "", purge)
	}
	return g.st.InsertMany(ctx, eventTable, ev)
}

// purged stands where a purge erased words.
const purged = "[purged]"

var purgedKeys = map[string]bool{"quote": true, "context": true, "text": true, "title": true, "token": true,
	"label": true, "speaker": true, "heading": true}

// PurgeText erases the stored words of deleted sources from the version log of documents, segments, chunks and
// the PII map: the versions stay (so counts and intervals still add up) with their text replaced by a marker, and
// the hashed text they point at is deleted. It cannot be undone.
func (g *Ingest) PurgeText(ctx context.Context, docIDs []string) (int, error) {
	where := expr.And(expr.In("kind", "documents", "segments", "chunks", "pii_map"),
		expr.Or(expr.InField("data", "doc_id", docIDs...), expr.And(expr.Eq("kind", "documents"),
			expr.In("id", docIDs...))))
	return g.st.Redact(ctx, where, purgeOne)
}

// purgeOne erases the words of one version and names the hashed text it points at.
func purgeOne(kind string, data map[string]any) (map[string]any, []string) {
	red := make(map[string]any, len(data))
	var shas []string
	for k, val := range data {
		red[k] = val
		if purgedKeys[k] && loose.Present(val) {
			red[k] = purged
		}
		if sha, ok := val.(string); ok && sha != "" && strings.HasSuffix(k, "_sha") {
			shas = append(shas, sha)
		}
	}
	switch kind {
	case "documents":
		red["meta"] = keptMeta(store.Map(data, "meta"))
	case "segments":
		red["meta"] = map[string]any{}
	}
	return red, shas
}
