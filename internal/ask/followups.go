// The words around an answer: the scope it was read at, the next questions that have an answer, and the
// starter questions written from what is in the graph.

package ask

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// scopeWords says the point an answer was read at, for the end of its first sentence.
func scopeWords(valid, known map[string]any) string {
	out := ""
	if strings.HasPrefix(s(valid["source"]), "same day") && s(known["at"]) != "" {
		return ", as known on " + moment(s(known["at"]))
	}
	switch {
	case s(valid["at"]) != "":
		out += " on " + nice(s(valid["at"]))
	case s(valid["from"]) != "" || s(valid["to"]) != "":
		in := ""
		if s(valid["to"]) != "" {
			in = "in"
		}
		out += strings.ReplaceAll(fmt.Sprintf(" %s %s", in, s(valid["label"])), "  ", " ")
	}
	if s(known["at"]) != "" {
		out += ", as known on " + moment(s(known["at"]))
	}
	return out
}

// questionFor is the question about one subject and property, optionally at a time.
func questionFor(subject string, p map[string]any, when string) string {
	base, rest, ok := "", "", false
	if p["kind"] != "data" {
		base, rest, ok = verb(s(p["label"]))
	}
	if when != "" {
		if ok {
			return strings.ReplaceAll(fmt.Sprintf("What did %s %s %s %s?", subject, base, rest, when), "  ", " ")
		}
		return fmt.Sprintf("What was %s's %s %s?", subject, s(p["label"]), when)
	}
	if ok {
		q := fmt.Sprintf("What does %s %s %s?", subject, base, rest)
		return strings.ReplaceAll(strings.ReplaceAll(q, " ?", "?"), "  ", " ")
	}
	return fmt.Sprintf("What is %s's %s?", subject, s(p["label"]))
}

// longDay writes a day as 20 May 2026.
func longDay(d time.Time) string {
	return fmt.Sprintf("%d %s %d", d.Day(), d.Month().String(), d.Year())
}

// followups are next questions that have an answer, written out in full so each one stands on its own.
func followups(u *Understood, interp map[string]any, status, firstTx, today string, lead map[string]any) []string {
	if len(u.Ambiguous) > 0 && len(u.Entities) == 0 {
		return []string{}
	}
	subject, p := leadOf(u, lead)
	intent := s(interp["intent"])
	early := firstTx != "" && head(firstTx, 10) < today
	var out []string
	if subject != "" && p != nil && status != "none" {
		out = propertyFollowups(subject, p, interp, firstTx, today)
	}
	if subject != "" {
		if len(u.Properties) > 0 || intent != "lookup" {
			out = append(out, fmt.Sprintf("What do we know about %s?", subject))
		}
		if early && intent != "changes" {
			mo, _ := strconv.Atoi(firstTx[5:7])
			out = append(out, fmt.Sprintf("What changed about %s since %s %s?", subject, time.Month(mo).String(),
				firstTx[:4]))
		}
	}
	return out[:min(4, len(out))]
}

// leadOf is the subject and property the follow-ups are about: the lead fact's, else the first named entity.
func leadOf(u *Understood, lead map[string]any) (string, map[string]any) {
	subject := ""
	if lead != nil && lead["subject"] != nil {
		subject = s(m(lead["subject"])["name"])
	}
	if subject == "" && len(u.Entities) > 0 {
		subject = s(u.Entities[0]["name"])
	}
	var p map[string]any
	if lead != nil && len(u.Properties) > 0 {
		p = m(lead["property"])
	}
	return subject, p
}

// propertyFollowups are the next questions about the lead fact's subject and property: today, its history, and
// what we believed half-way through the first months of knowledge.
func propertyFollowups(subject string, p, interp map[string]any, firstTx, today string) []string {
	var out []string
	valid, known := m(interp["valid"]), m(interp["known"])
	intent := s(interp["intent"])
	vb := p["kind"] != "data"
	about := subject + "'s " + s(p["label"]) + "?"
	if vb {
		about = "what " + subject + " " + s(p["label"]) + "?"
	}
	if s(valid["at"]) != "" || s(known["at"]) != "" {
		out = append(out, strings.Replace(questionFor(subject, p, ""), "?", " today?", 1))
	}
	switch {
	case intent == "history":
	case vb:
		out = append(out, fmt.Sprintf("What is the history of what %s %s?", subject, s(p["label"])))
	default:
		out = append(out, fmt.Sprintf("How did %s's %s change over time?", subject, s(p["label"])))
	}
	if firstTx != "" && head(firstTx, 10) < today && s(known["at"]) == "" && intent != "changes" {
		f, t := dayOf(firstTx), dayOf(today)
		end := f.AddDate(0, 0, 240)
		if t.Before(end) {
			end = t
		}
		d := f.AddDate(0, 0, int(end.Sub(f).Hours()/24)/2)
		out = append(out, fmt.Sprintf("What did we believe on %s about %s", longDay(d), about))
	}
	return out
}

// Suggestions are starter questions written from what is in the graph, so each one has an answer, and the
// extent of both time axes.
func (a *Asker) Suggestions(ctx context.Context) (map[string]any, error) {
	ctx = store.WithView(ctx, bitemporal.Point{})
	rd := &reader{x: a.B.Explorer()}
	all, err := rd.facts(ctx, "", "", "all", 1500, search.FactQuery{})
	if err != nil {
		return nil, err
	}
	var facts []Fact
	for _, f := range all {
		if usable[s(f["state"])] && subj(f) != nil {
			facts = append(facts, f)
		}
	}
	st := a.B.K.Store()
	axes, err := axesOf(ctx, st)
	if err != nil {
		return nil, err
	}
	vs, err := st.Learned(ctx, "assertions", "", "", 20000)
	if err != nil {
		return nil, err
	}
	first := map[string]string{}
	for _, v := range vs {
		id, t := store.Str(v, "id"), store.Str(v, "tx_from")
		if f, ok := first[id]; !ok || t < f {
			first[id] = t
		}
	}
	out := moving(facts, first)
	out = append(out, whoAndWhich(facts, out)...)
	return map[string]any{"questions": list(out), "axes": axes}, nil
}

// group is facts that share a key, in the order the key was first seen.
type grouped struct {
	keys []string
	by   map[string][]Fact
}

// add puts a fact in its group.
func (g *grouped) add(k string, f Fact) {
	if g.by == nil {
		g.by = map[string][]Fact{}
	}
	if _, ok := g.by[k]; !ok {
		g.keys = append(g.keys, k)
	}
	g.by[k] = append(g.by[k], f)
}

// moving writes the questions about the (subject, property) pair whose value changed most.
func moving(facts []Fact, first map[string]string) []map[string]any {
	var g grouped
	for _, f := range facts {
		g.add(s(subj(f)["id"])+"\x00"+s(prop(f)["id"]), f)
	}
	var cands [][]Fact
	for _, k := range g.keys {
		fs := g.by[k]
		vals := map[string]bool{}
		dated := true
		for _, f := range fs {
			vals[value(f)] = true
			dated = dated && s(f["valid_from"]) != ""
		}
		if len(vals) > 1 && prop(fs[0])["cardinality"] == "one" && dated {
			cands = append(cands, fs)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if len(cands[i]) != len(cands[j]) {
			return len(cands[i]) > len(cands[j])
		}
		return s(subj(cands[i][0])["name"]) < s(subj(cands[j][0])["name"])
	})
	if len(cands) == 0 {
		return nil
	}
	grp := append([]Fact{}, cands[0]...)
	sortFacts(grp, func(a, b Fact) bool { return s(a["valid_from"]) < s(b["valid_from"]) })
	subject, p := s(subj(grp[0])["name"]), prop(grp[0])
	mid := dayOf(s(grp[0]["valid_from"])).AddDate(0, 0, 3)
	out := []map[string]any{{"group": "Right now", "q": questionFor(subject, p, "")},
		{"group": "A day in the world", "q": questionFor(subject, p, "on "+longDay(mid))}}
	if p["kind"] == "data" {
		out = append(out, map[string]any{"group": "How it changed",
			"q": fmt.Sprintf("How did %s's %s change over time?", subject, s(p["label"]))})
	} else {
		out = append(out, map[string]any{"group": "How it changed",
			"q": fmt.Sprintf("What is the history of what %s %s?", subject, s(p["label"]))})
	}
	learned := daysOf(grp, first)
	if len(learned) > 1 {
		day := dayOf(learned[len(learned)-1]).AddDate(0, 0, -1)
		about := fmt.Sprintf("what %s %s?", subject, s(p["label"]))
		if p["kind"] == "data" {
			about = fmt.Sprintf("%s's %s?", subject, s(p["label"]))
		}
		out = append(out, map[string]any{"group": "What we believed then",
			"q": fmt.Sprintf("What did we believe on %s about %s", longDay(day), about)})
	}
	if every := daysOf(facts, first); len(every) > 2 {
		since := dayOf(every[len(every)-1]).AddDate(0, 0, -21)
		out = append(out, map[string]any{"group": "What we learned",
			"q": fmt.Sprintf("What did we learn since %s?", longDay(since))})
	}
	return out
}

// daysOf are the sorted distinct days the facts were first on record.
func daysOf(fs []Fact, first map[string]string) []string {
	set := map[string]bool{}
	for _, f := range fs {
		if t, ok := first[s(f["id"])]; ok {
			set[head(t, 10)] = true
		}
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// whoAndWhich writes the question about the object most facts point to, and the one about everything known of a
// subject.
func whoAndWhich(facts []Fact, before []map[string]any) []map[string]any {
	var g grouped
	for _, f := range facts {
		if obj(f) != nil && s(f["state"]) != "superseded" && stance(f) == "asserted" {
			g.add(s(obj(f)["id"])+"\x00"+s(prop(f)["id"]), f)
		}
	}
	var many [][]Fact
	for _, k := range g.keys {
		if len(g.by[k]) > 1 {
			many = append(many, g.by[k])
		}
	}
	sort.SliceStable(many, func(i, j int) bool {
		if len(many[i]) != len(many[j]) {
			return len(many[i]) > len(many[j])
		}
		return s(obj(many[i][0])["name"]) < s(obj(many[j][0])["name"])
	})
	var out []map[string]any
	if len(many) > 0 {
		f := many[0][0]
		out = append(out, map[string]any{"group": "Who and which",
			"q": fmt.Sprintf("Who %s %s?", s(prop(f)["label"]), s(obj(f)["name"]))})
	}
	switch {
	case len(before)+len(out) == 0 && len(facts) > 0:
		out = append(out, map[string]any{"group": "Right now",
			"q": fmt.Sprintf("What do we know about %s?", s(subj(facts[0])["name"]))})
	case len(facts) > 0:
		f := facts[0]
		if len(many) > 1 {
			f = many[1][0]
		}
		out = append(out, map[string]any{"group": "Everything about one thing",
			"q": fmt.Sprintf("What do we know about %s?", s(subj(f)["name"]))})
	}
	return out
}

// axesOf is the extent of transaction time over every version and of valid time over the facts.
func axesOf(ctx context.Context, st *store.Store) (map[string]any, error) {
	tx, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "min", Col: "tx_from"},
		store.Agg{Fn: "max", Col: "tx_from"})
	if err != nil {
		return nil, err
	}
	vs, err := st.Range(ctx, store.Window{Kind: "assertions", Limit: 200000})
	if err != nil {
		return nil, err
	}
	vmin, vmax := "", ""
	for _, v := range vs {
		if f := store.Str(v, "valid_from"); f != "" && (vmin == "" || f < vmin) {
			vmin = f
		}
		hi := store.Str(v, "valid_to")
		if hi == "" {
			hi = store.Str(v, "valid_from")
		}
		if hi != "" && hi > vmax {
			vmax = hi
		}
	}
	return map[string]any{"tx": map[string]any{"min": tx[0], "max": tx[1]},
		"valid": map[string]any{"min": nullable(vmin), "max": nullable(vmax)}}, nil
}
