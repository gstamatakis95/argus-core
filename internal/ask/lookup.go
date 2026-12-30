// The facts an answer is made of: the candidates read for what the question names, narrowed by its property,
// class and number filter and ranked, and the answers written from them (nothing in scope, how many, history,
// lookup) with the comparison against today.

package ask

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// inScope keeps the facts that hold in the scope asked for.
func (r *run) inScope(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		var ok bool
		switch {
		case r.intent == "history" && !r.period:
			ok = usable[f.State]
		case r.period:
			ok = overlapsWindow(f, r.vFrom, r.vTo)
		default:
			ok = holdsNow(f, r.tday)
		}
		if ok {
			out = append(out, f)
		}
	}
	return out
}

// candidates reads the facts about what the question names: raw is everything known at tx, any valid time, cand
// what holds in the scope asked for.
func (r *run) candidates() error {
	u := r.u
	point := r.vAt != "" && r.intent != "history"
	switch {
	case len(u.Entities) > 0:
		return r.entityFacts(point)
	case len(u.Properties) > 0 || len(u.Classes) > 0:
		var keys []search.FactQuery
		for _, p := range u.Properties[:min(2, len(u.Properties))] {
			keys = append(keys, search.FactQuery{PropertyID: p.ID})
		}
		if len(keys) == 0 {
			keys = []search.FactQuery{{ClassID: u.Classes[0].ID}}
		}
		for _, k := range keys {
			if point {
				got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", r.upTo(600), k)
				if err != nil {
					return err
				}
				r.cand = append(r.cand, got...)
				continue
			}
			got, err := r.rd.facts(r.ctx, "", r.tx, "all", r.upTo(600), k)
			if err != nil {
				return err
			}
			r.raw = append(r.raw, got...)
			r.cand = append(r.cand, r.inScope(got)...)
		}
	default:
		return r.unanchored(point)
	}
	return nil
}

// upTo is how many facts are read for an answer: all of them when it counts.
func (r *run) upTo(most int) int {
	if r.u.Count {
		return 0
	}
	return most
}

// entityFacts reads the facts of the named entities.
func (r *run) entityFacts(point bool) error {
	ents := r.u.Entities
	for _, e := range ents {
		q := search.FactQuery{EntityID: e.ID}
		got, err := r.rd.facts(r.ctx, "", r.tx, "all", r.upTo(400), q)
		if err != nil {
			return err
		}
		r.raw = append(r.raw, got...)
		if point {
			got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", r.upTo(400), q)
			if err != nil {
				return err
			}
			r.cand = append(r.cand, got...)
		}
	}
	if !point {
		r.cand = r.inScope(r.raw)
	}
	if len(ents) > 1 {
		ids := map[string]bool{}
		for _, e := range ents {
			ids[e.ID] = true
		}
		var both []Fact
		for _, f := range r.cand {
			if len(ids) == 2 && superset(endIDs(f), ids) {
				both = append(both, f)
			}
		}
		if len(both) > 0 {
			r.cand = both
		}
	}
	return nil
}

// superset tells whether a holds every key of b.
func superset(a, b map[string]bool) bool {
	for k := range b {
		if !a[k] {
			return false
		}
	}
	return true
}

// mostRead is how many facts are looked through for words when nothing is named. Beyond it the search picks them.
const mostRead = 1500

// unanchored reads facts when nothing the graph knows is named: hybrid search now, or every fact at the point.
func (r *run) unanchored(point bool) error {
	var pool []Fact
	var err error
	switch {
	case r.tx == "" && r.vAt == "" && !r.period:
		pool, err = r.foundFacts(r.q, basic.LimitOr(r.req.MaxFacts, maxCited), nil, r.when())
	case point:
		pool, err = r.rd.facts(r.ctx, r.vAt, r.tx, "live", mostRead, search.FactQuery{})
	default:
		pool, err = r.rd.facts(r.ctx, "", r.tx, "all", mostRead, search.FactQuery{})
	}
	if err == nil && len(pool) == mostRead {
		pool, err = r.foundFacts(r.q, 50, nil, r.when())
	}
	if err != nil {
		return err
	}
	if r.period || (!point && r.tx != "") {
		pool = r.inScope(pool)
	}
	for _, f := range pool {
		if basic.Overlap(r.kw, factWords(f)) {
			r.cand = append(r.cand, f)
		}
	}
	return nil
}

// narrow drops repeats, keeps the facts of the named properties, classes and number filter, and ranks them.
func (r *run) narrow() {
	r.cand = uniq(r.cand, nil)
	r.raw = uniq(r.raw, usable)
	u := r.u
	if len(r.pids) > 0 {
		hit := r.ofProps(r.cand)
		if len(hit) > 0 || len(u.Entities) == 0 {
			r.cand = hit
		} else {
			r.relaxed = true
		}
	}
	if len(u.Classes) > 0 && len(u.Entities) > 0 && len(r.cand) > 0 {
		r.cand = r.otherEnd()
	}
	if u.Filter != nil && len(r.cand) > 0 {
		r.cand = r.byNumber()
	}
	sortFacts(r.cand, func(a, b Fact) bool {
		sa, sb := score(a, u, r.kw), score(b, u, r.kw)
		if sa != sb {
			return sa > sb
		}
		if va, vb := string(a.ValidFrom), string(b.ValidFrom); va != vb {
			return va < vb
		}
		return a.ID < b.ID
	})
}

// ofProps keeps the facts of the named properties.
func (r *run) ofProps(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		if r.pids[f.Property.ID] {
			out = append(out, f)
		}
	}
	return out
}

// byNumber keeps the facts whose value passes the number filter.
func (r *run) byNumber() []Fact {
	var keep []Fact
	for _, f := range r.cand {
		if x, ok := num(value(f)); ok && r.u.Filter.passes(x) {
			keep = append(keep, f)
		}
	}
	return keep
}

// otherTime tells whether the answer is about another time than now.
func (r *run) otherTime() bool {
	return (r.vAt != "" && r.vAt != r.tday) || r.tx != ""
}

// otherEnd keeps the facts whose other end is of a named class (all of them when none is).
func (r *run) otherEnd() []Fact {
	eids := map[string]bool{}
	for _, e := range r.u.Entities {
		eids[e.ID] = true
	}
	var out []Fact
	for _, f := range r.cand {
		if r.otherIs(f, eids) {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return r.cand
	}
	return out
}

// otherIs tells whether an end of a fact that is not a named entity is of a named class.
func (r *run) otherIs(f Fact, eids map[string]bool) bool {
	for _, end := range []*factview.Entity{f.Subject, f.Object} {
		if end == nil || eids[end.ID] {
			continue
		}
		for _, c := range r.u.Classes {
			if r.o.IsA(end.ClassID, c.ID) {
				return true
			}
		}
	}
	return false
}

// passes applies the condition to a number.
func (c *Filter) passes(x float64) bool {
	n := c.N
	switch c.Op {
	case ">":
		return x > n
	case ">=":
		return x >= n
	case "<":
		return x < n
	case "<=":
		return x <= n
	}
	return x == n
}

// uniq drops repeated facts (and, with states, the facts in other states).
func uniq(fs []Fact, states map[string]bool) []Fact {
	seen := map[string]bool{}
	var out []Fact
	for _, f := range fs {
		if states != nil && !states[f.State] {
			continue
		}
		if id := f.ID; !seen[id] {
			seen[id] = true
			out = append(out, f)
		}
	}
	return out
}

// score ranks a fact for the question: named ends and properties, shared words, confidence and review.
func score(f Fact, u *understood, kw map[string]bool) float64 {
	sc := 0.0
	ends := endIDs(f)
	for _, e := range u.Entities {
		if ends[e.ID] {
			sc += 3.0
		}
	}
	for _, p := range u.Properties {
		if p.ID == f.Property.ID {
			sc += 2.0
			break
		}
	}
	words := factWords(f)
	n := 0
	for k := range kw {
		if words[k] {
			n++
		}
	}
	sc += float64(n) / float64(max(len(kw), 1))
	sc += 0.3 * f.Confidence
	switch f.Review {
	case "ACCEPTED":
		sc += 0.3
	case "REVIEWED":
		sc += 0.2
	}
	if f.State == "pending" {
		sc -= 0.4
	}
	if stance(f) != "asserted" {
		sc -= 0.2
	}
	return sc
}

// signature is what a fact says, for comparing two answers.
func signature(fs []Fact) map[string]bool {
	out := map[string]bool{}
	for _, f := range fs {
		out[sigOf(f)] = true
	}
	return out
}

// sigOf is the signature of one fact.
func sigOf(f Fact) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s", f.SubjectID(), f.Property.ID, value(f), f.AssertionStatus)
}

// sameSet tells whether two sets are equal.
func sameSet(a, b map[string]bool) bool {
	return len(a) == len(b) && superset(a, b)
}

// todayCompare is the same question asked of today, when the answer is about another time.
func (r *run) todayCompare(then []Fact) (*Comparison, error) {
	if !r.otherTime() || (len(r.u.Entities) == 0 && len(r.u.Properties) == 0) {
		return nil, nil
	}
	now, err := r.nowFacts()
	if err != nil {
		return nil, err
	}
	sortFacts(now, func(a, b Fact) bool {
		sa, sb := score(a, r.u, r.kw), score(b, r.u, r.kw)
		if sa != sb {
			return sa > sb
		}
		return a.ID < b.ID
	})
	st := signature(then)
	if sameSet(signature(now), st) {
		if len(then) > 0 {
			return &Comparison{Same: true, Text: "Nothing about this is different today."}, nil
		}
		return nil, nil
	}
	if len(now) == 0 {
		return &Comparison{Same: false, Text: "Today nothing on record holds for this."}, nil
	}
	var diff []Fact
	for _, f := range now {
		if !st[sigOf(f)] {
			diff = append(diff, f)
		}
	}
	if len(diff) == 0 {
		diff = now
	}
	var parts []string
	for _, f := range diff[:min(4, len(diff))] {
		parts = append(parts, fmt.Sprintf("%s [%d]%s.", sentence(f, false), r.cites.n(f, "today"), periodTail(f)))
	}
	text := strings.Join(parts, " ")
	if len(diff) > 4 {
		text += fmt.Sprintf(" And %d more.", len(diff)-4)
	}
	return &Comparison{Same: false, Text: text}, nil
}

// nowFacts are the facts that hold today for what the question names.
func (r *run) nowFacts() ([]Fact, error) {
	u := r.u
	var now []Fact
	if len(u.Entities) > 0 {
		for _, e := range u.Entities {
			got, err := r.holding(search.FactQuery{EntityID: e.ID}, 400)
			if err != nil {
				return nil, err
			}
			now = append(now, got...)
		}
		if len(u.Entities) > 1 {
			now = r.linkingAll(now)
		}
	} else {
		got, err := r.holding(search.FactQuery{PropertyID: u.Properties[0].ID}, 600)
		if err != nil {
			return nil, err
		}
		now = got
	}
	if len(r.pids) > 0 {
		now = r.ofProps(now)
	}
	return now, nil
}

// holding reads the live facts of a query that hold today.
func (r *run) holding(q search.FactQuery, limit int) ([]Fact, error) {
	got, err := r.rd.facts(r.ctx, "", "", "live", limit, q)
	if err != nil {
		return nil, err
	}
	var out []Fact
	for _, f := range got {
		if holdsNow(f, r.tday) {
			out = append(out, f)
		}
	}
	return out, nil
}

// linkingAll keeps the facts that link every named entity (all of them when none does).
func (r *run) linkingAll(fs []Fact) []Fact {
	ids := map[string]bool{}
	for _, e := range r.u.Entities {
		ids[e.ID] = true
	}
	var both []Fact
	for _, f := range fs {
		if superset(endIDs(f), ids) {
			both = append(both, f)
		}
	}
	if len(both) > 0 {
		return both
	}
	return fs
}

// subjName is the name of the first named entity.
func (r *run) subjName() string {
	if len(r.u.Entities) > 0 {
		return r.u.Entities[0].Name
	}
	return ""
}

// ptxt names the asked properties in quotes.
func (r *run) ptxt() string {
	var parts []string
	for _, p := range r.u.Properties[:min(2, len(r.u.Properties))] {
		parts = append(parts, "“"+p.Label+"”")
	}
	return strings.Join(parts, " or ")
}

// dayOf reads the day of a date or instant.
func dayOf(v string) time.Time {
	t, err := time.Parse("2006-01-02", isoDate(v))
	if err != nil {
		return time.Time{}
	}
	return t
}

// away is how many days a fact's valid interval lies from the pivot day (0 when it holds then).
func away(f Fact, pivot time.Time) int {
	a, b := string(f.ValidFrom), string(f.ValidTo)
	lo, hi := time.Time{}, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	if a != "" {
		lo = dayOf(a)
	}
	if b != "" {
		hi = dayOf(b)
	}
	if !lo.After(pivot) && pivot.Before(hi) {
		return 0
	}
	da, db := int(math.Pow10(6)), int(math.Pow10(6))
	if a != "" {
		da = basic.Abs(int(pivot.Sub(lo).Hours() / 24))
	}
	if b != "" {
		db = basic.Abs(int(pivot.Sub(hi).Hours() / 24))
	}
	return min(da, db)
}

// byAway sorts facts by their distance from the pivot day, then id.
func byAway(fs []Fact, pivot time.Time) []Fact {
	out := append([]Fact{}, fs...)
	sortFacts(out, func(a, b Fact) bool {
		if x, y := away(a, pivot), away(b, pivot); x != y {
			return x < y
		}
		return a.ID < b.ID
	})
	return out
}

// nothing answers when no fact holds in the scope: the nearest in time, what else is known, or source passages.
func (r *run) nothing() (*Answer, error) {
	near := r.raw
	if len(r.pids) > 0 {
		near = r.ofProps(r.raw)
	}
	pivot := dayOf(orStr(r.vAt, orStr(r.vFrom, r.tday)))
	ents := r.u.Entities
	switch {
	case len(ents) > 0 && len(near) > 0:
		r.nearest(near, pivot)
	case len(ents) > 0 && (len(r.cand) > 0 || len(r.raw) > 0):
		r.otherFacts(pivot)
	default:
		r.status = statusNone
		why := "No fact on record answers this."
		if r.scope != "" {
			why = "No fact on record answers this" + r.scope + "."
		}
		if err := r.passages(why); err != nil {
			return nil, err
		}
	}
	if r.status == statusPartial && len(r.pids) > 0 {
		c, err := r.todayCompare(nil)
		if err != nil {
			return nil, err
		}
		r.compare = c
	}
	return r.finish()
}

// nearest lists the facts nearest in time to the point asked about.
func (r *run) nearest(near []Fact, pivot time.Time) {
	r.status = statusPartial
	subjName := r.subjName()
	what := "anything about **" + subjName + "**"
	if len(r.pids) > 0 {
		what = "what " + r.ptxt() + " was for **" + subjName + "**"
	}
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record says %s%s. The nearest in time that is on record:", what,
		orStr(r.scope, " today")))
	top := byAway(near, pivot)
	top = top[:min(3, len(top))]
	sortFacts(top, func(a, b Fact) bool { return string(a.ValidFrom) < string(b.ValidFrom) })
	for _, f := range top {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, true), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// otherFacts says nothing links the entity to the property, and lists what is on record about it.
func (r *run) otherFacts(pivot time.Time) {
	r.status = statusPartial
	subjName := r.subjName()
	rest := r.cand
	if len(rest) == 0 {
		rest = byAway(r.raw, pivot)
	}
	known, is := "", "is"
	if r.tx != "" {
		known, is = ", as known on "+moment(r.tx)+",", "was"
	}
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record%s links **%s** to %s at any time. What %s on record "+
		"about %s:", known, subjName, r.ptxt(), is, subjName))
	for _, f := range rest[:min(5, len(rest))] {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// withoutFacts answers from the other sources, when the options leave facts out.
func (r *run) withoutFacts() (*Answer, error) {
	r.status, r.shown = statusNone, true
	r.lines = append(r.lines, "Facts were left out of this answer, as asked.")
	if yes(r.req.Passages, true) {
		hits, _, err := r.foundPassages(r.q, basic.LimitOr(r.req.MaxPassages, fewPassages), r.when())
		if err != nil {
			return nil, err
		}
		r.fitting(hits)
	}
	return r.finish()
}

// passages says why no fact answers, and shows the source passages that mention the words of the question.
func (r *run) passages(why string) error {
	r.shown = true
	r.lines = append(r.lines, why)
	switch {
	case !yes(r.req.Passages, true):
		return nil
	case r.tx != "" && !r.pastPassages():
		r.notes = append(r.notes, "Source passages are only searched as they are today, so none are shown for a "+
			"question about past knowledge.")
		return nil
	}
	rs, err := r.search(search.Request{Q: r.q, Kinds: []string{"chunks"},
		Limit: basic.LimitOr(r.req.MaxPassages, fewPassages), When: r.when()}, "passages")
	if err != nil {
		return err
	}
	var hits []map[string]any
	for _, x := range rs {
		low := strings.ToLower(loose.String(x["text"]))
		if slices.ContainsFunc(r.u.Keywords, func(k string) bool { return strings.Contains(low, k) }) {
			hits = append(hits, x)
		}
	}
	if len(hits) == 0 {
		r.notes = append(r.notes, "Try naming an entity as it appears in the graph, or a property from the schema.")
		return nil
	}
	r.lines = append(r.lines, "These source passages mention the words of the question. They are text nobody has "+
		"turned into facts, not an answer:")
	r.listPassages(hits)
	return nil
}

// moreOf says how many more facts there are than were shown.
func (r *run) moreOf(n int) *More {
	out := &More{Count: n}
	if len(r.u.Entities) > 0 {
		out.EntityID = loose.Text(r.u.Entities[0].ID)
	}
	if len(r.u.Properties) > 0 {
		out.PropertyID = loose.Text(r.u.Properties[0].ID)
	}
	return out
}

// asserted are the candidates stated as fact.
func (r *run) asserted() []Fact {
	var out []Fact
	for _, f := range r.cand {
		if stance(f) == "asserted" {
			out = append(out, f)
		}
	}
	return out
}

// counted are the things that the question asks the number of, in the order of the facts, each with its first fact: the
// ends of the class that is named, or without a class the first end of each fact that the question does not name.
func (r *run) counted() ([]string, map[string]Fact) {
	named, family := map[string]bool{}, map[string]bool(nil)
	for _, e := range r.u.Entities {
		named[e.ID] = true
	}
	if len(r.u.Classes) > 0 {
		family = r.o.Family(r.u.Classes[0].ID)
	}
	var order []string
	first := map[string]Fact{}
	for _, f := range r.asserted() {
		for _, end := range []*factview.Entity{f.Subject, f.Object} {
			if end == nil || named[end.ID] || (family != nil && !family[end.ClassID]) {
				continue
			}
			if _, ok := first[end.ID]; !ok {
				first[end.ID] = f
				order = append(order, end.ID)
			}
			if family == nil {
				break
			}
		}
	}
	return order, first
}

// count answers how many things match.
func (r *run) count() (*Answer, error) {
	order, first := r.counted()
	what := "thing"
	if len(r.u.Classes) > 0 {
		what = r.u.Classes[0].Label
	}
	pl, es, end := "s", "", ":"
	if len(order) == 1 {
		pl, es = "", "es"
	}
	if len(order) == 0 {
		end = "."
	}
	r.lines = append(r.lines, fmt.Sprintf("**%d** %s%s match%s%s%s", len(order), what, pl, es, r.scope, end))
	most := basic.LimitOr(r.req.MaxFacts, maxCited)
	for _, id := range order[:min(most, len(order))] {
		f := first[id]
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "answer"),
			periodTail(f)))
	}
	if len(order) > most {
		r.more = r.moreOf(len(order) - most)
	}
	return r.finish()
}

// history answers with every value along the days of the world.
func (r *run) history() (*Answer, error) {
	hist := append([]Fact{}, r.cand...)
	sortFacts(hist, func(a, b Fact) bool {
		ka := []string{a.Property.Label, a.SubjectName(), string(a.ValidFrom), a.ID}
		kb := []string{b.Property.Label, b.SubjectName(), string(b.ValidFrom), b.ID}
		for i := range ka {
			if ka[i] != kb[i] {
				return ka[i] < kb[i]
			}
		}
		return false
	})
	subjName := r.subjName()
	if len(r.pids) == 0 && len(r.u.Entities) > 0 {
		r.lines = append(r.lines, fmt.Sprintf("Everything on record about **%s** over time%s:", subjName,
			scopeWords(nil, r.known)))
	} else {
		what, forName := "Every value", ""
		if len(r.u.Entities) > 0 {
			what = "The history"
		}
		if subjName != "" {
			forName = " for **" + subjName + "**"
		}
		var v *TimeScope
		if r.period {
			v = r.valid
		}
		r.lines = append(r.lines, fmt.Sprintf("%s on record%s%s:", what, forName, scopeWords(v, r.known)))
	}
	most := basic.LimitOr(r.req.MaxFacts, maxHistory)
	for _, f := range hist[:min(most, len(hist))] {
		vt := string(f.ValidTo)
		tail := periodTail(f)
		if tail == "" {
			tail = ", no dates known"
		}
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, vt != "" && isoDate(vt) <= r.tday),
			r.cites.n(f, "answer"), tail))
	}
	if len(hist) > most {
		r.more = r.moreOf(len(hist) - most)
	}
	tl, err := r.timelineOf(hist)
	if err != nil {
		return nil, err
	}
	r.timeline = tl
	return r.finish()
}

// lookup answers with what holds at the point.
func (r *run) lookup() (*Answer, error) {
	shown := r.cand[:min(basic.LimitOr(r.req.MaxFacts, maxCited), len(r.cand))]
	switch {
	case len(r.pids) == 0 && len(r.u.Entities) == 1 && len(r.u.Classes) == 0:
		r.lines = append(r.lines, fmt.Sprintf("This is what is on record about **%s**%s:", r.subjName(),
			orStr(r.scope, " today")))
		sorted := append([]Fact{}, shown...)
		sortFacts(sorted, func(a, b Fact) bool {
			if la, lb := a.Property.Label, b.Property.Label; la != lb {
				return la < lb
			}
			return string(a.ValidFrom) < string(b.ValidFrom)
		})
		r.bullets(sorted)
	case len(shown) == 1:
		r.single(shown[0])
	default:
		r.lines = append(r.lines, fmt.Sprintf("**%d** facts on record match%s:", len(r.cand), r.scope))
		r.bullets(shown)
	}
	if len(r.cand) > len(shown) {
		r.more = r.moreOf(len(r.cand) - len(shown))
	}
	r.lookupNotes(shown)
	c, err := r.todayCompare(r.cand)
	if err != nil {
		return nil, err
	}
	r.compare = c
	if len(r.u.Entities) > 0 && (len(r.pids) > 0 || len(shown) <= 3) {
		tl, err := r.timelineOf(shown)
		if err != nil {
			return nil, err
		}
		r.timeline = tl
	}
	return r.finish()
}

// bullets lists facts, each with its number among the citations and its period.
func (r *run) bullets(facts []Fact) {
	for _, f := range facts {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "answer"),
			periodTail(f)))
	}
}

// settles tells whether a fact is about everything the question asks: each name, property, class and other word of the
// question is found in it. Only then does it say yes or no.
func (r *run) settles(f Fact) bool {
	words, ends := factWords(f), endIDs(f)
	if r.relaxed || (len(r.pids) > 0 && !r.pids[f.Property.ID]) {
		return false
	}
	for _, w := range r.u.unread {
		if !words[w] {
			return false
		}
	}
	for _, e := range r.u.Entities {
		if !ends[e.ID] {
			return false
		}
	}
	for _, c := range r.u.Classes {
		if !f.TouchesClass(r.o.Family(c.ID)) {
			return false
		}
	}
	return len(r.u.Ambiguous) == 0
}

// met tells whether an entity of the question, or another one with its name, is among the ends of facts.
func (r *run) met(e factview.Entity, ends map[string]bool) bool {
	return slices.ContainsFunc(r.u.Entities, func(x factview.Entity) bool { return x.Name == e.Name && ends[x.ID] })
}

// single answers with one fact, and how long it held.
func (r *run) single(f Fact) {
	lead := strings.TrimLeft(r.scope, ", ")
	if lead != "" {
		lead = strings.ToUpper(lead[:1]) + lead[1:] + ", "
	}
	sn := sentence(f, r.past)
	yn := ""
	if r.u.YesNo && r.settles(f) && (stance(f) == "asserted" || stance(f) == "negated") {
		yn = "Yes. "
		if stance(f) == "negated" {
			yn = "No. "
		}
	}
	if lead == "" && !strings.HasPrefix(sn, "**") && sn != "" {
		sn = strings.ToUpper(sn[:1]) + sn[1:]
	}
	r.lines = append(r.lines, fmt.Sprintf("%s%s%s [%d].", yn, lead, sn, r.cites.n(f, "answer")))
	if p := period(f); p != "" {
		verb := "holds"
		if vt := string(f.ValidTo); vt != "" && isoDate(vt) <= r.tday {
			verb = "held"
		}
		r.lines = append(r.lines, fmt.Sprintf("That %s %s.", verb, p))
	}
}

// lookupNotes notes disagreeing sources, named entities left out, facts held for review and no review at all.
func (r *run) lookupNotes(shown []Fact) {
	var keys []string
	vals := map[string]map[string]bool{}
	for _, f := range r.asserted() {
		if f.Property.Cardinality == "one" && f.Subject != nil && !r.period {
			k := f.SubjectID() + "\x00" + f.Property.Label
			if vals[k] == nil {
				vals[k] = map[string]bool{}
				keys = append(keys, k)
			}
			vals[k][value(f)] = true
		}
	}
	for _, k := range keys {
		if len(vals[k]) > 1 {
			_, pl, _ := strings.Cut(k, "\x00")
			r.notes = append(r.notes,
				fmt.Sprintf("The sources disagree: “%s” takes one value at a time, and %d are on "+
					"record for the same moment. Worth a review.", pl, len(vals[k])))
		}
	}
	r.coverageNotes(shown)
}

// coverageNotes notes named entities left out, facts held for review and facts nobody reviewed.
func (r *run) coverageNotes(shown []Fact) {
	ends := map[string]bool{}
	for _, f := range r.cand {
		for k := range endIDs(f) {
			ends[k] = true
		}
	}
	for _, e := range r.u.Entities {
		if !r.met(e, ends) {
			r.notes = append(r.notes, e.Name+" was recognised in the question but is not part of these facts. "+
				"Questions that combine two conditions are not supported yet.")
		}
	}
	for _, f := range shown {
		if f.State == "pending" {
			r.notes = append(r.notes, "At least one of these facts is held for review because the agents were not "+
				"sure of it.")
			break
		}
	}
	all := true
	for _, c := range r.cites.list {
		if c.CitedFact == nil || c.Review != "UNREVIEWED" {
			all = false
		}
	}
	if all {
		r.notes = append(r.notes, "No person has reviewed these facts yet.")
	}
}
