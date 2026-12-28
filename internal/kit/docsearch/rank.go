// Ranking: a question becomes one request to the index, and what the index returns becomes hits, joined by reciprocal
// rank.

package docsearch

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// methods maps the names of the document port to those of the index port.
var methods = map[string]string{documents.Lexical: "bm25", documents.Vector: "vector"}

// Search ranks the passages or the documents of a scope for a text.
func (f *Finder) Search(ctx context.Context, s documents.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	out := []documents.Hit{}
	text := strings.TrimSpace(q.Text)
	if text == "" || (q.DocIDs != nil && len(q.DocIDs) == 0) {
		return out, nil
	}
	ctx = scope.With(ctx, s)
	emb, err := f.o.Embedder(ctx)
	if err != nil {
		return nil, err
	}
	ix, err := f.indexFor(ctx, s, emb, q.At, q.Since != "")
	if err != nil {
		return nil, err
	}
	iq, err := request(ctx, emb, text, q)
	if err != nil {
		return nil, err
	}
	got, err := ix.Rank(ctx, s, iq)
	if err != nil {
		return nil, err
	}
	return documents.Cut(hits(got, q), 0, q.Limit), nil
}

// indexFor is the index for the time asked about, up to date. The index of now also answers for a valid time, since its
// rows say when they hold.
func (f *Finder) indexFor(ctx context.Context, s scope.Scope, emb index.Embedder, at documents.At,
	since bool) (search.Index, error) {
	if at.Recorded != "" {
		if since {
			at.Valid = ""
		}
		return f.pastOf(ctx, s, emb, at)
	}
	_, err := f.refresh(ctx, s, emb)
	return f.o.Index, err
}

// request is the question as the index port asks it.
func request(ctx context.Context, emb index.Embedder, text string, q documents.SearchQuery) (search.Query, error) {
	iq := search.Query{Kind: "chunks", Text: text, Size: cmp.Or(q.Pool, 50), Filters: map[string]any{},
		Vectors: q.Vectors}
	var err error
	if iq.When, err = holding(q); err != nil {
		return iq, err
	}
	idField := "doc_id"
	if q.Whole {
		iq.Kind, idField = "documents", "id"
	}
	if q.DocIDs != nil {
		iq.Filters[idField] = q.DocIDs
	}
	if q.SourceType != "" {
		iq.Filters["source_type"] = q.SourceType
	}
	for _, m := range q.Methods {
		iq.Methods = append(iq.Methods, cmp.Or(methods[m], m))
	}
	if !search.HasVector(iq.Kind) || !iq.Wants("vector") {
		return iq, nil
	}
	vs, err := emb.Embed(ctx, []string{text})
	if err != nil {
		return iq, err
	}
	iq.Vec = vs[0]
	return iq, nil
}

// holding is when what is found must hold: at a moment, or at some time in a period. The index of a past moment was
// made for the valid time asked about, unless that is a period.
func holding(q documents.SearchQuery) (search.When, error) {
	switch {
	case q.Since != "":
		return search.When{ValidFrom: q.Since, ValidTo: q.At.Valid}.Norm()
	case q.At.Recorded == "":
		return search.When{ValidAt: q.At.Valid}.Norm()
	}
	return search.When{}, nil
}

// hits joins the lists of an index by reciprocal rank, ties by id.
func hits(got search.Ranked, q documents.SearchQuery) []documents.Hit {
	at := map[string]map[string]documents.Placed{}
	sum := map[string]float64{}
	var ids []string
	for _, m := range got.Order {
		for i, id := range got.Lists[m] {
			if at[id] == nil {
				at[id] = map[string]documents.Placed{}
				ids = append(ids, id)
			}
			at[id][m] = documents.Placed{Score: got.Scores[m][id], Rank: i + 1}
			sum[id] += 1 / float64(index.RRFK+i+1)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(sum[b], sum[a]), cmp.Compare(a, b)) })
	out := make([]documents.Hit, len(ids))
	for i, id := range ids {
		out[i] = hitOf(got.Docs[id], q)
		out[i].Score, out[i].Methods = sum[id], at[id]
	}
	return out
}

// hitOf reads a projected passage or document back.
func hitOf(d search.Doc, q documents.SearchQuery) documents.Hit {
	doc := documents.Document{ID: d.Str("id"), Title: d.Str("title"), SourceRef: d.Str("source_ref"),
		SourceType: d.Str("source_type"), Revision: number(d, "revision"), Date: d.Str("date"),
		Period:    documents.Period{From: d.Str("valid_from"), To: d.Str("valid_to")},
		CreatedAt: d.Str("created_at"), Readers: d.Strings("readers"), Body: d.Str("body")}
	h := documents.Hit{Document: doc}
	if q.Vectors {
		h.Vector = d.Vector()
	}
	if q.Whole {
		return h
	}
	h.Document.ID = d.Str("doc_id")
	h.Passage = &documents.Passage{ID: d.Str("id"), DocID: d.Str("doc_id"), Idx: number(d, "idx"),
		Start: number(d, "start"), End: number(d, "end"), Text: d.Str("text")}
	return h
}

// number reads a whole number, also one that has been through JSON.
func number(d search.Doc, k string) int {
	switch v := d[k].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}
