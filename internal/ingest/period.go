// When a document holds. A source may state its own period and may cancel other sources (documents.MetaFrom, MetaTo and
// MetaCancels in its metadata). What a source cancels is kept by source reference, so it does not matter which of the
// two arrives first. Each document carries what follows from that for itself: the day another source ends it, and
// whether another source takes it back. It is worked out again whenever a cancelling source comes, changes or goes.
//
// A document that is ended still counts as a source that ended others, so in a chain of replacements only the last one
// holds. A document that is taken back does not, and what it cancelled holds again.

package ingest

import (
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// cancelLock names the lock that sources which cancel others take before any lock of a source, so that no two of them
// wait for each other.
const cancelLock = "cancels"

// rounds is how often one source is worked out again for one change.
const rounds = 8

// periodKeys are the keys of a document's metadata that say when it holds and what it cancels.
var periodKeys = []string{documents.MetaDate, documents.MetaFrom, documents.MetaTo, documents.MetaCancels}

// cancelling is one source ending another, or taking it back.
type cancelling struct {
	ref  string
	at   string
	void bool
}

// periodOf is the period of a document row: what its metadata states and what other sources did to it.
func periodOf(r store.Row, meta map[string]any) documents.Period {
	return documents.Period{From: store.Str(meta, documents.MetaFrom), To: store.Str(meta, documents.MetaTo),
		Ended: store.Str(r, "ended_at"), Void: store.Bool(r, "voided")}
}

// keptMeta is what a purge leaves of a document's metadata: the day it was about and its period.
func keptMeta(meta map[string]any) map[string]any {
	return map[string]any{documents.MetaDate: meta[documents.MetaDate], documents.MetaFrom: meta[documents.MetaFrom],
		documents.MetaTo: meta[documents.MetaTo]}
}

// momentOf is a day or an instant in the form that periods are compared in, empty for anything else.
func momentOf(v any) string {
	s, _ := v.(string)
	if dayOf(s) == "" {
		return ""
	}
	n, err := bitemporal.NormTime(s)
	if err != nil {
		return ""
	}
	return bitemporal.Day(n)
}

// cleanPeriod writes the period and the cancellations of a source in one form and leaves out what cannot be read. An
// end that is not after the start is left out as well.
func cleanPeriod(ref string, meta map[string]any) {
	for _, k := range []string{documents.MetaFrom, documents.MetaTo} {
		if _, ok := meta[k]; !ok {
			continue
		}
		if meta[k] = momentOf(meta[k]); meta[k] == "" {
			delete(meta, k)
		}
	}
	from := cmp.Or(store.Str(meta, documents.MetaFrom), store.Str(meta, documents.MetaDate))
	if to := store.Str(meta, documents.MetaTo); to != "" && to <= from {
		delete(meta, documents.MetaTo)
	}
	if _, ok := meta[documents.MetaCancels]; !ok {
		return
	}
	list := []any{}
	for _, c := range cancelsOf(ref, meta) {
		one := map[string]any{documents.CancelRef: c.ref}
		if c.at != "" {
			one[documents.CancelFrom] = c.at
		}
		if c.void {
			one[documents.CancelVoid] = true
		}
		list = append(list, one)
	}
	meta[documents.MetaCancels] = list
	if len(list) == 0 {
		delete(meta, documents.MetaCancels)
	}
}

// cancelsOf lists what the metadata of a source cancels, each other source once and never the source itself.
func cancelsOf(ref string, meta map[string]any) []cancelling {
	list, ok := meta[documents.MetaCancels].([]any)
	if !ok {
		list = []any{meta[documents.MetaCancels]}
	}
	var out []cancelling
	for _, v := range list {
		c := cancelling{}
		switch x := v.(type) {
		case string:
			c.ref = x
		case map[string]any:
			c.ref, c.at = store.Str(x, documents.CancelRef), momentOf(x[documents.CancelFrom])
			c.void, _ = x[documents.CancelVoid].(bool)
		}
		if c.ref == "" || c.ref == ref ||
			slices.ContainsFunc(out, func(o cancelling) bool { return o.ref == c.ref }) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// alone runs fn while nothing else changes a source. A source that cancels others, now or until now, also keeps every
// other such source out, because its change reaches the documents of those others.
func (g *Ingest) alone(ctx context.Context, ref string, cancels bool, fn func(ctx context.Context) error) error {
	source := func(ctx context.Context) error { return g.st.Exclusive(ctx, sourceLock(ref), fn) }
	if !cancels {
		n, err := g.st.Count(ctx, cancelTable, expr.Eq("source_ref", ref))
		if err != nil {
			return err
		}
		cancels = n > 0
	}
	if cancels {
		return g.st.Exclusive(ctx, cancelLock, source)
	}
	return source(ctx)
}

// standing fills in what the other sources do to a document: the earliest day on which one ends it, and whether one
// takes it back. A source that is itself taken back does nothing.
func (g *Ingest) standing(ctx context.Context, doc store.Row) error {
	rows, err := g.st.Rows(ctx, cancelTable, store.Query{Where: expr.Eq("target_ref", store.Str(doc, "source_ref"))})
	if err != nil {
		return err
	}
	ended, void := "", false
	if len(rows) > 0 {
		by := make([]string, len(rows))
		for i, r := range rows {
			by[i] = store.Str(r, "doc_id")
		}
		live, err := g.st.Rows(ctx, docTable, store.Query{Where: expr.In("id", by...), Cols: []string{"id", "voided"}})
		if err != nil {
			return err
		}
		counts := map[string]bool{}
		for _, d := range live {
			counts[store.Str(d, "id")] = !store.Bool(d, "voided")
		}
		for _, r := range rows {
			switch {
			case !counts[store.Str(r, "doc_id")]:
			case store.Bool(r, "void"):
				void = true
			default:
				ended = documents.Earlier(ended, store.Str(r, "at"))
			}
		}
	}
	doc["ended_at"], doc["voided"] = loose.NilIfBlank(ended), void
	return nil
}

// cancel keeps what the newest revision of a source cancels in place of what the one before it did, and works out the
// documents of every source that either of them names.
func (g *Ingest) cancel(ctx context.Context, doc, prev store.Row) error {
	ref, meta := store.Str(doc, "source_ref"), store.Map(doc, "meta")
	now := cancelsOf(ref, meta)
	if len(now) == 0 && prev == nil {
		return nil
	}
	refs, err := g.dropCancels(ctx, ref)
	if err != nil {
		return err
	}
	from, _ := docOwnValid(ctx, g.st, doc, store.Now())
	rows := make([]store.Row, len(now))
	for i, c := range now {
		rows[i] = store.Row{"doc_id": doc["id"], "source_ref": ref, "target_ref": c.ref,
			"at": cmp.Or(c.at, bitemporal.Day(from)), "void": c.void}
		refs[c.ref] = true
	}
	if err := g.st.InsertMany(ctx, cancelTable, rows); err != nil {
		return err
	}
	return g.settle(ctx, refs)
}

// dropCancels forgets what a source cancelled and names the sources it did.
func (g *Ingest) dropCancels(ctx context.Context, ref string) (map[string]bool, error) {
	rows, err := g.st.Rows(ctx, cancelTable, store.Query{Where: expr.Eq("source_ref", ref)})
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, r := range rows {
		refs[store.Str(r, "target_ref")] = true
	}
	if len(rows) > 0 {
		_, err = g.st.Delete(ctx, cancelTable, expr.Eq("source_ref", ref))
	}
	return refs, err
}

// uncancel lets go of everything that a deleted source cancelled.
func (g *Ingest) uncancel(ctx context.Context, ref string) error {
	refs, err := g.dropCancels(ctx, ref)
	if err != nil {
		return err
	}
	return g.settle(ctx, refs)
}

// settle works out the newest document of each source again. When one is taken back, or no longer is, so are the
// sources that it cancels. Sources that take each other back in a circle are left after a few rounds.
func (g *Ingest) settle(ctx context.Context, refs map[string]bool) error {
	seen := map[string]int{}
	todo := slices.Sorted(maps.Keys(refs))
	for len(todo) > 0 {
		ref := todo[0]
		todo = todo[1:]
		if seen[ref]++; seen[ref] > rounds {
			continue
		}
		more, err := g.resettle(ctx, ref)
		if err != nil {
			return err
		}
		todo = append(todo, more...)
	}
	return nil
}

// resettle works out one source's document again, tells the feed when something changed, and names the sources whose
// documents depend on it.
func (g *Ingest) resettle(ctx context.Context, ref string) ([]string, error) {
	var more []string
	err := g.st.Exclusive(ctx, sourceLock(ref), func(ctx context.Context) error {
		doc, err := g.latest(ctx, ref)
		if err != nil || doc == nil {
			return err
		}
		ended, void := store.Str(doc, "ended_at"), store.Bool(doc, "voided")
		if err := g.standing(ctx, doc); err != nil {
			return err
		}
		if store.Str(doc, "ended_at") == ended && store.Bool(doc, "voided") == void {
			return nil
		}
		if err := g.timed(ctx, doc, store.Row{"ended_at": doc["ended_at"], "voided": doc["voided"]}); err != nil {
			return err
		}
		if store.Bool(doc, "voided") == void {
			return nil
		}
		for _, c := range cancelsOf(ref, store.Map(doc, "meta")) {
			more = append(more, c.ref)
		}
		return nil
	})
	return more, err
}

// timed changes when a document holds and tells the feed.
func (g *Ingest) timed(ctx context.Context, doc, vals store.Row) error {
	id := store.Str(doc, "id")
	if _, err := g.st.Update(ctx, docTable, expr.Eq("id", id), "", vals); err != nil {
		return err
	}
	_, err := g.st.Insert(ctx, eventTable, event(ctx, documents.Timed, id, store.Str(doc, "source_ref"), "", false))
	return err
}

// restate takes over the period and the cancellations of a source that came again with the same text.
func (g *Ingest) restate(ctx context.Context, doc store.Row, raw parse.RawDoc) error {
	meta, had, now := raw.Meta, store.Map(doc, "meta"), map[string]any{}
	maps.Copy(now, had)
	same := true
	for _, k := range periodKeys[1:] {
		if !reflect.DeepEqual(had[k], meta[k]) {
			same = false
		}
	}
	if same {
		return nil
	}
	for _, k := range periodKeys {
		delete(now, k)
		if v, ok := meta[k]; ok {
			now[k] = v
		}
	}
	doc["meta"] = now
	if err := g.timed(ctx, doc, store.Row{"meta": now, "line": loose.NilIfBlank(raw.Line),
		"rank": loose.NilIfBlank(raw.Rank)}); err != nil {
		return err
	}
	return g.cancel(ctx, doc, doc)
}
