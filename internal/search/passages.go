// Passages and documents in a search. The document store ranks them (ports/documents), and here its answer takes the
// shape of the other kinds, so that every kind goes through the same fusion, reranking and presentation.

package search

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docsearch"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// ofDocuments tells whether the document store ranks a kind.
func ofDocuments(kind string) bool {
	return slices.Contains(port.DocumentKinds, kind)
}

// rankDocuments asks the document store for passages or documents of the time the search is about.
func (b *Bound) rankDocuments(ctx context.Context, p *plan, q query) (ranked, error) {
	out := ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{}, Docs: map[string]Doc{}}
	r := b.P.X.Docs
	if r.Store == nil {
		return out, nil
	}
	dq := documents.SearchQuery{Text: q.Text, Whole: q.Kind == "documents", Pool: q.Size, Vectors: q.Vectors}
	if q.Wants("bm25") {
		out.Order = append(out.Order, documents.Lexical)
	}
	if q.Vec != nil && q.Wants("vector") && port.HasVector(q.Kind) {
		out.Order = append(out.Order, documents.Vector)
	}
	if len(out.Order) == 0 {
		return out, nil
	}
	dq.Methods = out.Order
	if id, ok := q.Filters["doc_id"].(string); ok {
		dq.DocIDs = []string{id}
	}
	if w := p.req.When; w.ValidAt == "" {
		dq.Since = w.ValidFrom
	}
	got, err := searchAt(ctx, r, dq, documentsAt(p.req.When))
	if err != nil {
		return out, err
	}
	for _, m := range out.Order {
		out.Lists[m], out.Scores[m] = listOf(got, m)
	}
	for _, h := range got {
		out.Docs[idOf(h)] = rowOf(h)
	}
	return out, nil
}

// documentsAt is the point at which documents are looked at. For a period it is the last moment of it, and the start of
// the period goes with the query, so that what ended within the period is found too.
func documentsAt(w When) bitemporal.Point {
	at := bitemporal.Point{ValidAt: w.ValidAt, TxAt: w.TxAt}
	if last := justBefore(w.ValidTo); last != "" && (at.ValidAt == "" || last < at.ValidAt) {
		at.ValidAt = last
	}
	return at
}

// justBefore is the last moment before a normalised date or instant, empty for none.
func justBefore(at string) string {
	c, err := bitemporal.Canon(at)
	if err != nil {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, c)
	if err != nil {
		return ""
	}
	return bitemporal.Micros(t.Add(-time.Microsecond))
}

// searchAt searches the documents of a point. A store without a history knows only the documents it has now: those
// dated later than the valid time asked about are left out, and for an earlier transaction time it finds nothing.
func searchAt(ctx context.Context, r docs.Reader, q documents.SearchQuery, at bitemporal.Point) ([]documents.Hit,
	error) {
	got, err := r.Search(store.WithView(ctx, at), q)
	if !errors.Is(err, documents.ErrUnsupported) {
		return got, err
	}
	if at.IsNow() || at.TxAt != "" {
		return nil, nil
	}
	got, err = r.Search(store.Live(ctx), q)
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, nil
	}
	return slices.DeleteFunc(got, func(h documents.Hit) bool {
		day, err := bitemporal.NormTime(h.Document.Date)
		return err == nil && day > at.ValidAt
	}), err
}

// idOf is the id of what a hit found.
func idOf(h documents.Hit) string {
	if h.Passage != nil {
		return h.Passage.ID
	}
	return h.Document.ID
}

// rowOf is a hit as the projected document the other kinds come as.
func rowOf(h documents.Hit) Doc {
	d := docsearch.DocumentRow(h.Document)
	if h.Passage != nil {
		d = docsearch.PassageRow(h.Document, *h.Passage)
	}
	d["vector"] = h.Vector
	return d
}

// listOf is what one method found, in its order, and the scores it gave.
func listOf(hits []documents.Hit, method string) ([]string, map[string]float64) {
	ids, scores, ranks := []string{}, map[string]float64{}, map[string]int{}
	for _, h := range hits {
		if at, ok := h.Methods[method]; ok {
			id := idOf(h)
			ids, scores[id], ranks[id] = append(ids, id), at.Score, at.Rank
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(ranks[a], ranks[b]) })
	return ids, scores
}

// titles are the named documents under their names, without their bodies. A store that keeps no history
// answers for the past with what it holds now.
func titles(ctx context.Context, r docs.Reader, ids []string) (map[string]documents.Document, error) {
	out := map[string]documents.Document{}
	if r.Store == nil {
		return out, nil
	}
	got, err := r.List(ctx, documents.Query{IDs: ids})
	if errors.Is(err, documents.ErrUnsupported) {
		got, err = r.List(store.Live(ctx), documents.Query{IDs: ids})
	}
	if err != nil {
		return nil, err
	}
	for _, d := range got {
		d.Title = d.Name()
		out[d.ID] = d
	}
	return out, nil
}

// Dates are the dates of the named documents, without those that have none.
func (x *Explorer) Dates(ctx context.Context, ids []string) (map[string]string, error) {
	got, err := titles(ctx, x.Docs, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for id, d := range got {
		if d.Date != "" {
			out[id] = d.Date
		}
	}
	return out, nil
}

// Place is a spot in a document.
type Place struct {
	DocID string
	Start int
}

// PassagesAt are the passages that hold some places, each once and in the shape of a result, in the order of the
// places. Documents that the caller may not read, or that did not hold at the time of the context, are left out, and a
// store without a history has none for the past.
func (x *Explorer) PassagesAt(ctx context.Context, places []Place) ([]map[string]any, error) {
	if x.Docs.Store == nil || len(places) == 0 {
		return nil, nil
	}
	var ids []string
	for _, p := range places {
		ids = append(ids, p.DocID)
	}
	open, err := x.Docs.List(ctx, documents.Query{IDs: ids})
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	all, err := x.Docs.Passages(ctx, ids, false)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	seen := map[string]bool{}
	for _, at := range places {
		d := slices.IndexFunc(open, func(d documents.Document) bool { return d.ID == at.DocID })
		p := slices.IndexFunc(all, func(p documents.Passage) bool {
			return p.DocID == at.DocID && p.Start <= at.Start && at.Start < p.End
		})
		if d < 0 || p < 0 || seen[all[p].ID] {
			continue
		}
		seen[all[p].ID] = true
		out = append(out, present("chunks", docsearch.PassageRow(open[d], all[p])))
	}
	return out, nil
}
