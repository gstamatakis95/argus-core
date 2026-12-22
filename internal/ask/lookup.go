// The facts an answer is made of: the candidates read for what the question names, narrowed by its property,
// class and number filter and ranked, and the answers written from them (nothing in scope, how many, history,
// lookup) with the comparison against today.

package ask

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/search"
)

// inScope keeps the facts that hold in the scope asked for.
func (r *run) inScope(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		var ok bool
		switch {
		case r.intent == "history" && !r.period:
			ok = usable[s(f["state"])]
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
			keys = append(keys, search.FactQuery{PropertyID: s(p["id"])})
		}
		if len(keys) == 0 {
			keys = []search.FactQuery{{ClassID: s(u.Classes[0]["id"])}}
		}
		for _, k := range keys {
			if point {
				got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", 600, k)
				if err != nil {
					return err
				}
				r.cand = append(r.cand, got...)
				continue
			}
			got, err := r.rd.facts(r.ctx, "", r.tx, "all", 600, k)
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

// entityFacts reads the facts of the named entities.
func (r *run) entityFacts(point bool) error {
	ents := r.u.Entities
	for _, e := range ents {
		q := search.FactQuery{EntityID: s(e["id"])}
		got, err := r.rd.facts(r.ctx, "", r.tx, "all", 400, q)
		if err != nil {
			return err
		}
		r.raw = append(r.raw, got...)
		if point {
			got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", 400, q)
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
			ids[s(e["id"])] = true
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

// unanchored reads facts when nothing the graph knows is named: hybrid search now, or every fact at the point.
func (r *run) unanchored(point bool) error {
	var pool []Fact
	switch {
	case r.tx == "" && r.vAt == "" && !r.period:
		res, err := r.a.B.Search(r.ctx, search.Request{Q: r.q, Kinds: []string{"facts"}, Mode: "hybrid", Limit: 8,
			Trace: true, Recipe: r.recipe(), ForAsk: true, Models: r.req.Models})
		if err != nil {
			return err
		}
		rs, _ := res["results"].([]map[string]any)
		r.rd.reads = append(r.rd.reads, map[string]any{"step": "hybrid search", "kind": "facts", "found": len(rs),
			"retrievers": m(res["trace"])["retrievers"]})
		ids := make([]string, 0, len(rs))
		for _, x := range rs {
			ids = append(ids, s(x["id"]))
		}
		got, err := r.rd.byIDs(r.ctx, ids, "")
		if err != nil {
			return err
		}
		for _, f := range got {
			if usable[s(f["state"])] {
				pool = append(pool, f)
			}
		}
	case point:
		got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", 1500, search.FactQuery{})
		if err != nil {
			return err
		}
		pool = got
	default:
		got, err := r.rd.facts(r.ctx, "", r.tx, "all", 1500, search.FactQuery{})
		if err != nil {
			return err
		}
		pool = r.inScope(got)
	}
	for _, f := range pool {
		if overlaps(r.kw, factWords(f)) {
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
	if len(u.Filter) > 0 && len(r.cand) > 0 {
		r.cand = r.byNumber()
	}
	sortFacts(r.cand, func(a, b Fact) bool {
		sa, sb := score(a, u, r.kw), score(b, u, r.kw)
		if sa != sb {
			return sa > sb
		}
		if va, vb := s(a["valid_from"]), s(b["valid_from"]); va != vb {
			return va < vb
		}
		return s(a["id"]) < s(b["id"])
	})
}

// ofProps keeps the facts of the named properties.
func (r *run) ofProps(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		if r.pids[s(prop(f)["id"])] {
			out = append(out, f)
		}
	}
	return out
}

// byNumber keeps the facts whose value passes the number filter.
func (r *run) byNumber() []Fact {
	var keep []Fact
	for _, f := range r.cand {
		if x, ok := num(value(f)); ok && passes(s(r.u.Filter["op"]), x, r.u.Filter["n"].(float64)) {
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
		eids[s(e["id"])] = true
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
	for _, end := range []map[string]any{subj(f), obj(f)} {
		if end == nil || eids[s(end["id"])] {
			continue
		}
		for _, c := range r.u.Classes {
			if r.o.IsA(s(end["class_id"]), s(c["id"])) {
				return true
			}
		}
	}
	return false
}

// passes applies a comparison.
func passes(op string, x, n float64) bool {
	switch op {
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
		if states != nil && !states[s(f["state"])] {
			continue
		}
		if id := s(f["id"]); !seen[id] {
			seen[id] = true
			out = append(out, f)
		}
	}
	return out
}

// score ranks a fact for the question: named ends and properties, shared words, confidence and review.
func score(f Fact, u *Understood, kw map[string]bool) float64 {
	sc := 0.0
	ends := endIDs(f)
	for _, e := range u.Entities {
		if ends[s(e["id"])] {
			sc += 3.0
		}
	}
	for _, p := range u.Properties {
		if s(p["id"]) == s(prop(f)["id"]) {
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
	conf, _ := f["confidence"].(float64)
	sc += 0.3 * conf
	switch s(f["review"]) {
	case "ACCEPTED":
		sc += 0.3
	case "REVIEWED":
		sc += 0.2
	}
	if s(f["state"]) == "pending" {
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
	return fmt.Sprintf("%v\x00%s\x00%s\x00%v", subj(f)["id"], s(prop(f)["id"]), value(f), f["assertion_status"])
}

// sameSet tells whether two sets are equal.
func sameSet(a, b map[string]bool) bool {
	return len(a) == len(b) && superset(a, b)
}

// todayCompare is the same question asked of today, when the answer is about another time.
func (r *run) todayCompare(then []Fact) (any, error) {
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
		return s(a["id"]) < s(b["id"])
	})
	st := signature(then)
	if sameSet(signature(now), st) {
		if len(then) > 0 {
			return map[string]any{"same": true, "text": "Nothing about this is different today."}, nil
		}
		return nil, nil
	}
	if len(now) == 0 {
		return map[string]any{"same": false, "text": "Today nothing on record holds for this."}, nil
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
		parts = append(parts, fmt.Sprintf("%s [%d]%s.", Sentence(f, false), r.cites.n(f, "today"), periodTail(f)))
	}
	text := strings.Join(parts, " ")
	if len(diff) > 4 {
		text += fmt.Sprintf(" And %d more.", len(diff)-4)
	}
	return map[string]any{"same": false, "text": text}, nil
}

// nowFacts are the facts that hold today for what the question names.
func (r *run) nowFacts() ([]Fact, error) {
	u := r.u
	var now []Fact
	if len(u.Entities) > 0 {
		for _, e := range u.Entities {
			got, err := r.holding(search.FactQuery{EntityID: s(e["id"])}, 400)
			if err != nil {
				return nil, err
			}
			now = append(now, got...)
		}
		if len(u.Entities) > 1 {
			now = r.linkingAll(now)
		}
	} else {
		got, err := r.holding(search.FactQuery{PropertyID: s(u.Properties[0]["id"])}, 600)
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
		ids[s(e["id"])] = true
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
		return s(r.u.Entities[0]["name"])
	}
	return ""
}

// ptxt names the asked properties in quotes.
func (r *run) ptxt() string {
	var parts []string
	for _, p := range r.u.Properties[:min(2, len(r.u.Properties))] {
		parts = append(parts, "“"+s(p["label"])+"”")
	}
	return strings.Join(parts, " or ")
}

// dayOf reads the day of a date or instant.
func dayOf(v string) time.Time {
	t, err := time.Parse("2006-01-02", head(v, 10))
	if err != nil {
		return time.Time{}
	}
	return t
}

// away is how many days a fact's valid interval lies from the pivot day (0 when it holds then).
func away(f Fact, pivot time.Time) int {
	a, b := s(f["valid_from"]), s(f["valid_to"])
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
		da = abs(int(pivot.Sub(lo).Hours() / 24))
	}
	if b != "" {
		db = abs(int(pivot.Sub(hi).Hours() / 24))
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
		return s(a["id"]) < s(b["id"])
	})
	return out
}

// nothing answers when no fact holds in the scope: the nearest in time, what else is known, or source passages.
func (r *run) nothing() (map[string]any, error) {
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
		r.status = "none"
		if err := r.passages(); err != nil {
			return nil, err
		}
	}
	if r.status == "partial" && len(r.pids) > 0 {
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
	r.status = "partial"
	subjName := r.subjName()
	what := "anything about **" + subjName + "**"
	if len(r.pids) > 0 {
		what = "what " + r.ptxt() + " was for **" + subjName + "**"
	}
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record says %s%s. The nearest in time that is on record:", what,
		orStr(r.scope, " today")))
	top := byAway(near, pivot)
	top = top[:min(3, len(top))]
	sortFacts(top, func(a, b Fact) bool { return s(a["valid_from"]) < s(b["valid_from"]) })
	for _, f := range top {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, true), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// otherFacts says nothing links the entity to the property, and lists what is on record about it.
func (r *run) otherFacts(pivot time.Time) {
	r.status = "partial"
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
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, r.past), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// passages says no fact answers, and shows the source passages that mention the words of the question.
func (r *run) passages() error {
	line := "No fact on record answers this."
	if r.scope != "" {
		line = "No fact on record answers this" + r.scope + "."
	}
	r.lines = append(r.lines, line)
	if r.tx != "" {
		r.notes = append(r.notes, "Source passages are only searched as they are today, so none are shown for a "+
			"question about past knowledge.")
		return nil
	}
	res, err := r.a.B.Search(r.ctx, search.Request{Q: r.q, Kinds: []string{"chunks"}, Mode: "hybrid", Limit: 3,
		Trace: true, Recipe: r.recipe(), ForAsk: true, Models: r.req.Models})
	if err != nil {
		return err
	}
	rs, _ := res["results"].([]map[string]any)
	r.rd.reads = append(r.rd.reads, map[string]any{"step": "hybrid search", "kind": "passages", "found": len(rs),
		"retrievers": m(res["trace"])["retrievers"]})
	var hits []map[string]any
	for _, x := range rs {
		low := strings.ToLower(s(x["text"]))
		for _, k := range r.u.Keywords {
			if strings.Contains(low, k) {
				hits = append(hits, x)
				break
			}
		}
	}
	if len(hits) == 0 {
		r.notes = append(r.notes, "Try naming an entity as it appears in the graph, or a property from the schema.")
		return nil
	}
	r.lines = append(r.lines, "These source passages mention the words of the question. They are text nobody has "+
		"turned into facts, not an answer:")
	for _, x := range hits {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]", orStr(s(x["label"]), "A source"),
			r.cites.passage(x, r.u.Keywords)))
	}
	return nil
}

// moreOf says how many more facts there are than were shown.
func (r *run) moreOf(n int) map[string]any {
	out := map[string]any{"count": n, "entity_id": nil, "property_id": nil}
	if len(r.u.Entities) > 0 {
		out["entity_id"] = r.u.Entities[0]["id"]
	}
	if len(r.u.Properties) > 0 {
		out["property_id"] = r.u.Properties[0]["id"]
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

// count answers how many things match.
func (r *run) count() (map[string]any, error) {
	eids := map[string]bool{}
	for _, e := range r.u.Entities {
		eids[s(e["id"])] = true
	}
	var order []string
	first := map[string]Fact{}
	for _, f := range r.asserted() {
		for _, end := range []map[string]any{subj(f), obj(f)} {
			if end != nil && !eids[s(end["id"])] {
				if _, ok := first[s(end["id"])]; !ok {
					first[s(end["id"])] = f
					order = append(order, s(end["id"]))
				}
				break
			}
		}
	}
	what := "thing"
	if len(r.u.Classes) > 0 {
		what = s(r.u.Classes[0]["label"])
	}
	pl, es := "s", ""
	if len(order) == 1 {
		pl, es = "", "es"
	}
	r.lines = append(r.lines, fmt.Sprintf("**%d** %s%s match%s%s:", len(order), what, pl, es, r.scope))
	for _, id := range order[:min(maxCited, len(order))] {
		f := first[id]
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, r.past), r.cites.n(f, "answer"),
			periodTail(f)))
	}
	if len(order) > maxCited {
		r.more = r.moreOf(len(order) - maxCited)
	}
	return r.finish()
}

// history answers with every value along the days of the world.
func (r *run) history() (map[string]any, error) {
	hist := append([]Fact{}, r.cand...)
	sortFacts(hist, func(a, b Fact) bool {
		ka := []string{s(prop(a)["label"]), s(subj(a)["name"]), s(a["valid_from"]), s(a["id"])}
		kb := []string{s(prop(b)["label"]), s(subj(b)["name"]), s(b["valid_from"]), s(b["id"])}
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
		var v map[string]any
		if r.period {
			v = r.valid
		}
		r.lines = append(r.lines, fmt.Sprintf("%s on record%s%s:", what, forName, scopeWords(v, r.known)))
	}
	for _, f := range hist[:min(12, len(hist))] {
		vt := s(f["valid_to"])
		tail := periodTail(f)
		if tail == "" {
			tail = ", no dates known"
		}
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, vt != "" && head(vt, 10) <= r.tday),
			r.cites.n(f, "answer"), tail))
	}
	if len(hist) > 12 {
		r.more = r.moreOf(len(hist) - 12)
	}
	tl, err := r.timelineOf(hist)
	if err != nil {
		return nil, err
	}
	r.timeline = tl
	return r.finish()
}

// lookup answers with what holds at the point.
func (r *run) lookup() (map[string]any, error) {
	shown := r.cand[:min(maxCited, len(r.cand))]
	switch {
	case len(r.pids) == 0 && len(r.u.Entities) == 1 && len(r.u.Classes) == 0:
		r.lines = append(r.lines, fmt.Sprintf("This is what is on record about **%s**%s:", r.subjName(),
			orStr(r.scope, " today")))
		sorted := append([]Fact{}, shown...)
		sortFacts(sorted, func(a, b Fact) bool {
			if la, lb := s(prop(a)["label"]), s(prop(b)["label"]); la != lb {
				return la < lb
			}
			return s(a["valid_from"]) < s(b["valid_from"])
		})
		for _, f := range sorted {
			r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, r.past), r.cites.n(f, "answer"),
				periodTail(f)))
		}
	case len(shown) == 1:
		r.single(shown[0])
	default:
		r.lines = append(r.lines, fmt.Sprintf("**%d** facts on record match%s:", len(r.cand), r.scope))
		for _, f := range shown {
			r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", Sentence(f, r.past), r.cites.n(f, "answer"),
				periodTail(f)))
		}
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

// settles tells whether a fact is about everything the question asks: each name, property, class and other word of the
// question is found in it. Only then does it say yes or no.
func (r *run) settles(f Fact) bool {
	words, ends := factWords(f), endIDs(f)
	if r.relaxed || (len(r.pids) > 0 && !r.pids[s(prop(f)["id"])]) {
		return false
	}
	for _, w := range r.u.unread {
		if !words[w] {
			return false
		}
	}
	for _, e := range r.u.Entities {
		if !ends[s(e["id"])] {
			return false
		}
	}
	for _, c := range r.u.Classes {
		if !r.o.IsA(s(subj(f)["class_id"]), s(c["id"])) && !r.o.IsA(s(obj(f)["class_id"]), s(c["id"])) {
			return false
		}
	}
	return len(r.u.Ambiguous) == 0
}

// single answers with one fact, and how long it held.
func (r *run) single(f Fact) {
	lead := strings.TrimLeft(r.scope, ", ")
	if lead != "" {
		lead = strings.ToUpper(lead[:1]) + lead[1:] + ", "
	}
	sn := Sentence(f, r.past)
	yn := ""
	st := s(f["assertion_status"])
	if r.u.YesNo && r.settles(f) && (st == "asserted" || st == "negated" || f["assertion_status"] == nil) {
		yn = "Yes. "
		if st == "negated" {
			yn = "No. "
		}
	}
	if lead == "" && !strings.HasPrefix(sn, "**") && sn != "" {
		sn = strings.ToUpper(sn[:1]) + sn[1:]
	}
	r.lines = append(r.lines, fmt.Sprintf("%s%s%s [%d].", yn, lead, sn, r.cites.n(f, "answer")))
	if p := period(f); p != "" {
		verb := "holds"
		if vt := s(f["valid_to"]); vt != "" && head(vt, 10) <= r.tday {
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
		if prop(f)["cardinality"] == "one" && subj(f) != nil && !r.period {
			k := s(subj(f)["id"]) + "\x00" + s(prop(f)["label"])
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
		if !ends[s(e["id"])] {
			r.notes = append(r.notes, s(e["name"])+" was recognised in the question but is not part of these facts. "+
				"Questions that combine two conditions are not supported yet.")
		}
	}
	for _, f := range shown {
		if s(f["state"]) == "pending" {
			r.notes = append(r.notes, "At least one of these facts is held for review because the agents were not "+
				"sure of it.")
			break
		}
	}
	all := true
	for _, c := range r.cites.list {
		if c["review"] != "UNREVIEWED" {
			all = false
		}
	}
	if all {
		r.notes = append(r.notes, "No person has reviewed these facts yet.")
	}
}
