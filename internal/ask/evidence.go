// The numbered sources of an answer: facts, passages, summaries and what follows by logic. Rules list them, and a model
// reads them and cites their numbers.

package ask

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

const (
	moreFacts    = 15 // facts that a search for the whole question brings
	moreSearches = 3  // searches that a model may ask for
	factPlaces   = 5  // of how many facts found the passage they were read from is shown
	askedAbout   = 3  // of how many named entities the summary and what follows are read
	mostInferred = 10
)

// The kinds of a citation.
const (
	kindFact     = "fact"
	kindPassage  = "passage"
	kindSummary  = "summary"
	kindInferred = "inferred"
	kindDocument = "document"
)

// evidence hands out sources to a model: each gets a number once, and only while there is room for its text.
type evidence struct {
	r       *run
	byChunk map[string]int
	limited bool
	room    int
	left    int // how many sources were found and had no room
}

// newEvidence starts with the sources the rules cited. tokens is the room for text, 0 for no limit.
func (r *run) newEvidence(tokens int) *evidence {
	e := &evidence{r: r, byChunk: map[string]int{}, limited: tokens > 0, room: tokens}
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
		x, y := loose.String(a["doc_id"]), loose.String(b["doc_id"])
		return cmp.Or(cmp.Compare(dates[x], dates[y]), cmp.Compare(x, y),
			cmp.Compare(intOf(a["start"]), intOf(b["start"])))
	})
	var out []int
	for _, x := range rows {
		if n, ok := e.byChunk[loose.String(x["id"])]; ok {
			out = append(out, n)
			continue
		}
		c := passageOf(x)
		c.N, c.dated = len(e.r.cites.list)+1, dates[loose.String(x["doc_id"])]
		if !e.fits(passageRow(c)) {
			continue
		}
		e.r.cites.list = append(e.r.cites.list, c)
		e.byChunk[c.ID] = c.N
		out = append(out, c.N)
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
		if w := e.r.wall(); w != "" && isoDate(string(c.ValidTo)) > w {
			held := *c.CitedFact
			held.ValidTo, c.CitedFact = "", &held
		}
		return factRow(c)
	case kindSummary:
		return fmt.Sprintf("[%d] summary of what is on record: %s", c.N, c.Text)
	case kindInferred:
		return fmt.Sprintf("[%d] follows by logic from the facts, no source says it: %s", c.N, c.Text)
	case kindDocument:
		return fmt.Sprintf("[%d] from the document %q, which was written from facts and passages: %s", c.N, c.Reason,
			c.Text)
	}
	return passageRow(c)
}

// rows are the sources cited so far.
func (e *evidence) rows() string {
	out := make([]string, len(e.r.cites.list))
	for i, c := range e.r.cites.list {
		out[i] = e.row(c)
	}
	return strings.Join(out, "\n")
}

// told are the sources with the passages first, since the facts were read from them and can be loose or incomplete. A
// fact that was read from a passage shown and has no other source stands right under it: there it points to the
// sentence that matters and gives the day that "last week" stands for, and does not weigh as a second source.
func (e *evidence) told() string {
	shown, under := map[string][]string{}, map[int][]string{}
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage {
			q := c.Evidence[0]
			shown[q.DocID] = append(shown[q.DocID], q.Quote)
		}
	}
	var others []string
	for _, c := range e.r.cites.list {
		switch {
		case c.Kind == kindPassage:
		case c.repeats(shown):
			n := e.passageWith(c.Evidence[0])
			under[n] = append(under[n], noteRow(c))
		default:
			others = append(others, e.row(c))
		}
	}
	var out []string
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage {
			out = append(append(out, e.row(c)), under[c.N]...)
		}
	}
	return strings.Join(append(out, others...), "\n")
}

// passageWith is the number of the first passage shown that a quote stands in, 0 for none.
func (e *evidence) passageWith(q Quote) int {
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage && c.Evidence[0].DocID == q.DocID && strings.Contains(c.Evidence[0].Quote, q.Quote) {
			return c.N
		}
	}
	return 0
}

// repeats tells whether a fact has no other source than the passages shown, by document. One that a person looked at,
// that ended, or that is given for comparison with today says more than they do.
func (c Citation) repeats(shown map[string][]string) bool {
	if c.Kind != kindFact || c.CitedFact == nil || c.Role == "today" || reviewed(c.Review) || c.Locked ||
		c.ValidTo != "" || c.EvidenceCount > len(c.Evidence) {
		return false
	}
	return len(c.Evidence) > 0 && !slices.ContainsFunc(c.Evidence, func(q Quote) bool {
		return !slices.ContainsFunc(shown[q.DocID], func(text string) bool { return strings.Contains(text, q.Quote) })
	})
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
// and changes and lists are complete as they are.
func (r *run) reads() bool {
	return r.status != statusAmbiguous && r.intent != "changes" && len(r.interp.EntityList) == 0
}

// widen adds the facts and passages found for a text, the whole question or a search a model asked for, at the time the
// question is about.
func (r *run) widen(e *evidence, text string) error {
	var fs []Fact
	if yes(r.req.Facts, true) {
		var err error
		if fs, err = r.foundFacts(text, basic.LimitOr(r.req.MaxFacts, moreFacts), nil, r.when()); err != nil {
			return err
		}
		e.facts(fs, "found")
	}
	return r.find(e, text, fs)
}

// find adds the best passages for a text, as many as the question or the settings allow. A day in the question does not
// bound them: what happened on the 4th may be told on the 5th, and every passage says from when it is. The passages
// that the best facts were read from come with them, since a fact can point to a passage that its words do not, unless
// the question limits the passages.
func (r *run) find(e *evidence, text string, facts []Fact) error {
	n := basic.LimitOr(r.req.MaxPassages, int(kset.Effective(r.ctx).GetAsk().GetPassages()))
	if n == 0 || !yes(r.req.Passages, true) {
		return nil
	}
	hits, dates, err := r.foundPassages(text, n, r.within())
	if err != nil {
		return err
	}
	if r.req.MaxPassages > 0 {
		facts = nil
	}
	more, days, err := r.readFrom(facts[:min(factPlaces, len(facts))], hits)
	if err != nil {
		return err
	}
	maps.Copy(dates, days)
	e.hits(append(hits, more...), dates)
	return nil
}

// readFrom are the passages that facts were read from, without those that are there already, and the dates of their
// documents.
func (r *run) readFrom(facts []Fact, there []map[string]any) ([]map[string]any, map[string]string, error) {
	var places []search.Place
	for _, f := range facts {
		if len(f.Evidence) > 0 {
			places = append(places, search.Place{DocID: f.Evidence[0].DocID, Start: f.Evidence[0].Start})
		}
	}
	ctx := store.WithView(r.ctx, bitemporal.Point{ValidAt: r.wall(), TxAt: r.tx})
	got, err := r.rd.x.PassagesAt(ctx, places)
	if err != nil {
		return nil, nil, err
	}
	got = slices.DeleteFunc(got, func(x map[string]any) bool {
		return slices.ContainsFunc(there, func(y map[string]any) bool { return y["id"] == x["id"] })
	})
	r.rd.note(Read{"step": "passages of facts", "found": len(got)})
	if len(got) == 0 {
		return nil, nil, nil
	}
	var ids []string
	for _, x := range got {
		ids = append(ids, loose.String(x["doc_id"]))
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	return got, dates, err
}

// searchMore runs the searches a model asked for and tells whether they brought anything new.
func (r *run) searchMore(e *evidence, queries []string) bool {
	had := len(r.cites.list)
	for _, q := range queries[:min(moreSearches, len(queries))] {
		if q = strings.TrimSpace(q); q == "" {
			continue
		}
		if err := r.widen(e, q); err != nil {
			return false
		}
	}
	return len(r.cites.list) > had
}

// addPassages adds the passages found for a text at a time.
func (r *run) addPassages(e *evidence, text string, limit int, at search.When) error {
	hits, dates, err := r.foundPassages(text, limit, at)
	if err == nil {
		e.hits(hits, dates)
	}
	return err
}

// foundFacts searches facts at a time, narrowed by filters, and reads those an answer may use.
func (r *run) foundFacts(q string, limit int, filters map[string]any, at search.When) ([]Fact, error) {
	rows, err := r.search(search.Request{Q: q, Kinds: []string{"facts"}, Limit: limit,
		Filters: map[string]map[string]any{"facts": filters}, When: at}, "facts")
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, x := range rows {
		ids = append(ids, loose.String(x["id"]))
	}
	got, err := r.rd.byIDs(r.ctx, ids, r.tx)
	if err != nil {
		return nil, err
	}
	return r.quotedThen(slices.DeleteFunc(got, func(f Fact) bool { return !usable[f.State] }))
}

// quotedThen leaves out the quotes of documents from after the day that was set, as long as an earlier one is left.
func (r *run) quotedThen(fs []Fact) ([]Fact, error) {
	w := r.wall()
	if w == "" {
		return fs, nil
	}
	var ids []string
	for _, f := range fs {
		for _, q := range f.Evidence {
			ids = append(ids, q.DocID)
		}
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(fs)
	for i, f := range out {
		then := slices.DeleteFunc(slices.Clone(f.Evidence), func(q factview.Evidence) bool {
			return isoDate(dates[q.DocID]) > w
		})
		if n := len(f.Evidence) - len(then); n > 0 && len(then) > 0 {
			out[i].Evidence, out[i].EvidenceCount = then, f.EvidenceCount-n
		}
	}
	return out, nil
}

// foundPassages searches passages at a time, and reads the dates of their documents.
func (r *run) foundPassages(q string, limit int, at search.When) ([]map[string]any, map[string]string, error) {
	hits, err := r.search(search.Request{Q: q, Kinds: []string{"chunks"}, Limit: limit, When: at}, "chunks")
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, x := range hits {
		ids = append(ids, loose.String(x["doc_id"]))
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	return hits, dates, err
}

// search runs one hybrid search with the ranking of the question, and records it under a name.
func (r *run) search(q search.Request, name string) ([]map[string]any, error) {
	q.Mode, q.Trace, q.ForAsk, q.Models = "hybrid", true, true, r.req.Models
	q.Recipe, q.Reranker, q.RunID = r.recipe(), r.req.Reranker, r.req.RunID
	if q.RunID != "" {
		q.BudgetUSD = r.req.BudgetUSD
	}
	res, err := r.a.B.Search(r.ctx, q)
	if err != nil {
		return nil, err
	}
	rs, _ := res["results"].([]map[string]any)
	r.rd.note(Read{"step": "hybrid search", "kind": name, "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"], "query": q.Q})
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

// within is the time that every search of Reflect keeps to: the moment of knowledge, and a day set by hand.
func (r *run) within() search.When {
	return search.When{ValidAt: r.wall(), TxAt: r.tx}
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
	more, err := r.fromDocuments()
	if err != nil {
		return err
	}
	if yes(r.req.Summaries, r.req.Reflect) {
		cs, err := r.summaries(r.about())
		if err != nil {
			return err
		}
		for _, c := range cs {
			r.lines = append(r.lines, fmt.Sprintf("In short: %s [%d].", strings.TrimSuffix(c.Text, "."),
				r.cites.other(c)))
		}
		more = more || len(cs) > 0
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

// fromDocuments adds the section of a live document that fits best, and tells whether there is one.
func (r *run) fromDocuments() (bool, error) {
	if !yes(r.req.Documents, r.req.Reflect) {
		return false, nil
	}
	cs, err := r.written()
	if err != nil || len(cs) == 0 {
		return false, err
	}
	r.lines = append(r.lines, fmt.Sprintf("The document “%s” says: %s [%d].", cs[0].Reason,
		strings.TrimSuffix(cs[0].Text, "."), r.cites.other(cs[0])))
	return true, nil
}

// extraPassages lists passages next to an answer from facts, when the options ask for them and no model is about to
// read them anyway.
func (r *run) extraPassages() error {
	if !yes(r.req.Passages, r.req.Reflect) || r.shown || r.writes() && r.reads() {
		return nil
	}
	hits, _, err := r.foundPassages(r.q, basic.LimitOr(r.req.MaxPassages, fewPassages), r.when())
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
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]", orStr(loose.String(x["label"]), "A source"),
			r.cites.passage(x, r.u.Keywords)))
	}
}
