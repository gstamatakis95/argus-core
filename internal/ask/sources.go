// What a model writes an answer from: the facts of the rules answer, and the facts and passages of the documents that a
// search finds for the whole question. An open question ("why did she move?") is often answered by a sentence that
// nobody made a fact of. Search finds the passages and the reranker of the settings puts them in order. Each says when
// it held, so that one that ended or was cancelled is not taken for the present.

package ask

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/search"
)

const (
	moreSearches = 3  // searches that a model may ask for
	moreFacts    = 15 // facts that a search for the whole question brings
)

// numbersRe finds the source numbers of a text, also several in one pair of brackets.
var numbersRe = regexp.MustCompile(`\[\d+(?:\s*,\s*\d+)*\]`)

// sources are the numbered things a model may cite. The first ruled of them are the facts the rules answered from.
type sources struct {
	r        *run
	list     []Citation
	seen     map[string]bool
	passages int
	ruled    int
}

// newSources starts with the facts of an answer. The passages that the rules show are looked for again, in full.
func (r *run) newSources(from []Citation) *sources {
	out := &sources{r: r, seen: map[string]bool{}}
	for _, c := range from {
		if c.CitedFact != nil {
			out.add(c)
			out.seen[c.ID] = true
		}
	}
	out.ruled = len(out.list)
	return out
}

// reads tells whether a model may read further than the rules did. A name that could mean several things is asked back,
// and changes and lists are complete as they are.
func (r *run) reads() bool {
	return r.status != statusAmbiguous && r.intent != "changes" && len(r.interp.EntityList) == 0
}

// add numbers a source.
func (from *sources) add(c Citation) {
	c.N = len(from.list) + 1
	from.list = append(from.list, c)
}

// when is the time the question is about, on both axes. Without one, passages of any time are looked at.
func (r *run) when() search.When {
	return search.When{ValidAt: r.vAt, ValidFrom: r.vFrom, ValidTo: r.vTo, TxAt: r.tx}
}

// found searches one kind of thing for a text.
func (from *sources) found(kind, text string, limit int) ([]map[string]any, error) {
	res, err := from.r.a.B.Search(from.r.ctx, search.Request{Q: text, Kinds: []string{kind}, Limit: limit,
		Recipe: from.r.recipe(), ForAsk: true, Models: from.r.req.Models, When: from.r.when(), Trace: true,
		RunID: from.r.req.RunID, BudgetUSD: from.r.req.BudgetUSD})
	if err != nil {
		return nil, err
	}
	rs, _ := res["results"].([]map[string]any)
	from.r.rd.reads = append(from.r.rd.reads, Read{"step": "hybrid search", "kind": kind, "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"], "query": text})
	return slices.DeleteFunc(rs, func(x map[string]any) bool {
		id := s(x["id"])
		had := from.seen[id]
		from.seen[id] = true
		return had
	}), nil
}

// facts adds the facts that a search finds for a text and that were believed at the time asked about.
func (from *sources) facts(text string) error {
	rs, err := from.found("facts", text, moreFacts)
	if err != nil {
		return err
	}
	ids := make([]string, len(rs))
	for i, x := range rs {
		ids[i] = s(x["id"])
	}
	got, err := from.r.rd.byIDs(from.r.ctx, ids, from.r.tx)
	for _, f := range got {
		if usable[f.State] {
			from.add(cite(f, 0, "found"))
		}
	}
	return err
}

// find adds the best passages for a text that are not there yet, in the order of their dates.
func (from *sources) find(text string) error {
	n := int(kset.Effective(from.r.ctx).GetAsk().GetPassages())
	if n == 0 {
		return nil
	}
	rs, err := from.found("chunks", text, n)
	if err != nil {
		return err
	}
	ids := make([]string, len(rs))
	for i, x := range rs {
		ids[i] = s(x["doc_id"])
	}
	dates, err := from.r.a.B.Explorer().Dates(from.r.ctx, ids)
	if err != nil {
		return err
	}
	slices.SortStableFunc(rs, func(a, b map[string]any) int {
		x, y := s(a["doc_id"]), s(b["doc_id"])
		return cmp.Or(cmp.Compare(dates[x], dates[y]), cmp.Compare(x, y),
			cmp.Compare(intOf(a["start"]), intOf(b["start"])))
	})
	for _, x := range rs {
		c := passageOf(x)
		c.dated = dates[s(x["doc_id"])]
		from.add(c)
	}
	from.passages += len(rs)
	return nil
}

// more runs the searches a model asked for and tells whether they brought anything new.
func (from *sources) more(queries []string) bool {
	had := from.passages
	for _, q := range queries[:min(moreSearches, len(queries))] {
		if q = strings.TrimSpace(q); q == "" {
			continue
		}
		if err := from.find(q); err != nil {
			return false
		}
	}
	return from.passages > had
}

// passageOf cites a whole passage.
func passageOf(x map[string]any) Citation {
	title, text := s(x["label"]), s(x["text"])
	c := Citation{Kind: "passage", Role: "source", ID: s(x["id"]), Text: orStr(title, "source"), EvidenceCount: 1,
		Evidence: []Quote{{Quote: strings.TrimSpace(text), DocID: s(x["doc_id"]), DocTitle: loose.Text(title),
			Start: intOf(x["start"]), End: intOf(x["end"])}}}
	c.from, c.to = s(x["valid_from"]), s(x["valid_to"])
	return c
}

// passageRow is one numbered passage for the model writer.
func passageRow(c Citation) string {
	held := "no date"
	if c.from != "" {
		held = "from " + nice(c.from) + " on"
	}
	if c.to != "" {
		held = fmt.Sprintf("held from %s until %s, not after", orStr(nice(c.from), "an unknown start"), nice(c.to))
	}
	name := c.Text
	if c.dated != "" {
		name += " (dated " + dayOf(c.dated).Format("Monday 2 January 2006") + ")"
	}
	return fmt.Sprintf("[%d] passage | %s | %s\n<<<\n%s\n>>>", c.N, name, held, c.Evidence[0].Quote)
}

// quoted is the most characters of a passage that an answer shows as its quote.
const quoted = 600

// cited checks that a text cites sources and only ones that are there. It returns the text and the sources that go
// with it, numbered from 1 without a gap: those that the text cites, and every fact the rules answered from.
func (from *sources) cited(text string) (string, []Citation, bool) {
	used, ok := map[int]bool{}, true
	each := func(change func(n int) int) string {
		return numbersRe.ReplaceAllStringFunc(text, func(m string) string {
			var out strings.Builder
			for x := range strings.SplitSeq(m[1:len(m)-1], ",") {
				n, _ := strconv.Atoi(strings.TrimSpace(x))
				fmt.Fprintf(&out, "[%d]", change(n))
			}
			return out.String()
		})
	}
	each(func(n int) int {
		used[n], ok = true, ok && n > 0 && n <= len(from.list)
		return n
	})
	if !ok || len(used) == 0 || text == "" {
		return "", nil, false
	}
	var kept []Citation
	now := map[int]int{}
	for _, c := range from.list {
		if !used[c.N] && (c.N > from.ruled || from.r.status == statusNone) {
			continue
		}
		now[c.N] = len(kept) + 1
		c.N, c.Evidence = now[c.N], slices.Clone(c.Evidence)
		if c.CitedFact == nil {
			c.Evidence[0] = shorter(c.Evidence[0])
		}
		kept = append(kept, c)
	}
	return each(func(n int) int { return now[n] }), kept, true
}

// shorter cuts a quote to what an answer shows of it.
func shorter(q Quote) Quote {
	if rs := []rune(q.Quote); len(rs) > quoted {
		q.Quote, q.End = string(rs[:quoted])+"…", q.Start+quoted
	}
	return q
}
