// Reading facts at a point of the plane through the search domain's read models, with a record of every read, and
// the numbered citations of an answer.

package ask

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// usable are the fact states an answer may use.
var usable = map[string]bool{"committed": true, "superseded": true, "pending": true}

// maxCited, maxHistory and fewPassages are how many facts and passages an answer lists when its limits are not set.
const (
	maxCited    = 8
	maxHistory  = 12
	fewPassages = 3
)

// reader reads fact views at a point and records each read.
type reader struct {
	x     *search.Explorer
	keeps func(Fact) bool // nil keeps every fact
	watch func(Read)
	reads []Read
}

// note records a step of retrieval and tells who watches.
func (r *reader) note(rd Read) {
	r.reads = append(r.reads, rd)
	if r.watch != nil {
		r.watch(rd)
	}
}

// kept leaves out the facts that the options rule out.
func (r *reader) kept(fs []Fact) []Fact {
	if r.keeps == nil {
		return fs
	}
	return slices.DeleteFunc(fs, func(f Fact) bool { return !r.keeps(f) })
}

// facts reads the fact views of a query at (validAt, txAt) in a state (live, all or one status).
func (r *reader) facts(ctx context.Context, validAt, txAt, state string, limit int, q search.FactQuery) ([]Fact,
	error) {
	t0 := time.Now()
	q.State, q.Limit = state, limit
	items, total, err := r.x.Facts(store.WithView(ctx, bitemporal.Point{ValidAt: validAt, TxAt: txAt}), q)
	if err != nil {
		return nil, err
	}
	rd := Read{"step": "facts", "valid_at": nullable(validAt), "tx_at": nullable(txAt), "state": state,
		"found": total, "ms": float64(time.Since(t0).Microseconds()) / 1000}
	if q.EntityID != "" {
		rd["entity_id"] = q.EntityID
	}
	if q.PropertyID != "" {
		rd["property_id"] = q.PropertyID
	}
	if q.ClassID != "" {
		rd["class_id"] = q.ClassID
	}
	r.note(rd)
	return r.kept(items), nil
}

// byIDs reads fact views by id as believed at txAt, leaving out those that do not exist or are ruled out.
func (r *reader) byIDs(ctx context.Context, ids []string, txAt string) ([]Fact, error) {
	got, err := r.x.FactsNamed(store.WithView(ctx, bitemporal.Point{TxAt: txAt}), ids)
	return r.kept(got), err
}

// nullable is nil for an empty string.
func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// holdsNow tells whether a fact is live and still true on the day.
func holdsNow(f Fact, today string) bool {
	return f.Live() && (f.ValidTo == "" || isoDate(string(f.ValidTo)) > today)
}

// overlapsWindow tells whether a usable fact held at some time in [from, to).
func overlapsWindow(f Fact, from, to string) bool {
	return usable[f.State] && bitemporal.Overlaps(string(f.ValidFrom), string(f.ValidTo), from, to)
}

// isoDate is the date of a date or an instant.
func isoDate(at string) string {
	return at[:min(len(at), len(time.DateOnly))]
}

// boldRe finds the bold marks of a sentence.
var boldRe = regexp.MustCompile(`\*\*`)

// nameOf names a property.
func nameOf(p factview.Property) PropertyName {
	return PropertyName{ID: p.ID, Label: p.Label, Kind: p.Kind}
}

// endOf names an end of a fact, nil for none.
func endOf(e *factview.Entity) *EntityName {
	if e == nil {
		return nil
	}
	return &EntityName{ID: e.ID, Name: e.Name, Class: e.Class}
}

// maxQuotes is the most passages a citation carries.
const maxQuotes = 3

// cite is the citation of a fact.
func cite(f Fact, n int, role string) Citation {
	quotes := []Quote{}
	for _, e := range f.Evidence[:min(maxQuotes, len(f.Evidence))] {
		quotes = append(quotes, Quote{Quote: e.Quote, DocID: e.DocID, DocTitle: loose.Text(e.DocTitle), Start: e.Start,
			End: e.End, Speaker: e.Speaker, Context: e.Context})
	}
	return Citation{N: n, Kind: "fact", Role: role, ID: f.ID, Text: boldRe.ReplaceAllString(sentence(f, false), ""),
		CitedFact: &CitedFact{Subject: endOf(f.Subject), Property: nameOf(f.Property), Object: endOf(f.Object),
			Value: value(f), Stance: f.AssertionStatus, State: f.State, Review: f.Review, Confidence: f.Confidence,
			Locked: f.Locked, ValidFrom: f.ValidFrom, ValidTo: f.ValidTo, LearnedAt: f.CreatedAt,
			sentence: f.Sentence, unusual: knowledge.OnlyKinds(f.Violations),
			timeSaid:  f.TimeSaid,
			sourceDay: f.SourceDay && f.EvidenceCount < 2},
		Evidence: quotes, EvidenceCount: f.EvidenceCount}
}

// cites numbers citations in order of first use.
type cites struct {
	list []Citation
	byID map[string]int
}

// n is the number of a fact, citing it on first use. A fact that was changed in place since the moment asked about is
// cited again as it is today, since the card of the first citation shows what it was.
func (c *cites) n(f Fact, role string) int {
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	id := f.ID
	x := cite(f, len(c.list)+1, role)
	if n, ok := c.byID[id]; ok && (role != "today" || sameCard(c.list[n-1], x)) {
		return n
	}
	c.byID[id] = len(c.list) + 1
	c.list = append(c.list, x)
	return c.byID[id]
}

// sameCard tells whether two citations of one fact say the same about it.
func sameCard(a, b Citation) bool {
	return a.Text == b.Text && a.ValidFrom == b.ValidFrom && a.ValidTo == b.ValidTo
}

// passage cites a source passage around the first of the words it contains, with the header row of the table that the
// words lie in.
func (c *cites) passage(r map[string]any, words []string) int {
	text := s(r["text"])
	runes := []rune(text)
	low := strings.ToLower(text)
	at := -1
	for _, w := range words {
		if before, _, ok := strings.Cut(low, w); ok {
			p := len([]rune(before))
			if at < 0 || p < at {
				at = p
			}
		}
	}
	at = max(at, 0)
	a := max(0, at-80)
	snip := strings.TrimSpace(string(runes[a:min(len(runes), a+300)]))
	if a > 0 {
		snip = "…" + snip
	}
	if a+300 < len(runes) {
		snip += "…"
	}
	start, title := intOf(r["start"]), s(r["label"])
	c.list = append(c.list, Citation{N: len(c.list) + 1, Kind: "passage", Role: "context", ID: s(r["id"]),
		Text: orStr(title, "source"), Evidence: []Quote{{Quote: snip, DocID: s(r["doc_id"]),
			DocTitle: loose.Text(title),
			Start:    start + a, End: start + min(len(runes), a+300), Context: loose.Text(columnsAt(r, a))}},
		EvidenceCount: 1})
	return len(c.list)
}

// columnsAt is the header row of the table that a place in a passage lies in, also when the table began before the
// passage did.
func columnsAt(r map[string]any, at int) string {
	above := s(r["table_header"])
	if above != "" {
		above += "\n"
	}
	return docs.HeaderAbove(above+s(r["text"]), len([]rune(above))+at)
}

// intOf reads a number as an int.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// withoutPassages is a copy without the passages the rules show, numbered anew. A model looks for passages again and
// gets them in full.
func (c *cites) withoutPassages() *cites {
	out := &cites{byID: map[string]int{}}
	for _, x := range c.list {
		if x.Kind == kindPassage {
			continue
		}
		x.N = len(out.list) + 1
		id := x.ID
		if x.Kind != kindFact {
			id = x.key()
		}
		out.byID[id] = x.N
		out.list = append(out.list, x)
	}
	return out
}
