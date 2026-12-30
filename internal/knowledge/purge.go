// What a purge of deleted sources erases on top of deleting them: their words, wherever the graph repeats them, in the
// rows as they are and in every version of them. The rows and versions stay, so counts and periods still add up. Names
// of entities stay, and so does what a person wrote or confirmed. None of it can be undone.

package knowledge

import (
	"context"
	"maps"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// erased stands where words were.
const erased = "[purged]"

// quoting are the fields of evidence and mentions that hold words of the document.
var quoting = []string{"quote", "context", "text", "speaker"}

// PurgeText erases the words of deleted sources and returns how many versions lost some. It may be told twice.
func (k *Knowledge) PurgeText(ctx context.Context, docIDs []string) (_ int, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "purge")
	defer func() { done(err) }()
	facts, quotes, err := k.readFrom(ctx, docIDs)
	if err != nil {
		return 0, err
	}
	if err := k.review.PurgeQuotes(ctx, docIDs, basic.SortedKeys(facts), basic.SortedKeys(quotes)); err != nil {
		return 0, err
	}
	bare, err := k.onlyFrom(ctx, facts, docIDs)
	if err != nil {
		return 0, err
	}
	if err := k.eraseLog(ctx, bare); err != nil {
		return 0, err
	}
	summaries, err := k.summariesOf(ctx, docIDs)
	if err != nil {
		return 0, err
	}
	erase := func(kind string, data map[string]any) store.Row {
		switch kind {
		case Assertions.Name:
			return eraseFact(data, bare[store.Str(data, "id")])
		case FactLinks.Name:
			return eraseLink(data)
		case EntitySummaries.Name:
			return eraseSummary(data, docIDs)
		}
		return eraseQuote(data)
	}
	ids := basic.SortedKeys(facts)
	where := []expr.Expr{expr.And(expr.In("kind", Evidence.Name, Mentions.Name),
		expr.InField("data", "doc_id", docIDs...))}
	for _, x := range []struct {
		t   *store.Table
		col string
		ids []string
	}{{Assertions, "id", ids}, {FactLinks, "a_id", ids}, {EntitySummaries, "id", summaries}} {
		if len(x.ids) == 0 {
			continue
		}
		if err := k.eraseRows(ctx, x.t, expr.In(x.col, x.ids...), erase); err != nil {
			return 0, err
		}
		where = append(where, expr.And(expr.Eq("kind", x.t.Name), expr.InField("data", x.col, x.ids...)))
	}
	return k.st.Redact(ctx, expr.Or(where...), func(kind string, data map[string]any) (map[string]any, []string) {
		for col, v := range erase(kind, data) {
			data[col] = v
		}
		return data, nil
	})
}

// eraseRows sets what erase returns for each row as it is now.
func (k *Knowledge) eraseRows(ctx context.Context, t *store.Table, where expr.Expr,
	erase func(kind string, data map[string]any) store.Row) error {
	rows, err := k.rows(ctx, t, where)
	if err != nil {
		return err
	}
	for _, r := range rows {
		vals := erase(t.Name, r)
		if len(vals) == 0 {
			continue
		}
		if _, err := k.update(ctx, t, expr.Eq("id", store.Str(r, "id")), vals); err != nil {
			return err
		}
	}
	return nil
}

// readFrom lists the facts that were ever read from some documents, and the quotes they were read from.
func (k *Knowledge) readFrom(ctx context.Context, docIDs []string) (facts, quotes map[string]bool, err error) {
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", Evidence.Name),
		expr.InField("data", "doc_id", docIDs...))})
	facts, quotes = map[string]bool{}, map[string]bool{}
	for _, v := range vs {
		d := store.Map(v, "data")
		if store.Str(d, "target_kind") == "assertion" {
			facts[store.Str(d, "target_id")] = true
		}
		if q := store.Str(d, "quote"); q != "" && q != erased {
			quotes[q] = true
		}
	}
	return facts, quotes, err
}

// onlyFrom are the facts with a value that never had another source than some documents and that no person stands
// behind.
func (k *Knowledge) onlyFrom(ctx context.Context, facts map[string]bool, docIDs []string) (map[string]bool,
	error) {
	if len(facts) == 0 {
		return nil, nil
	}
	ids := basic.SortedKeys(facts)
	rows, err := k.rows(ctx, Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range rows {
		theirs := store.Str(a, "origin") == "human" || store.Bool(a, "locked") && store.Str(a, "status") != "rejected"
		if store.Str(a, "object_id") == "" && !theirs {
			out[store.Str(a, "id")] = true
		}
	}
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", Evidence.Name),
		expr.InField("data", "target_id", ids...))})
	for _, v := range vs {
		if d := store.Map(v, "data"); !slices.Contains(docIDs, store.Str(d, "doc_id")) {
			delete(out, store.Str(d, "target_id"))
		}
	}
	return out, err
}

// summariesOf lists the summaries that ever quoted some documents.
func (k *Knowledge) summariesOf(ctx context.Context, docIDs []string) ([]string, error) {
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.Eq("kind", EntitySummaries.Name)})
	out := map[string]bool{}
	for _, v := range vs {
		if d := store.Map(v, "data"); eraseSummary(d, docIDs) != nil {
			out[store.Str(d, "id")] = true
		}
	}
	return basic.SortedKeys(out), err
}

// eraseLog takes the values of facts out of the log of what was asserted.
func (k *Knowledge) eraseLog(ctx context.Context, facts map[string]bool) error {
	if len(facts) == 0 {
		return nil
	}
	rows, err := k.rows(ctx, Oplog, expr.InField("op", "id", basic.SortedKeys(facts)...))
	if err != nil {
		return err
	}
	for _, r := range rows {
		op := store.MapCopy(r, "op")
		if !facts[store.Str(op, "id")] || !loose.Present(op["o"]) {
			continue
		}
		op["o"] = erased
		if _, err := k.update(ctx, Oplog, expr.Eq("seq", r["seq"]), store.Row{"op": op}); err != nil {
			return err
		}
	}
	return nil
}

// eraseQuote takes the words out of a piece of evidence or a mention.
func eraseQuote(data map[string]any) store.Row {
	out := store.Row{}
	for _, col := range quoting {
		if v := data[col]; v != nil && v != "" {
			out[col] = erased
		}
	}
	return out
}

// eraseFact takes the sentence and the words for the time out of a fact, which may be those of any of its sources, and
// its value too when no other source gives it.
func eraseFact(data map[string]any, bare bool) store.Row {
	out, feats := store.Row{}, store.MapCopy(data, "features")
	_, said := feats["sentence"]
	delete(feats, "sentence")
	if when := store.MapCopy(feats, "temporal"); loose.Present(when["phrase"]) {
		delete(when, "phrase")
		feats["temporal"], said = when, true
	}
	if said {
		out["features"] = feats
	}
	if bare && loose.Present(data["value"]) {
		out["value"], out["value_norm"] = erased, erased
	}
	return out
}

// eraseLink takes the wording out of a link that says why a fact ended.
func eraseLink(data map[string]any) store.Row {
	if store.Str(data, "reason") != "replacement" {
		return nil
	}
	return store.Row{"detail": erased}
}

// Unquoted is the payload of a review item without the words it repeats: its quote, and the wording that says a value
// was replaced.
func Unquoted(payload map[string]any) map[string]any {
	out := maps.Clone(payload)
	if store.Str(out, "quote") != "" {
		out["quote"] = erased
	}
	if store.Str(out, "reason") == "replacement" {
		out["detail"] = erased
	}
	return out
}

// RaisedBy tells whether the question of a review item is about two facts and one of some facts raised it.
func RaisedBy(payload map[string]any, facts []string) bool {
	pair := store.Strings(payload, "pair")
	return len(pair) == 2 && slices.Contains(facts, pair[0])
}

// eraseSummary takes the text out of a summary that quotes one of the documents, unless a person wrote it. It has no
// hash any more, so the next pass writes it again from the facts that are left.
func eraseSummary(data map[string]any, docIDs []string) store.Row {
	for _, x := range store.List(data, "sentences") {
		sentence, _ := x.(map[string]any)
		for _, y := range store.List(sentence, "quotes") {
			if quote, _ := y.(map[string]any); slices.Contains(docIDs, store.Str(quote, "doc_id")) {
				return store.Row{"text": erased, "sentences": []any{}, "source_hash": "", "stale": true}
			}
		}
	}
	return nil
}
