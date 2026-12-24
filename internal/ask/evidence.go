// The numbered sources of an answer: facts, passages, summaries and what follows by logic. Rules list them, and a model
// reads them and cites their numbers.

package ask

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/search"
)

const (
	moreFacts    = 15
	morePassages = 10
	askedAbout   = 3 // of how many named entities the summary and what follows are read
	mostInferred = 10
)

// The kinds of a citation.
const (
	kindFact     = "fact"
	kindPassage  = "passage"
	kindSummary  = "summary"
	kindInferred = "inferred"
)

// source is a passage in full, as a model reads it.
type source struct {
	title, date, text string
}

// evidence hands out sources to a model: each gets a number once, and only while there is room for its text.
type evidence struct {
	r        *run
	passages map[int]source
	byChunk  map[string]int
	limited  bool
	room     int
	left     int // how many sources were found and had no room
}

// newEvidence starts with the sources the rules cited. tokens is the room for text, 0 for no limit.
func (r *run) newEvidence(tokens int) *evidence {
	e := &evidence{r: r, passages: map[int]source{}, byChunk: map[string]int{}, limited: tokens > 0, room: tokens}
	for _, c := range r.cites.list {
		e.room -= agentloop.Tokens(e.row(c))
	}
	return e
}

// fits takes the room of a text, and tells whether there was any.
func (e *evidence) fits(text string) bool {
	n := agentloop.Tokens(text)
	if e.limited && n > e.room {
		e.left++
		return false
	}
	e.room -= n
	return true
}

// facts numbers facts and returns the numbers.
func (e *evidence) facts(fs []Fact, role string) []int {
	var out []int
	for _, f := range fs {
		if n, ok := e.r.cites.byID[f.ID]; ok {
			out = append(out, n)
		} else if e.fits(factRow(cite(f, len(e.r.cites.list)+1, role))) {
			out = append(out, e.r.cites.n(f, role))
		}
	}
	return out
}

// hits numbers the passages of a search, in the order of their dates, and returns the numbers.
func (e *evidence) hits(rows []map[string]any, dates map[string]string) []int {
	slices.SortStableFunc(rows, func(a, b map[string]any) int {
		x, y := s(a["doc_id"]), s(b["doc_id"])
		return cmp.Or(cmp.Compare(dates[x], dates[y]), cmp.Compare(x, y),
			cmp.Compare(intOf(a["start"]), intOf(b["start"])))
	})
	var out []int
	for _, x := range rows {
		if n, ok := e.byChunk[s(x["id"])]; ok {
			out = append(out, n)
			continue
		}
		p := source{title: s(x["label"]), date: dates[s(x["doc_id"])], text: s(x["text"])}
		if !e.fits(passageRow(len(e.r.cites.list)+1, p)) {
			continue
		}
		n := e.r.cites.passage(x, e.r.u.Keywords)
		e.passages[n], e.byChunk[s(x["id"])] = p, n
		out = append(out, n)
	}
	return out
}

// others numbers summaries and what follows by logic.
func (e *evidence) others(cs []Citation) []int {
	var out []int
	for _, c := range cs {
		if n, ok := e.r.cites.byID[c.key()]; ok {
			out = append(out, n)
		} else if e.fits(e.row(c)) {
			out = append(out, e.r.cites.other(c))
		}
	}
	return out
}

// row is one numbered source as a model reads it.
func (e *evidence) row(c Citation) string {
	switch c.Kind {
	case kindFact:
		return factRow(c)
	case kindSummary:
		return fmt.Sprintf("[%d] summary of what is on record: %s", c.N, c.Text)
	case kindInferred:
		return fmt.Sprintf("[%d] follows by logic from the facts, no source says it: %s", c.N, c.Text)
	}
	if p, ok := e.passages[c.N]; ok {
		return passageRow(c.N, p)
	}
	return fmt.Sprintf("[%d] source passage, not a fact: “%s”", c.N, c.Evidence[0].Quote)
}

// rows are the sources cited so far.
func (e *evidence) rows() string {
	out := make([]string, len(e.r.cites.list))
	for i, c := range e.r.cites.list {
		out[i] = e.row(c)
	}
	return strings.Join(out, "\n")
}

// key names a summary or an inference among the citations, whose ids are those of other things.
func (c Citation) key() string {
	return c.Kind + ":" + c.ID
}

// other cites a summary or an inference on first use.
func (c *cites) other(x Citation) int {
	if n, ok := c.byID[x.key()]; ok {
		return n
	}
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	x.N = len(c.list) + 1
	c.byID[x.key()] = x.N
	c.list = append(c.list, x)
	return x.N
}

// pastPassages tells whether passages are looked up as they were at the moment of knowledge asked about. Without being
// asked for them, a question about past knowledge gets none.
func (r *run) pastPassages() bool {
	return yes(r.req.Passages, r.req.Reflect || !yes(r.req.Facts, true))
}

// reads tells whether a model may read further than the rules did. A name that could mean several things is asked back,
// changes and lists are complete as they are, and past knowledge is only searched when the question asks for it.
func (r *run) reads() bool {
	return r.status != statusAmbiguous && r.intent != "changes" && len(r.interp.EntityList) == 0 &&
		(r.tx == "" || r.pastPassages())
}

// widen adds the facts and passages found for the whole question.
func (r *run) widen(e *evidence) error {
	if yes(r.req.Facts, true) {
		fs, err := r.foundFacts(r.q, atMost(r.req.MaxFacts, moreFacts), nil)
		if err != nil {
			return err
		}
		e.facts(fs, "found")
	}
	if yes(r.req.Passages, true) {
		return r.widenPassages(e, atMost(r.req.MaxPassages, morePassages))
	}
	return nil
}

// widenPassages adds the passages found for the whole question.
func (r *run) widenPassages(e *evidence, limit int) error {
	hits, dates, err := r.foundPassages(r.q, limit)
	if err == nil {
		e.hits(hits, dates)
	}
	return err
}

// foundFacts searches facts, narrowed by filters, and reads those an answer may use.
func (r *run) foundFacts(q string, limit int, filters map[string]any) ([]Fact, error) {
	rows, err := r.search(search.Request{Q: q, Kinds: []string{"facts"}, Limit: limit,
		Filters: map[string]map[string]any{"facts": filters},
		When:    search.When{ValidAt: r.wall(), TxAt: r.tx}}, "facts")
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, x := range rows {
		ids = append(ids, s(x["id"]))
	}
	got, err := r.rd.byIDs(r.ctx, ids, r.tx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(got, func(f Fact) bool { return !usable[f.State] }), nil
}

// foundPassages searches passages, and reads the dates of their documents. A passage speaks from its own date, so only
// the moment of knowledge narrows what is found.
func (r *run) foundPassages(q string, limit int) ([]map[string]any, map[string]string, error) {
	hits, err := r.search(search.Request{Q: q, Kinds: []string{"chunks"}, Limit: limit,
		When: search.When{TxAt: r.tx}}, "chunks")
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, x := range hits {
		ids = append(ids, s(x["doc_id"]))
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	return hits, dates, err
}

// search runs one hybrid search with the ranking of the question, and records it under a name.
func (r *run) search(q search.Request, name string) ([]map[string]any, error) {
	q.Mode, q.Trace, q.ForAsk, q.Models = "hybrid", true, true, r.req.Models
	q.Recipe, q.Reranker = r.recipe(), r.req.Reranker
	res, err := r.a.B.Search(r.ctx, q)
	if err != nil {
		return nil, err
	}
	rs, _ := res["results"].([]map[string]any)
	r.rd.note(Read{"step": "hybrid search", "kind": name, "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"]})
	return rs, nil
}

// wall is the day in the world that a person or the time bar set. A day read from the question is no wall, since what
// came before or after may explain the answer.
func (r *run) wall() string {
	if r.valid != nil && (r.valid.Source == sourcePerson || r.valid.Source == sourceTimeBar) {
		return r.vAt
	}
	return ""
}

// point is where summaries and logic look: the day the question is about, else the fixed day given for today.
func (r *run) point() bitemporal.Point {
	day := r.vAt
	if day == "" && !r.req.Today.IsZero() && r.tday != bitemporal.Today() {
		day = r.tday
	}
	return bitemporal.Point{ValidAt: day, TxAt: r.tx}
}

// about are the ids of the first entities the question names.
func (r *run) about() []string {
	var ids []string
	for _, x := range r.u.Entities[:min(askedAbout, len(r.u.Entities))] {
		ids = append(ids, x.ID)
	}
	return ids
}

// summaries are what is known about entities, in sentences that rest only on facts the answer may use.
func (r *run) summaries(ids []string) ([]Citation, error) {
	said, err := r.a.B.K.NewSummaries(r.ctx, nil).Say(store.WithView(r.ctx, r.point()), ids)
	if err != nil {
		return nil, err
	}
	r.rd.note(Read{"step": "summaries", "found": len(said)})
	var out []Citation
	for _, x := range said {
		var all []string
		for _, l := range x.Sentences {
			all = append(all, l.FactIDs...)
		}
		facts, may, err := r.allowed(all)
		if err != nil {
			return nil, err
		}
		var text []string
		for _, l := range x.Sentences {
			if !slices.ContainsFunc(l.FactIDs, func(id string) bool { return !may[id] }) {
				text = append(text, l.Text)
			}
		}
		if len(text) > 0 {
			quotes, n := quotesOf(facts)
			out = append(out, Citation{Kind: kindSummary, Role: "context", ID: x.EntityID,
				Text: strings.Join(text, " "), Evidence: quotes, EvidenceCount: n})
		}
	}
	return out, nil
}

// inferred is what follows about entities from facts the answer may use.
func (r *run) inferred(ids []string) ([]Citation, error) {
	if r.a.Infer == nil {
		return nil, nil
	}
	var out []Citation
	for _, id := range ids {
		got, err := r.a.Infer.Inferred(r.ctx, id, r.point(), mostInferred)
		if err != nil {
			return nil, err
		}
		for _, x := range got {
			facts, may, err := r.allowed(x.FactIDs)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(x.FactIDs, func(id string) bool { return !may[id] }) {
				continue
			}
			quotes, n := quotesOf(facts)
			out = append(out, Citation{Kind: kindInferred, Role: "context", ID: x.ID, Text: x.Text, Reason: x.Reason,
				Evidence: quotes, EvidenceCount: n})
		}
	}
	r.rd.note(Read{"step": "logic", "found": len(out)})
	return out, nil
}

// allowed reads facts and says which of them the answer may use.
func (r *run) allowed(ids []string) ([]Fact, map[string]bool, error) {
	facts, err := r.rd.byIDs(r.ctx, ids, r.tx)
	may := map[string]bool{}
	for _, f := range facts {
		may[f.ID] = true
	}
	return facts, may, err
}

// quotesOf is the first quote of each of the first facts, and how many quotes there are in all.
func quotesOf(facts []Fact) ([]Quote, int) {
	out, n := []Quote{}, 0
	for _, f := range facts {
		n += f.EvidenceCount
		if len(f.Evidence) > 0 && len(out) < maxQuotes {
			e := f.Evidence[0]
			out = append(out, Quote{Quote: e.Quote, DocID: e.DocID, DocTitle: loose.Text(e.DocTitle), Start: e.Start,
				End: e.End, Speaker: e.Speaker, Context: e.Context})
		}
	}
	return out, n
}

// extras adds what the options ask for on top of the facts of the rules: summaries, what follows by logic, and
// passages.
func (r *run) extras() error {
	if r.status == statusAmbiguous || r.tooEarly() {
		return nil
	}
	more := false
	if yes(r.req.Summaries, r.req.Reflect) {
		cs, err := r.summaries(r.about())
		if err != nil {
			return err
		}
		for _, c := range cs {
			r.lines = append(r.lines, fmt.Sprintf("In short: %s [%d].", strings.TrimSuffix(c.Text, "."),
				r.cites.other(c)))
		}
		more = len(cs) > 0
	}
	if yes(r.req.Inferred, r.req.Reflect) {
		cs, err := r.inferred(r.about())
		if err != nil {
			return err
		}
		if len(cs) > 0 {
			r.lines = append(r.lines, "This follows from the facts by logic, no source says it:")
			more = true
		}
		for _, c := range cs {
			r.lines = append(r.lines, fmt.Sprintf("- %s [%d].", c.Text, r.cites.other(c)))
		}
	}
	if more && r.status == statusNone {
		r.status = statusPartial
	}
	return r.extraPassages()
}

// extraPassages lists passages next to an answer from facts, when the options ask for them and no model is about to
// read them anyway.
func (r *run) extraPassages() error {
	if !yes(r.req.Passages, r.req.Reflect) || r.shown || r.writes() && r.reads() {
		return nil
	}
	hits, _, err := r.foundPassages(r.q, atMost(r.req.MaxPassages, fewPassages))
	r.fitting(hits)
	return err
}

// fitting lists the passages found for the whole question.
func (r *run) fitting(hits []map[string]any) {
	if len(hits) > 0 {
		r.lines = append(r.lines, "These source passages fit the question:")
		r.listPassages(hits)
	}
}

// listPassages cites passages by the titles of their documents.
func (r *run) listPassages(hits []map[string]any) {
	for _, x := range hits {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]", orStr(s(x["label"]), "A source"),
			r.cites.passage(x, r.u.Keywords)))
	}
}

// passageRow is one numbered passage for a model.
func passageRow(n int, p source) string {
	head := p.title
	if p.date != "" {
		head = strings.TrimSpace(fmt.Sprintf("%s (dated %s)", head, dayOf(p.date).Format("Monday 2 January 2006")))
	}
	return fmt.Sprintf("[%d] passage from %s:\n%s", n, orStr(head, "a source"), p.text)
}
