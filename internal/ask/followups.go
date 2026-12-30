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

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// scopeWords says the point an answer was read at, for the end of its first sentence.
func scopeWords(valid, known *TimeScope) string {
	belief := ""
	if known != nil && known.At != "" {
		belief = ", as known on " + moment(string(known.At))
	}
	switch {
	case valid == nil || (valid.Source == sourceSameDay && belief != ""):
		return belief
	case valid.At != "":
		return " on " + nice(string(valid.At)) + belief
	case valid.To != "":
		return " in " + valid.Label + belief
	case valid.From != "":
		return " " + valid.Label + belief
	}
	return belief
}

// questionFor is the question about one subject and property, optionally at a time.
func questionFor(subject string, p PropertyName, when string) string {
	base, rest, ok := "", "", false
	if p.Kind != "data" {
		base, rest, ok = verb(p.Label)
	}
	if when != "" {
		if ok {
			return strings.ReplaceAll(fmt.Sprintf("What did %s %s %s %s?", subject, base, rest, when), "  ", " ")
		}
		return fmt.Sprintf("What was %s's %s %s?", subject, p.Label, when)
	}
	if ok {
		q := fmt.Sprintf("What does %s %s %s?", subject, base, rest)
		return strings.ReplaceAll(strings.ReplaceAll(q, " ?", "?"), "  ", " ")
	}
	return fmt.Sprintf("What is %s's %s?", subject, p.Label)
}

// longDay writes a day as 20 May 2026.
func longDay(d time.Time) string {
	return fmt.Sprintf("%d %s %d", d.Day(), d.Month().String(), d.Year())
}

// followups are next questions that have an answer, written out in full so each one stands on its own.
func followups(u *understood, interp Interpretation, status, firstTx, today string, lead *Citation) []string {
	if len(u.Ambiguous) > 0 && len(u.Entities) == 0 {
		return []string{}
	}
	subject, p := leadOf(u, lead)
	intent := interp.Intent
	early := firstTx != "" && isoDate(firstTx) < today
	var out []string
	if subject != "" && p != nil && status != statusNone {
		out = propertyFollowups(subject, *p, interp, firstTx, today)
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
func leadOf(u *understood, lead *Citation) (string, *PropertyName) {
	subject := ""
	if lead != nil && lead.Subject != nil {
		subject = lead.Subject.Name
	}
	if subject == "" && len(u.Entities) > 0 {
		subject = u.Entities[0].Name
	}
	if lead != nil && len(u.Properties) > 0 {
		return subject, &lead.Property
	}
	return subject, nil
}

// propertyFollowups are the next questions about the lead fact's subject and property: today, its history, and
// what we believed half-way through the first months of knowledge.
func propertyFollowups(subject string, p PropertyName, interp Interpretation, firstTx, today string) []string {
	var out []string
	intent := interp.Intent
	vb := p.Kind != "data"
	about := subject + "'s " + p.Label + "?"
	if vb {
		about = "what " + subject + " " + p.Label + "?"
	}
	if interp.Valid.At != "" || interp.Known.At != "" {
		out = append(out, strings.Replace(questionFor(subject, p, ""), "?", " today?", 1))
	}
	switch {
	case intent == "history":
	case vb:
		out = append(out, fmt.Sprintf("What is the history of what %s %s?", subject, p.Label))
	default:
		out = append(out, fmt.Sprintf("How did %s's %s change over time?", subject, p.Label))
	}
	if firstTx != "" && isoDate(firstTx) < today && interp.Known.At == "" && intent != "changes" {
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
func (a *Asker) Suggestions(ctx context.Context) (*Suggestions, error) {
	ctx = store.Live(ctx)
	rd := &reader{x: a.B.Explorer()}
	all, err := rd.facts(ctx, "", "", "all", 1500, search.FactQuery{})
	if err != nil {
		return nil, err
	}
	var facts []Fact
	for _, f := range all {
		if usable[f.State] && f.Subject != nil {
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
	return &Suggestions{Questions: basic.OrEmpty(out), Axes: *axes}, nil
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
func moving(facts []Fact, first map[string]string) []Suggestion {
	var g grouped
	for _, f := range facts {
		g.add(f.SubjectID()+"\x00"+f.Property.ID, f)
	}
	var cands [][]Fact
	for _, k := range g.keys {
		fs := g.by[k]
		vals := map[string]bool{}
		dated := true
		for _, f := range fs {
			vals[value(f)] = true
			dated = dated && string(f.ValidFrom) != ""
		}
		if len(vals) > 1 && fs[0].Property.Cardinality == "one" && dated {
			cands = append(cands, fs)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if len(cands[i]) != len(cands[j]) {
			return len(cands[i]) > len(cands[j])
		}
		return cands[i][0].SubjectName() < cands[j][0].SubjectName()
	})
	if len(cands) == 0 {
		return nil
	}
	grp := append([]Fact{}, cands[0]...)
	sortFacts(grp, func(a, b Fact) bool { return string(a.ValidFrom) < string(b.ValidFrom) })
	subject, p := grp[0].SubjectName(), nameOf(grp[0].Property)
	mid := dayOf(string(grp[0].ValidFrom)).AddDate(0, 0, 3)
	out := []Suggestion{{Group: "Right now", Q: questionFor(subject, p, "")},
		{Group: "A day in the world", Q: questionFor(subject, p, "on "+longDay(mid))}}
	if p.Kind == "data" {
		out = append(out, Suggestion{Group: "How it changed", Q: fmt.Sprintf("How did %s's %s change over time?",
			subject, p.Label)})
	} else {
		out = append(out, Suggestion{Group: "How it changed", Q: fmt.Sprintf("What is the history of what %s %s?",
			subject, p.Label)})
	}
	learned := daysOf(grp, first)
	if len(learned) > 1 {
		day := dayOf(learned[len(learned)-1]).AddDate(0, 0, -1)
		about := fmt.Sprintf("what %s %s?", subject, p.Label)
		if p.Kind == "data" {
			about = fmt.Sprintf("%s's %s?", subject, p.Label)
		}
		out = append(out, Suggestion{Group: "What we believed then",
			Q: fmt.Sprintf("What did we believe on %s about %s", longDay(day), about)})
	}
	if every := daysOf(facts, first); len(every) > 2 {
		since := dayOf(every[len(every)-1]).AddDate(0, 0, -21)
		out = append(out, Suggestion{Group: "What we learned",
			Q: fmt.Sprintf("What did we learn since %s?", longDay(since))})
	}
	return out
}

// daysOf are the sorted distinct days the facts were first on record.
func daysOf(fs []Fact, first map[string]string) []string {
	set := map[string]bool{}
	for _, f := range fs {
		if t, ok := first[f.ID]; ok {
			set[isoDate(t)] = true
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
func whoAndWhich(facts []Fact, before []Suggestion) []Suggestion {
	var g grouped
	for _, f := range facts {
		if f.Object != nil && f.State != "superseded" && stance(f) == "asserted" {
			g.add(f.ObjectID()+"\x00"+f.Property.ID, f)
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
		return many[i][0].ObjectName() < many[j][0].ObjectName()
	})
	var out []Suggestion
	if len(many) > 0 {
		f := many[0][0]
		out = append(out, Suggestion{Group: "Who and which",
			Q: fmt.Sprintf("Who %s %s?", f.Property.Label, f.ObjectName())})
	}
	switch {
	case len(before)+len(out) == 0 && len(facts) > 0:
		out = append(out, Suggestion{Group: "Right now",
			Q: fmt.Sprintf("What do we know about %s?", facts[0].SubjectName())})
	case len(facts) > 0:
		f := facts[0]
		if len(many) > 1 {
			f = many[1][0]
		}
		out = append(out, Suggestion{Group: "Everything about one thing",
			Q: fmt.Sprintf("What do we know about %s?", f.SubjectName())})
	}
	return out
}

// axesOf is the extent of transaction time over every version and of valid time over the facts.
func axesOf(ctx context.Context, st *store.Store) (*Axes, error) {
	tx, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "min", Col: "tx_from"},
		store.Agg{Fn: "max", Col: "tx_from"})
	if err != nil {
		return nil, err
	}
	facts := expr.Eq("kind", "assertions")
	valid, err := st.Aggregate(ctx, store.Versions, facts, store.Agg{Fn: "min", Col: "valid_from"},
		store.Agg{Fn: "max", Col: "valid_to"})
	if err != nil {
		return nil, err
	}
	last, err := st.Aggregate(ctx, store.Versions, expr.And(facts, expr.IsNull("valid_to")),
		store.Agg{Fn: "max", Col: "valid_from"})
	if err != nil {
		return nil, err
	}
	until, _ := valid[1].(string)
	since, _ := last[0].(string)
	return &Axes{Tx: Extent{Min: tx[0], Max: tx[1]}, Valid: Extent{Min: valid[0],
			Max: loose.NilIfBlank(max(until, since))}},
		nil
}
