// Which documents name other entities than before, so that pinned clusters are brought in line with those only.

package core

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// Touched reads the history of the graph after a place in it. A place is the version of the ontology and the time of
// the last change, taken while no write is under way. With another ontology any document may count.
func (g clusterGraph) Touched(ctx context.Context, since string, most int) ([]string, string, bool, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, "", false, err
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return nil, "", false, err
	}
	was, after, _ := strings.Cut(since, " ")
	upto, err := bookmarkOf(ctx, k.Store(), after)
	if err != nil {
		return nil, "", false, err
	}
	now := o.VersionString() + " " + upto
	if after == "" || was != o.VersionString() {
		return nil, now, true, nil
	}
	news, err := graphNews(ctx, k.Store(), after, most)
	if err != nil || len(news) > most {
		return nil, now, true, err
	}
	docs, all, err := documentsOf(ctx, k.Store(), news, most)
	return docs, now, all, err
}

// bookmarkOf is the time of the last change, or the one before when the writes under way take too long.
func bookmarkOf(ctx context.Context, st *store.Store, before string) (string, error) {
	log := st.Shared("clusters.log "+st.Scope().Key(), func() any { return &store.Patience{} }).(*store.Patience)
	out := before
	_, err := log.Settled(ctx, st, func(ctx context.Context) error {
		got, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"},
			store.Agg{Fn: "max", Col: "tx_to"})
		if err != nil {
			return err
		}
		from, _ := got[0].(string)
		to, _ := got[1].(string)
		out = max(before, from, to)
		return nil
	})
	return out, err
}

// graphNews reads the versions that began or ended after a time: of mentions, of entities, and of facts that lost their
// sources, because other documents may still say them.
func graphNews(ctx context.Context, st *store.Store, after string, most int) ([]store.Row, error) {
	kinds := expr.Or(expr.In("kind", knowledge.Mentions.Name, knowledge.Entities.Name),
		expr.And(expr.Eq("kind", knowledge.Assertions.Name), expr.InField("data", "status", "retracted")))
	var out []store.Row
	for _, col := range []string{"tx_from", "tx_to"} {
		rows, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Gt(col, after), kinds),
			Cols: []string{"kind", "id", "data"}, Limit: most + 1})
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// documentsOf are the documents that versions are about. It is true when they cannot be told or are too many.
func documentsOf(ctx context.Context, st *store.Store, news []store.Row, most int) ([]string, bool, error) {
	docs, entities := map[string]bool{}, map[string]bool{}
	for _, v := range news {
		data := store.Map(v, "data")
		switch store.Str(v, "kind") {
		case knowledge.Entities.Name:
			entities[store.Str(v, "id")] = true
		case knowledge.Assertions.Name:
			entities[store.Str(data, "subject_id")] = true
		default:
			docs[store.Str(data, "doc_id")] = true
		}
	}
	for some := range slices.Chunk(slices.Sorted(maps.Keys(entities)), docsAtOnce) {
		rows, err := st.Rows(ctx, knowledge.Mentions, store.Query{Where: expr.In("entity_id", some...),
			Cols: []string{"doc_id"}, Limit: most + 1})
		if err != nil {
			return nil, false, err
		}
		for _, r := range rows {
			docs[store.Str(r, "doc_id")] = true
		}
		if len(rows) > most || len(docs) > most {
			return nil, true, nil
		}
	}
	return slices.Sorted(maps.Keys(docs)), docs[""], nil
}
