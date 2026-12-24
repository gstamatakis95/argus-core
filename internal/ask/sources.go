// What a model writes an answer from: the facts of the rules answer, and the passages of the documents that fit the
// question best. Search finds the passages and the reranker of the settings puts them in order. Each says when it held,
// so that one that ended or was cancelled is not taken for the present.

package ask

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// moreSearches is how many searches a model may ask for.
const moreSearches = 3

// numbersRe finds the source numbers of a text, also several in one pair of brackets.
var numbersRe = regexp.MustCompile(`\[\d+(?:\s*,\s*\d+)*\]`)

// sources are the numbered things a model may cite.
type sources struct {
	r        *run
	list     []Citation
	seen     map[string]bool
	passages int
}

// newSources starts with the facts of an answer. The passages that the rules show are looked for again, in full.
func (r *run) newSources(from []Citation) *sources {
	out := &sources{r: r, seen: map[string]bool{}}
	for _, c := range from {
		if c.CitedFact != nil {
			out.add(c)
		}
	}
	return out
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

// find adds the best passages for a text that are not there yet.
func (from *sources) find(text string) error {
	n := int(kset.Effective(from.r.ctx).GetAsk().GetPassages())
	if n == 0 {
		return nil
	}
	res, err := from.r.a.B.Search(from.r.ctx, search.Request{Q: text, Kinds: []string{"chunks"}, Limit: n,
		Recipe: from.r.recipe(), ForAsk: true, Models: from.r.req.Models, When: from.r.when(), Trace: true,
		RunID: from.r.req.RunID, BudgetUSD: from.r.req.BudgetUSD})
	if err != nil {
		return err
	}
	rs, _ := res["results"].([]map[string]any)
	from.r.rd.reads = append(from.r.rd.reads, Read{"step": "hybrid search", "kind": "passages", "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"], "query": text})
	for _, x := range rs {
		if id := s(x["id"]); !from.seen[id] {
			from.seen[id] = true
			from.passages++
			from.add(passageOf(x))
		}
	}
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
	return fmt.Sprintf("[%d] passage | %s | %s\n<<<\n%s\n>>>", c.N, c.Text, held, c.Evidence[0].Quote)
}

// quoted is the most characters of a passage that an answer shows as its quote.
const quoted = 600

// cited checks that a text cites sources and only ones that are there. It returns the text and the sources that go
// with it, numbered from 1 without a gap: every fact, and the passages that the text cites.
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
		if c.CitedFact == nil && !used[c.N] {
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
