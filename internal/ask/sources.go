// What a model reads besides the facts the rules picked: the facts and passages a search finds for the whole question.
// The rules answer what the graph states about the things a question names. An open question ("why did she move?") is
// often answered by a sentence nobody made a fact of, so the model gets the sentences too, and cites them.

package ask

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/search"
)

const (
	moreFacts    = 15
	morePassages = 10
)

// source is a passage in full, as the model reads it.
type source struct {
	title, date, text string
}

// reads tells whether a model may read further than the rules did. A name that could mean several things is asked back,
// changes and lists are complete as they are, and passages are only known as they are today.
func (r *run) reads() bool {
	return r.status != statusAmbiguous && r.intent != "changes" && len(r.interp.EntityList) == 0 && r.tx == ""
}

// widen adds the facts and passages found for the whole question to the citations, and returns the passages in full by
// their number.
func (r *run) widen() (map[int]source, error) {
	facts, err := r.found("facts", moreFacts)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(facts))
	for _, x := range facts {
		ids = append(ids, s(x["id"]))
	}
	got, err := r.rd.byIDs(r.ctx, ids, "")
	if err != nil {
		return nil, err
	}
	for _, f := range got {
		if usable[f.State] {
			r.cites.n(f, "found")
		}
	}
	return r.widenPassages()
}

// widenPassages adds the passages, in the order of their dates.
func (r *run) widenPassages() (map[int]source, error) {
	hits, err := r.found("chunks", morePassages)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, x := range hits {
		ids = append(ids, s(x["doc_id"]))
	}
	dates, err := r.a.B.Explorer().Dates(r.ctx, ids)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(hits, func(a, b map[string]any) int {
		x, y := s(a["doc_id"]), s(b["doc_id"])
		return cmp.Or(cmp.Compare(dates[x], dates[y]), cmp.Compare(x, y),
			cmp.Compare(intOf(a["start"]), intOf(b["start"])))
	})
	out := map[int]source{}
	for _, x := range hits {
		n := r.cites.passage(x, r.u.Keywords)
		out[n] = source{title: s(x["label"]), date: dates[s(x["doc_id"])], text: s(x["text"])}
	}
	return out, nil
}

// found searches one kind for the whole question.
func (r *run) found(kind string, limit int) ([]map[string]any, error) {
	res, err := r.a.B.Search(r.ctx, search.Request{Q: r.q, Kinds: []string{kind}, Mode: "hybrid", Limit: limit,
		Trace: true, Recipe: r.recipe(), ForAsk: true, Models: r.req.Models})
	if err != nil {
		return nil, err
	}
	rs, _ := res["results"].([]map[string]any)
	r.rd.reads = append(r.rd.reads, map[string]any{"step": "hybrid search", "kind": kind, "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"]})
	return rs, nil
}

// passageRow is one numbered passage for the model writer.
func passageRow(n int, p source) string {
	head := p.title
	if p.date != "" {
		head = strings.TrimSpace(fmt.Sprintf("%s (dated %s)", head, dayOf(p.date).Format("Monday 2 January 2006")))
	}
	return fmt.Sprintf("[%d] passage from %s:\n%s", n, orStr(head, "a source"), p.text)
}
