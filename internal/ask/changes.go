// What our knowledge gained, changed or dropped in a window of transaction time, and the timeline of the
// (subject, property) pairs an answer sits inside, both read from the version log with names from current belief.

package ask

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// labels names ids from current belief, so an old version still reads well (temporal_views.Labels).
type labels struct {
	ents map[string]store.Row
	o    *search.Schema
}

// newLabels reads the entities and the ontology as currently believed.
func newLabels(ctx context.Context, x *search.Explorer) (*labels, error) {
	g, err := x.Load(store.Live(ctx))
	if err != nil {
		return nil, err
	}
	return &labels{ents: g.Entities, o: g.Schema}, nil
}

// Labeller makes a function that names a thing of a kind by its state, on one line. extra are entities that are on
// record nowhere, such as those of a change that was only tried.
func (a *Asker) Labeller(ctx context.Context, extra []store.Row) (func(kind string, data map[string]any) string,
	error) {
	_, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range extra {
		lab.ents[store.Str(e, "id")] = e
	}
	return func(kind string, data map[string]any) string {
		if kind == "assertions" {
			return lab.fact(data).String()
		}
		return describe(data)
	}, nil
}

// ent is the name of an entity, following merges, empty when there is none.
func (l *labels) ent(id string) string {
	return store.Str(knowledge.Survivor(l.ents, id), "name")
}

// prop is the label of a property, or its id.
func (l *labels) prop(id string) string {
	r := l.o.Resolve(id)
	if r == "" {
		r = id
	}
	if p, ok := l.o.Property(r); ok {
		return p.Label
	}
	return id
}

// namedFact is one version of a fact with names in place of ids.
type namedFact struct {
	ID              string     `json:"id"`
	Subject         loose.Text `json:"subject"`
	Property        string     `json:"property"`
	Value           any        `json:"value"`
	AssertionStatus string     `json:"assertion_status"`
	State           string     `json:"state"`
}

// String is the fact on one line.
func (f namedFact) String() string {
	return fmt.Sprintf("%s · %s · %s", loose.Show(loose.OrNil(string(f.Subject))), f.Property, loose.Show(f.Value))
}

// fact names the ends, property and value of a version's data.
func (l *labels) fact(d map[string]any) namedFact {
	value := factview.Value(d)
	if id := loose.String(d["object_id"]); id != "" {
		value = loose.NilIfBlank(l.ent(id))
	}
	return namedFact{ID: loose.String(d["id"]), Subject: loose.Text(l.ent(loose.String(d["subject_id"]))),
		Property: l.prop(loose.String(d["property_id"])),
		Value:    value, AssertionStatus: loose.String(d["assertion_status"]), State: loose.String(d["status"])}
}

// changes answers what changed in our knowledge in the window of transaction time asked about.
func (r *run) changes() (*Answer, error) {
	known := shown(r.known)
	frm, to := string(known.From), string(known.At)
	st := r.a.B.K.Store()
	ctx := store.Live(r.ctx)
	nf, _ := bitemporal.NormTime(frm)
	nt, _ := bitemporal.NormTime(to)
	most := 0
	if frm == "" {
		most = recentChanges
	}
	vs, all, err := r.wanted(ctx, st, nf, nt, most)
	if err != nil {
		return nil, err
	}
	if frm == "" {
		r.notes = append(r.notes, "No start was named, so this covers the most recent changes on record.")
	}
	if !all {
		r.notes = append(r.notes, "More changed in this window than one answer can read, so the oldest changes are "+
			"left out of it.")
	}
	r.rd.note(Read{"step": "versions learned", "tx_from": loose.NilIfBlank(frm),
		"tx_to": loose.NilIfBlank(to), "found": len(vs)})
	label := known.Label
	if r.known == nil {
		label = "recently"
	}
	if len(vs) == 0 {
		r.lines = append(r.lines, fmt.Sprintf("Nothing on record changed %s.", label))
		out, err := r.finish()
		if out != nil {
			out.Status = statusNone
		}
		return out, err
	}
	lab, err := newLabels(ctx, r.rd.x)
	if err != nil {
		return nil, err
	}
	r.lines = append(r.lines, changeHead(label, vs))
	if err := r.changeLines(ctx, lab, vs); err != nil {
		return nil, err
	}
	r.interp.Intent = "changes"
	return r.finish()
}

// recentChanges is how many changes an answer covers when the question names no start.
const recentChanges = 40

// changePage and maxChanges are how many versions one read of the log returns and one answer looks at.
var changePage, maxChanges = 2000, 20000

// learned reads the versions of facts about what the question names that began in [from, to), oldest first. It reads
// the log from its end, so the newest are there whatever the log holds: at most most of them (0 for all). It returns
// false when it stopped before the start of the window for having read too many.
func (r *run) learned(ctx context.Context, st *store.Store, from, to string, most int) ([]store.Row, bool, error) {
	w := []expr.Expr{expr.Eq("kind", "assertions"), r.named()}
	if from != "" {
		w = append(w, expr.Ge("tx_from", from))
	}
	if to != "" {
		w = append(w, expr.Lt("tx_from", to))
	}
	var out []store.Row
	var before expr.Expr
	all := false
	for read := 0; !all && read < maxChanges && (most == 0 || len(out) < most); read += changePage {
		page, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(append(w, before)...),
			Order: []expr.Order{expr.Desc("tx_from"), expr.Desc("vid")}, Limit: changePage})
		if err != nil {
			return nil, false, err
		}
		out = append(out, page...)
		if all = len(page) < changePage; !all {
			last := store.MarkOf(page[len(page)-1])
			before = expr.And(expr.Le("tx_from", last.TxFrom), expr.Or(expr.Lt("tx_from", last.TxFrom),
				expr.Lt("vid", last.VID)))
		}
	}
	if most > 0 && len(out) >= most {
		out, all = out[:most], true
	}
	slices.Reverse(out)
	return out, all, nil
}

// wanted is learned without the changes of facts that are on record and that the options rule out. Those are taken out
// before the newest are picked.
func (r *run) wanted(ctx context.Context, st *store.Store, from, to string, most int) ([]store.Row, bool, error) {
	if !r.req.narrows() {
		return r.learned(ctx, st, from, to, most)
	}
	vs, all, err := r.learned(ctx, st, from, to, 0)
	if err != nil {
		return nil, false, err
	}
	ids := map[string]bool{}
	for _, v := range vs {
		ids[store.Str(v, "id")] = true
	}
	facts, err := r.rd.x.FactsNamed(ctx, slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, false, err
	}
	for _, f := range facts {
		ids[f.ID] = r.req.keeps(f)
	}
	vs = slices.DeleteFunc(vs, func(v store.Row) bool { return !ids[store.Str(v, "id")] })
	if most > 0 && len(vs) >= most {
		vs, all = vs[len(vs)-most:], true
	}
	return vs, all, nil
}

// named selects the versions about the entities and properties the question names, nil when it names none. The database
// does it, so that a question about one name does not read the changes of all others.
func (r *run) named() expr.Expr {
	var about, props expr.Expr
	if len(r.u.Entities) > 0 {
		ids := make([]string, len(r.u.Entities))
		for i, e := range r.u.Entities {
			ids[i] = e.ID
		}
		about = expr.Or(expr.InField("data", "subject_id", ids...), expr.InField("data", "object_id", ids...))
	}
	if len(r.pids) > 0 {
		props = expr.InField("data", "property_id", slices.Sorted(maps.Keys(r.pids))...)
	}
	return expr.And(about, props)
}

// changeHead counts the new and the changed facts.
func changeHead(label string, vs []store.Row) string {
	newIDs, changedIDs, nNew := map[string]bool{}, map[string]bool{}, 0
	for _, v := range vs {
		if store.Str(v, "prev_vid") == "" && !loose.Present(v["prev_vid"]) {
			newIDs[store.Str(v, "id")] = true
			nNew++
		} else {
			changedIDs[store.Str(v, "id")] = true
		}
	}
	were, was := "s were", " was"
	a, b := were, were
	if nNew == 1 {
		a = was
	}
	if len(changedIDs) == 1 {
		b = was
	}
	return fmt.Sprintf("%s%s, **%d** new fact%s learned and **%d** existing one%s changed.", strings.ToUpper(label[:1]),
		label[1:], len(newIDs), a, len(changedIDs), b)
}

// isNew tells whether a version is the first of its fact.
func isNew(v store.Row) bool {
	return !loose.Present(v["prev_vid"])
}

// changeLines lists the latest version of each fact that changed, new facts first, most recent first.
func (r *run) changeLines(ctx context.Context, lab *labels, vs []store.Row) error {
	sorted := append([]store.Row{}, vs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return store.Str(sorted[i], "tx_from") < store.Str(sorted[j], "tx_from")
	})
	var order []string
	latest := map[string]store.Row{}
	for _, v := range sorted {
		id := store.Str(v, "id")
		if _, ok := latest[id]; !ok {
			order = append(order, id)
		}
		latest[id] = v
	}
	picks := make([]store.Row, 0, len(order))
	for _, id := range order {
		picks = append(picks, latest[id])
	}
	sort.SliceStable(picks, func(i, j int) bool {
		a, b := picks[i], picks[j]
		if isNew(a) != isNew(b) {
			return isNew(a)
		}
		return store.Str(a, "tx_from") > store.Str(b, "tx_from")
	})
	picks = picks[:min(maxCited, len(picks))]
	ids := make([]string, len(picks))
	for i, v := range picks {
		ids[i] = store.Str(v, "id")
	}
	got, err := r.rd.byIDs(ctx, ids, "")
	if err != nil {
		return err
	}
	facts := map[string]*Fact{}
	for i, f := range got {
		facts[f.ID] = &got[i]
	}
	for _, v := range picks {
		r.lines = append(r.lines, r.changeLine(lab, v, facts[store.Str(v, "id")]))
	}
	if len(latest) > len(picks) {
		k := len(latest) - len(picks)
		pl := "s"
		if k == 1 {
			pl = ""
		}
		r.notes = append(r.notes, fmt.Sprintf("%d more fact%s changed in this window. The Time screen compares two "+
			"points in full.", k, pl))
	}
	return nil
}

// changeLine is one change: what happened, when, and the fact as it stands.
func (r *run) changeLine(lab *labels, v store.Row, f *Fact) string {
	d := lab.fact(store.Map(v, "data"))
	what := "Learned"
	if !isNew(v) {
		what = map[string]string{"superseded": "Ended", "retracted": "Withdrawn", "rejected": "Rejected",
			"merged": "Merged"}[d.State]
		if what == "" {
			what = "Changed"
		}
	}
	on := nice(store.Str(v, "tx_from"))
	if f != nil {
		return fmt.Sprintf("- %s on %s: %s [%d]%s.", what, on, sentence(*f, false), r.cites.n(*f, "answer"),
			tailOf(textOf(v, "valid_from"), textOf(v, "valid_to")))
	}
	return fmt.Sprintf("- %s on %s: %s %s %s (no longer on record).", what, on, d.Subject, d.Property,
		loose.Show(d.Value))
}

// textOf reads a text of a row that may be missing.
func textOf(r store.Row, k string) loose.Text {
	return loose.Text(store.Str(r, k))
}

// pair is a (subject, property) pair of an answer.
type pair struct{ s, p string }

// timelineOf draws bars along valid time for the (subject, property) pairs of the answer, when they are about one
// subject and at most three properties.
func (r *run) timelineOf(facts []Fact) (*Timeline, error) {
	pairs, in, cited := pairsOf(facts)
	subjects := map[string]bool{}
	for _, p := range pairs {
		subjects[p.s] = true
	}
	if len(pairs) == 0 || len(subjects) > 1 || len(pairs) > 3 {
		return nil, nil
	}
	sid := pairs[0].s
	ctx := store.Live(r.ctx)
	lab, err := newLabels(ctx, r.rd.x)
	if err != nil {
		return nil, err
	}
	lanes, err := r.lanes(ctx, lab, sid)
	if err != nil {
		return nil, err
	}
	var out []TimelineLane
	total := 0
	for _, ln := range lanes {
		if ln.inverse || !in[pair{sid, ln.pid}] {
			continue
		}
		if bars := barsOf(ln, cited); len(bars) > 0 {
			total += len(bars)
			out = append(out, TimelineLane{Subject: loose.Text(lab.ent(sid)), Property: ln.label, Bars: bars})
		}
	}
	if len(out) == 0 || total < 2 {
		return nil, nil
	}
	return &Timeline{Lanes: out[:min(4, len(out))], At: loose.Text(r.vAt), Today: r.tday, KnownAt: loose.Text(r.tx)},
		nil
}

// pairsOf are the (subject, property) pairs of the facts in order, as a list and a set, and the facts' ids.
func pairsOf(facts []Fact) ([]pair, map[pair]bool, map[string]bool) {
	var pairs []pair
	in := map[pair]bool{}
	cited := map[string]bool{}
	for _, f := range facts {
		cited[f.ID] = true
		k := pair{f.SubjectID(), f.Property.ID}
		if k.s != "" && !in[k] {
			in[k] = true
			pairs = append(pairs, k)
		}
	}
	return pairs, in, cited
}

// barsOf are the dated bars of a lane in usable states, marked when cited.
func barsOf(ln *lane, cited map[string]bool) []TimelineBar {
	var bars []TimelineBar
	for _, b := range ln.bars {
		if usable[b.State] && (b.ValidFrom != "" || b.ValidTo != "") {
			bars = append(bars, TimelineBar{ID: b.ID, Value: index.Text(b.Value), ValidFrom: b.ValidFrom,
				ValidTo: b.ValidTo, Stance: b.AssertionStatus, State: b.State, Cited: cited[b.ID]})
		}
	}
	return bars
}

// laneBar is one version of a fact on a lane.
type laneBar struct {
	ID              string     `json:"id"`
	ValidFrom       loose.Text `json:"valid_from"`
	ValidTo         loose.Text `json:"valid_to"`
	TxFrom          string     `json:"tx_from"`
	Value           any        `json:"value"`
	State           string     `json:"state"`
	AssertionStatus string     `json:"assertion_status"`
}

// lane is one property of an entity along valid time.
type lane struct {
	pid     string
	label   string
	inverse bool
	bars    []laneBar
}

// lanes is the timeline of an entity as believed at tx: one lane per property, one bar per fact version.
func (r *run) lanes(ctx context.Context, lab *labels, sid string) ([]*lane, error) {
	st := r.a.B.K.Store()
	hist, err := st.VersionsOf(ctx, "entities", sid)
	if err != nil || len(hist) == 0 {
		return nil, err
	}
	vs, err := st.Range(ctx, store.Window{Kind: "assertions", Limit: 200000,
		Where: expr.Or(expr.InField("data", "subject_id", sid), expr.InField("data", "object_id", sid))})
	if err != nil {
		return nil, err
	}
	byKey := map[string]*lane{}
	var lanes []*lane
	for _, v := range vs {
		d := store.Map(v, "data")
		if !r.onLane(v, d, sid) {
			continue
		}
		inverse := loose.String(d["object_id"]) == sid && loose.String(d["subject_id"]) != sid
		k := loose.String(d["property_id"])
		if inverse {
			k += "~"
		}
		ln := byKey[k]
		if ln == nil {
			ln = &lane{pid: loose.String(d["property_id"]), label: lab.prop(loose.String(d["property_id"])),
				inverse: inverse}
			byKey[k] = ln
			lanes = append(lanes, ln)
		}
		ln.add(v, lab.fact(d))
	}
	for _, ln := range lanes {
		slices.SortStableFunc(ln.bars, func(a, b laneBar) int {
			return cmp.Or(cmp.Compare(bitemporal.Lo(string(a.ValidFrom)), bitemporal.Lo(string(b.ValidFrom))),
				cmp.Compare(a.TxFrom, b.TxFrom))
		})
	}
	sort.SliceStable(lanes, func(i, j int) bool {
		if lanes[i].inverse != lanes[j].inverse {
			return !lanes[i].inverse
		}
		return lanes[i].label < lanes[j].label
	})
	return lanes, nil
}

// onLane tells whether a fact version is about the entity, believed at tx and not merged away.
func (r *run) onLane(v store.Row, d map[string]any, sid string) bool {
	if loose.String(d["subject_id"]) != sid && loose.String(d["object_id"]) != sid ||
		loose.String(d["status"]) == "merged" {
		return false
	}
	txTo := store.Str(v, "tx_to")
	if r.tx == "" {
		return txTo == ""
	}
	return bitemporal.Contains(store.Str(v, "tx_from"), txTo, r.tx)
}

// add puts a version on the lane as a bar.
func (ln *lane) add(v store.Row, f namedFact) {
	value := f.Value
	if ln.inverse {
		value = loose.NilIfBlank(string(f.Subject))
	}
	ln.bars = append(ln.bars, laneBar{ID: store.Str(v, "id"), ValidFrom: textOf(v, "valid_from"),
		ValidTo: textOf(v, "valid_to"), TxFrom: store.Str(v, "tx_from"), Value: value, State: f.State,
		AssertionStatus: f.AssertionStatus})
}
