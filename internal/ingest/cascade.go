// Removing a source, and everything derived from it. Deleting a document is a statement on the transaction axis:
// from now on we no longer believe what only that document told us. Nothing is erased: every revision of the
// source, its segments, chunks and PII map leave current belief (their versions get tx_to), and the knowledge
// domain settles the mentions, evidence, facts and entities that came from it. Asking what was believed before the
// deletion still returns all of it. Purge additionally erases the stored text of the source from the version log,
// for the case where the content itself must go.

package ingest

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// Deletion is what deleting a document did, in the shape of Python's delete_document.
type Deletion struct {
	Documents         []string `json:"documents"`
	Evidence          int      `json:"evidence"`
	Mentions          int      `json:"mentions"`
	FactsRetracted    int      `json:"facts_retracted"`
	FactsKept         int      `json:"facts_kept"`
	FactsFlagged      int      `json:"facts_flagged"`
	EntitiesOrphaned  int      `json:"entities_orphaned"`
	TimelinesRejoined int      `json:"timelines_rejoined"`
	PurgedVersions    *int     `json:"purged_versions,omitempty"`
}

// DeleteDocument deletes every revision of a document's source and what was derived from them. author defaults
// to reviewer and kind to human.
func (g *Ingest) DeleteDocument(ctx context.Context, docID, author, kind string, purge bool) (*Deletion, error) {
	if author == "" {
		author = "reviewer"
	}
	if kind == "" {
		kind = "human"
	}
	doc, err := g.st.Get(ctx, Documents, docID)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, notFound(docID)
	}
	ref := store.Str(doc, "source_ref")
	docs, err := g.st.Rows(ctx, Documents, store.Query{Where: expr.Eq("source_ref", ref), Cols: []string{"id"}})
	if err != nil {
		return nil, err
	}
	out := &Deletion{Documents: make([]string, len(docs))}
	for i, d := range docs {
		out.Documents[i] = store.Str(d, "id")
	}
	ctx = g.Acting(ctx, kind, author, "source "+ref+" deleted", true)
	purged := 0
	if g.o.Derived != nil {
		rm, err := g.o.Derived.SourcesRemoved(ctx, out.Documents, ref, kind, author, purge)
		if err != nil {
			return nil, err
		}
		out.Evidence, out.Mentions, out.FactsRetracted = rm.Evidence, rm.Mentions, rm.FactsRetracted
		out.FactsKept, out.FactsFlagged, out.EntitiesOrphaned = rm.FactsKept, rm.FactsFlagged, rm.EntitiesOrphaned
		out.TimelinesRejoined, purged = rm.TimelinesRejoined, rm.PurgedVersions
	}
	if err := g.st.InTx(ctx, func(ctx context.Context) error { return g.remove(ctx, out.Documents) }); err != nil {
		return nil, err
	}
	if purge {
		n, err := g.PurgeText(ctx, out.Documents)
		if err != nil {
			return nil, err
		}
		n += purged
		out.PurgedVersions = &n
	}
	return out, nil
}

// remove deletes the documents and what is cut from them, and tells the feed.
func (g *Ingest) remove(ctx context.Context, ids []string) error {
	for _, t := range []*store.Table{Chunks, Segments, PIIMap} {
		if _, err := g.st.Delete(ctx, t, expr.In("doc_id", ids...)); err != nil {
			return err
		}
	}
	if _, err := g.st.Delete(ctx, Documents, expr.In("id", ids...)); err != nil {
		return err
	}
	ev := make([]store.Row, len(ids))
	for i, id := range ids {
		ev[i] = store.Row{"kind": "deleted", "doc_id": id}
	}
	return g.st.InsertMany(ctx, DocEvents, ev)
}

var purgedKeys = map[string]bool{"quote": true, "context": true, "text": true, "title": true, "token": true,
	"label": true, "speaker": true, "heading": true}

// purgedVersion is one version whose words are being erased.
type purgedVersion struct {
	vid, kind, id string
	data          map[string]any
}

// PurgeText erases the stored words of deleted sources from the version log of documents, segments, chunks and
// the PII map: the versions stay (so counts and intervals still add up) with their text replaced by a marker, and
// the hashed text they point at is deleted. It cannot be undone.
func (g *Ingest) PurgeText(ctx context.Context, docIDs []string) (int, error) {
	n := 0
	s := g.st.Scope()
	err := g.st.DB().InTx(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT vid, kind, id, data FROM versions WHERE tenant = $1 AND namespace = $2 "+
			"AND kind = ANY($3) AND (data->>'doc_id' = ANY($4) OR (kind = 'documents' AND id = ANY($4)))",
			s.Tenant, s.Namespace, []string{"documents", "segments", "chunks", "pii_map"}, docIDs)
		if err != nil {
			return err
		}
		vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (purgedVersion, error) {
			var v purgedVersion
			err := r.Scan(&v.vid, &v.kind, &v.id, &v.data)
			return v, err
		})
		if err != nil {
			return err
		}
		for _, v := range vs {
			if err := purgeOne(ctx, tx, g.st, v); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// purgeOne erases the words of one version and the hashed text it names.
func purgeOne(ctx context.Context, tx pgx.Tx, st *store.Store, v purgedVersion) error {
	s := st.Scope()
	red := make(map[string]any, len(v.data))
	for k, val := range v.data {
		red[k] = val
		if purgedKeys[k] && parse.Truthy(val) {
			red[k] = "[purged]"
		}
		sha, ok := val.(string)
		if !strings.HasSuffix(k, "_sha") || !ok || sha == "" {
			continue
		}
		if _, err := tx.Exec(ctx, "DELETE FROM blobs WHERE tenant = $1 AND namespace = $2 AND sha = $3",
			s.Tenant, s.Namespace, sha); err != nil {
			return err
		}
	}
	if v.kind == "documents" {
		red["meta"] = map[string]any{"date": store.Map(v.data, "meta")["date"]}
	}
	_, err := tx.Exec(ctx, "UPDATE versions SET data = $1 WHERE tenant = $2 AND namespace = $3 AND vid = $4", red,
		s.Tenant, s.Namespace, v.vid)
	return err
}
