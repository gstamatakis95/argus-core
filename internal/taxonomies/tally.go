// Counting the filed documents. Most documents have one place in a tree, and the database counts those by subject and
// day. Only the few in more than one place are read, because each counts once above two subjects that both have it.

package taxonomies

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// tally is how many documents are filed where. An empty subject is for those that fit none.
type tally struct {
	t    *shape.Tree
	one  map[string]map[string]int // those with one place, by subject and day
	docs map[string][]string       // those with several, under each subject
	days map[string]string         // of those with several
}

// counted counts the filed documents, once until some are filed again.
func (w *worker) counted(ctx context.Context) (*tally, error) {
	if w.tally != nil {
		return w.tally, nil
	}
	c := &tally{t: w.t, one: map[string]map[string]int{}, docs: map[string][]string{}, days: map[string]string{}}
	groups, err := w.st.GroupBy(ctx, filings, of(w.id, expr.Eq("several", false)), "subject_id", "day")
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		id, _ := g.Keys[0].(string)
		day, _ := g.Keys[1].(string)
		if c.one[id] == nil {
			c.one[id] = map[string]int{}
		}
		c.one[id][day] += int(g.N)
	}
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.Eq("several", true)),
		Cols: []string{"subject_id", "doc_id", "day"}})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		id, doc := store.Str(r, "subject_id"), store.Str(r, "doc_id")
		c.docs[id] = append(c.docs[id], doc)
		c.days[doc] = store.Str(r, "day")
	}
	w.tally = c
	return c, nil
}

// here is how many documents are right under a subject.
func (c *tally) here(id string) int {
	n := len(c.docs[id])
	for _, k := range c.one[id] {
		n += k
	}
	return n
}

// places is how many places there are in some subjects, the same document counted again for each.
func (c *tally) places(ids []string) int {
	n := 0
	for _, id := range ids {
		n += c.here(id)
	}
	return n
}

// byDay counts the documents in some subjects by their day, each once.
func (c *tally) byDay(ids []string) map[string]int {
	out, seen := map[string]int{}, map[string]bool{}
	for _, id := range ids {
		for day, n := range c.one[id] {
			out[day] += n
		}
		for _, d := range c.docs[id] {
			if !seen[d] {
				seen[d] = true
				out[c.days[d]]++
			}
		}
	}
	return out
}

// everywhere are the ids of all places, the empty one among them when that is asked for.
func (c *tally) everywhere(unfiled bool) []string {
	var out []string
	for id := range c.one {
		out = append(out, id)
	}
	for id := range c.docs {
		if c.one[id] == nil {
			out = append(out, id)
		}
	}
	return slices.DeleteFunc(out, func(id string) bool { return id == "" && !unfiled })
}

// total adds up counts.
func total(of map[string]int) int {
	n := 0
	for _, k := range of {
		n += k
	}
	return n
}

// latest are the documents of a subject and of those under it that were filed last, as many as a subject learns from.
func (w *worker) latest(ctx context.Context, id string) ([]string, error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.In("subject_id", w.t.Below(id)...)),
		Cols: []string{"doc_id"}, Order: []expr.Order{expr.Desc("step"), expr.Asc("doc_id")}, Limit: learnMost})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if doc := store.Str(r, "doc_id"); !slices.Contains(out, doc) {
			out = append(out, doc)
		}
	}
	return out, nil
}

// severally marks the rows of documents that have more than one place in a tree.
func severally(rows []store.Row) {
	n := map[string]int{}
	for _, r := range rows {
		n[store.Str(r, "doc_id")]++
	}
	for _, r := range rows {
		r["several"] = n[store.Str(r, "doc_id")] > 1
	}
}
