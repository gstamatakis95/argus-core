// The part of active.py that lives in the service (Active): it reads the verdicts given since the last look,
// records what the service believed about each just before it was given, refits, writes the new confidence on
// the unchecked agent facts the refit moved, and re-scores the fact items of the work queue. Nothing here blocks
// anything: facts are live from the start, a verdict only changes what is shown first and how sure the service
// says it is about the rest.

package review

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// learnerAuthor is the name the learner writes confidences under.
const learnerAuthor = "active-learning"

// minMove is the least change of confidence that is written, chunk is how many verdicts are taken in before the
// model is refitted when many arrive at once.
const (
	minMove = 0.02
	chunk   = 5
)

// Active keeps the learner of one scope in step with the review log.
type Active struct {
	mu     sync.Mutex
	sig    signature
	model  *Learner
	labels []Labelled
	known  map[string]bool
	pool   []FactRow
	groups map[string]*[2]int
	spot   map[string]bool
}

// active returns the learner of the domain's scope, making it on first use.
func (r *Review) active() *Active {
	r.learn.mu.Lock()
	defer r.learn.mu.Unlock()
	k := r.st.Scope().Key()
	if a, ok := r.learn.by[k]; ok {
		return a
	}
	a := &Active{model: Fit(nil, nil, nil), known: map[string]bool{},
		groups: map[string]*[2]int{}, spot: map[string]bool{}}
	r.learn.by[k] = a
	return a
}

// factRows is every agent fact as the learner reads it, with the raw rows and the fact tags.
type factRows struct {
	order []string
	rows  map[string]FactRow
	raw   map[string]store.Row
	tags  map[string]store.Row
	o     *registry.Ontology
}

// signature is what the learner has seen: seen changes whenever a verdict is given, stamp whenever the graph does.
type signature struct {
	seen  string
	stamp string
}

// signature reads the signature of the verdicts and the graph as they are now.
func (a *Active) signature(ctx context.Context, r *Review) (signature, error) {
	tags, err := r.tagRows(ctx, "fact")
	if err != nil {
		return signature{}, err
	}
	last := ""
	for _, t := range tags {
		last = max(last, store.Str(t, "at"))
	}
	stamp, err := r.graph.Stamp(ctx)
	return signature{seen: fmt.Sprintf("%d|%s", len(tags), last), stamp: stamp}, err
}

// readRows reads the agent facts with the class of their subject and whether they clash.
func (a *Active) readRows(ctx context.Context, r *Review) (*factRows, error) {
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	all, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	clash := clashing(ctx, liveRows, v.o)
	out := &factRows{rows: map[string]FactRow{}, raw: map[string]store.Row{}, o: v.o}
	for _, f := range all {
		if store.Str(f, "origin") != "agent" {
			continue
		}
		id := store.Str(f, "id")
		cls := ""
		if s := v.Resolve(store.Str(f, "subject_id")); s != nil {
			cls = store.Str(s, "class_id")
		}
		out.order = append(out.order, id)
		out.raw[id] = f
		out.rows[id] = FactRow{ID: id, Features: store.Map(f, "features"), PropertyID: store.Str(f, "property_id"),
			AssertionStatus: store.Str(f, "assertion_status"), ClassID: cls, Clash: clash[id]}
	}
	out.tags, err = r.tagRows(ctx, "fact")
	return out, err
}

// unchecked tells whether nobody has decided about a fact yet.
func (fr *factRows) unchecked(id string) bool {
	a := fr.raw[id]
	t, ok := fr.tags[id]
	return live(a) && !store.Bool(a, "locked") && (!ok || store.Str(t, "tag") == "UNREVIEWED")
}

// all is every agent fact row, in order.
func (fr *factRows) all() []FactRow {
	out := make([]FactRow, 0, len(fr.order))
	for _, id := range fr.order {
		out = append(out, fr.rows[id])
	}
	return out
}

// Sync takes in the verdicts given since the last call: it records what the service believed about each just
// before, refits and rewrites the confidence of the unchecked agent facts the refit moved. It is cheap when
// nothing happened and never runs while the call looks at the past. It returns what changed, nil for nothing. The
// verdicts it remembers as seen are those from before it read them, so one that lands meanwhile is taken in next time.
func (a *Active) Sync(ctx context.Context, r *Review, force bool) (map[string]any, error) {
	if store.ViewOf(ctx) != nil || r.graph == nil {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sig, err := a.signature(ctx, r)
	if err != nil || (sig == a.sig && !force) {
		return nil, err
	}
	fr, err := a.readRows(ctx, r)
	if err != nil {
		return nil, err
	}
	fresh, err := a.takeIn(ctx, r, fr)
	if err != nil {
		return nil, err
	}
	delta, wrote, err := a.rescore(ctx, r, fr, fresh)
	if err != nil {
		return nil, err
	}
	if wrote {
		if sig.stamp, err = r.graph.Stamp(ctx); err != nil {
			return nil, err
		}
	}
	a.sig = sig
	return delta, nil
}

// takeIn records the fresh verdicts, chunk by chunk, with what the model believed just before each, and refits.
func (a *Active) takeIn(ctx context.Context, r *Review, fr *factRows) ([]string, error) {
	edited, err := r.graph.Corrected(ctx)
	if err != nil {
		return nil, err
	}
	audits, err := r.rows(ctx, Items, expr.Eq("kind", "audit"))
	if err != nil {
		return nil, err
	}
	audited := map[string]bool{}
	for _, it := range audits {
		audited[store.Str(it, "target_id")] = true
	}
	var fresh []string
	err = r.st.Exclusive(ctx, "learn", func(ctx context.Context) error {
		fresh, err = a.learn(ctx, r, fr, edited, audited)
		return err
	})
	return fresh, err
}

// learn is the part of takeIn that one process does at a time, so that each verdict is recorded once.
func (a *Active) learn(ctx context.Context, r *Review, fr *factRows, edited, audited map[string]bool) ([]string,
	error) {
	evs, err := r.st.Rows(ctx, learnEvents, store.Query{})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, e := range evs {
		seen[store.Str(e, "fact_id")] = true
	}
	verdict, fresh, known := a.verdicts(fr, seen)
	all := fr.all()
	for k := 0; k < len(fresh); k += chunk {
		part := fresh[k:min(k+chunk, len(fresh))]
		model := Fit(known, all, SpotSample(fr.order, labelledSet(known)))
		rows := make([]FactRow, len(part))
		for j, id := range part {
			rows[j] = fr.rows[id]
		}
		p, _, _ := model.Predict(rows)
		if err := a.record(ctx, r, fr, part, p, verdict, edited, audited, len(known)); err != nil {
			return nil, err
		}
		for _, id := range part {
			known = append(known, Labelled{Row: fr.rows[id], Kept: verdict[id]})
		}
	}
	a.spot = SpotSample(fr.order, labelledSet(known))
	a.model = Fit(known, all, a.spot)
	a.labels, a.known = known, labelledSet(known)
	return fresh, nil
}

// verdicts reads the verdicts on agent facts: the ones taken in before (known) and the fresh ones, oldest first.
func (a *Active) verdicts(fr *factRows, seen map[string]bool) (map[string]bool, []string, []Labelled) {
	verdict := map[string]bool{}
	var ids []string
	for id, t := range fr.tags {
		tag := store.Str(t, "tag")
		if _, ok := fr.rows[id]; ok && (tag == "ACCEPTED" || tag == "REJECTED") {
			verdict[id] = tag == "ACCEPTED"
			ids = append(ids, id)
		}
	}
	at := func(id string) string { return store.Str(fr.tags[id], "at") }
	sort.Slice(ids, func(i, j int) bool {
		if at(ids[i]) != at(ids[j]) {
			return at(ids[i]) < at(ids[j])
		}
		return ids[i] < ids[j]
	})
	var fresh []string
	var known []Labelled
	for _, id := range ids {
		if seen[id] {
			known = append(known, Labelled{Row: fr.rows[id], Kept: verdict[id]})
		} else {
			fresh = append(fresh, id)
		}
	}
	return verdict, fresh, known
}

// labelledSet is the set of ids with a verdict.
func labelledSet(ls []Labelled) map[string]bool {
	out := make(map[string]bool, len(ls))
	for _, l := range ls {
		out[l.Row.ID] = true
	}
	return out
}

// record writes one learn event per fresh verdict.
func (a *Active) record(ctx context.Context, r *Review, fr *factRows, part []string, p []float64,
	verdict, edited, audited map[string]bool, before int) error {
	rows := make([]store.Row, len(part))
	for j, id := range part {
		v := "rejected"
		switch {
		case verdict[id]:
			v = "accepted"
		case edited[id]:
			v = "edited"
		}
		t := fr.tags[id]
		rows[j] = store.Row{"fact_id": id, "label": verdict[id], "verdict": v, "p0": priorOf(fr.rows[id].Features),
			"p": p[j], "n_before": before, "property_id": fr.rows[id].PropertyID, "reviewer": t["by"],
			"audit": audited[id], "decided_at": t["at"]}
	}
	return r.st.InsertMany(ctx, learnEvents, rows)
}

// rescore rewrites the confidence the refit moved on the unchecked facts and keeps the snapshot and last delta. It
// also tells whether it wrote to the graph.
func (a *Active) rescore(ctx context.Context, r *Review, fr *factRows, fresh []string) (map[string]any, bool, error) {
	a.pool = a.pool[:0]
	for _, id := range fr.order {
		if fr.unchecked(id) {
			a.pool = append(a.pool, fr.rows[id])
		}
	}
	a.groups = map[string]*[2]int{}
	for _, l := range a.labels {
		for _, g := range groupsOf(l.Row) {
			if a.groups[g] == nil {
				a.groups[g] = &[2]int{}
			}
			if l.Kept {
				a.groups[g][0]++
			} else {
				a.groups[g][1]++
			}
		}
	}
	p, _, _ := a.model.Predict(a.pool)
	moved, err := a.undecided(ctx, r, a.moved(fr, p))
	if err != nil {
		return nil, false, err
	}
	if moved, err = a.write(ctx, r, moved); err != nil {
		return nil, false, err
	}
	if len(fresh) == 0 && len(moved) == 0 {
		return nil, false, nil
	}
	delta, err := a.keepDelta(ctx, r, fresh, moved, p)
	return delta, len(moved) > 0, err
}

// undecided leaves out the moves of facts that a person decided or locked since the facts were read.
func (a *Active) undecided(ctx context.Context, r *Review, moved []move) ([]move, error) {
	if len(moved) == 0 {
		return nil, nil
	}
	facts, err := r.graph.Facts(ctx)
	if err != nil {
		return nil, err
	}
	now := &factRows{raw: make(map[string]store.Row, len(facts))}
	for _, f := range facts {
		now.raw[store.Str(f, "id")] = f
	}
	if now.tags, err = r.tagRows(ctx, "fact"); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(moved, func(m move) bool { return !now.unchecked(m.id) }), nil
}

// move is one confidence the refit changed.
type move struct {
	id       string
	from     any
	to       float64
	fromSet  bool
	fromRead float64
}

// moved lists the unchecked facts whose confidence moves by at least minMove (or had none).
func (a *Active) moved(fr *factRows, p []float64) []move {
	var out []move
	for i, row := range a.pool {
		old := fr.raw[row.ID]["confidence"]
		nv := basic.Round(p[i], 4)
		of := store.Float(fr.raw[row.ID], "confidence")
		if old == nil || math.Abs(nv-of) >= minMove {
			out = append(out, move{id: row.ID, from: old, to: nv, fromSet: old != nil, fromRead: of})
		}
	}
	return out
}

// write writes the moved confidences through the knowledge domain, under the learner's name. It returns the moves that
// were really made, read back from the facts, since the knowledge domain leaves a fact alone that a person decided
// just now.
func (a *Active) write(ctx context.Context, r *Review, moved []move) ([]move, error) {
	if len(moved) == 0 {
		return nil, nil
	}
	conf := map[string]float64{}
	ids := make([]string, 0, len(moved))
	for _, m := range moved {
		conf[m.id] = m.to
		ids = append(ids, m.id)
	}
	if err := r.graph.Rescore(ctx, conf, ids, learnerAuthor, "confidence re-scored from review verdicts"); err != nil {
		return nil, err
	}
	facts, err := r.graph.Facts(ctx)
	if err != nil {
		return nil, err
	}
	written := make(map[string]bool, len(moved))
	for _, f := range facts {
		id := store.Str(f, "id")
		to, ok := conf[id]
		written[id] = ok && f["confidence"] != nil && store.Float(f, "confidence") == to
	}
	return slices.DeleteFunc(moved, func(m move) bool { return !written[m.id] }), nil
}

// furthest lists the eight confidences that a refit moved the most.
func furthest(moved []move) []any {
	top := slices.Clone(moved)
	shift := func(m move) float64 {
		if !m.fromSet || m.fromRead == 0 {
			return 0
		}
		return math.Abs(m.to - m.fromRead)
	}
	sort.SliceStable(top, func(i, j int) bool { return shift(top[i]) > shift(top[j]) })
	out := []any{}
	for _, m := range top[:min(8, len(top))] {
		out = append(out, map[string]any{"id": m.id, "from": m.from, "to": m.to})
	}
	return out
}

// keepDelta stores the snapshot of the refit and, after fresh verdicts, what the last one changed.
func (a *Active) keepDelta(ctx context.Context, r *Review, fresh []string, moved []move, p []float64) (
	map[string]any, error) {
	down, up := 0, 0
	for _, m := range moved {
		if m.fromSet && m.to < m.fromRead {
			down++
		}
		if m.fromSet && m.to > m.fromRead {
			up++
		}
	}
	var because any
	if len(fresh) > 0 {
		because = fresh[len(fresh)-1]
	}
	now := store.NowOf(ctx)
	delta := map[string]any{"at": now, "verdicts": len(fresh), "labels": len(a.labels), "moved": len(moved),
		"down": down, "up": up, "because": because, "top": furthest(moved)}
	wrong := 0.0
	for _, x := range p {
		wrong += 1 - x
	}
	snaps, err := a.get(ctx, r, "snapshots")
	if err != nil {
		return nil, err
	}
	list, _ := snaps.([]any)
	list = append(list, map[string]any{"n": len(a.labels), "at": now, "pool": len(a.pool),
		"wrong_left": basic.Round(wrong, 2), "moved": len(moved)})
	if err := a.set(ctx, r, "snapshots", list[max(0, len(list)-400):]); err != nil {
		return nil, err
	}
	if len(fresh) > 0 {
		if err := a.set(ctx, r, "last", delta); err != nil {
			return nil, err
		}
	}
	return delta, nil
}

// get reads a value of the learner's state, nil when there is none.
func (a *Active) get(ctx context.Context, r *Review, key string) (any, error) {
	row, err := r.st.Get(ctx, learnState, key)
	if err != nil || row == nil {
		return nil, err
	}
	return row["value"], nil
}

// set writes a value of the learner's state.
func (a *Active) set(ctx context.Context, r *Review, key string, value any) error {
	return r.upsert(ctx, learnState, key, store.Row{"value": value})
}

// group returns the kept and wrong counts of a group.
func (a *Active) group(g string) (int, int) {
	if c := a.groups[g]; c != nil {
		return c[0], c[1]
	}
	return 0, 0
}

// Rerank re-scores the fact items of the work queue in place by the learner, and raises properties people keep
// rejecting. It returns how many verdicts the learner has and what the last one changed.
func (a *Active) Rerank(ctx context.Context, r *Review, items []*QueueItem, o *registry.Ontology) (
	map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var facts []*QueueItem
	var rows []FactRow
	for _, it := range items {
		if it.Kind == "fact" {
			facts = append(facts, it)
			rows = append(rows, FactRow{ID: it.ID, Features: store.Map(it.fact, "features"),
				PropertyID: store.Str(it.fact, "property_id"), AssertionStatus: store.Str(it.fact, "assertion_status"),
				ClassID: it.classID, Clash: it.clash, Impact: it.Parts["impact"], Risk: it.Parts["risk"]})
		}
	}
	order, err := ChosenOrder(ctx)
	if err != nil {
		return nil, err
	}
	scored := map[string]Scored{}
	for _, s := range order.Order(a.model, rows, 40) {
		scored[s.ID] = s
	}
	labels := map[string]string{}
	for _, p := range o.PropertyList() {
		labels[p.ID] = p.Label
	}
	for i, it := range facts {
		a.rescoreItem(it, rows[i], scored[it.ID], labels)
	}
	for _, it := range items {
		if it.Kind == "property" {
			a.raiseProperty(it)
		}
	}
	last, err := a.get(ctx, r, "last")
	return map[string]any{"labels": len(a.labels), "last": last}, err
}

// rescoreItem puts the learner's score, parts and reasons on a fact item.
func (a *Active) rescoreItem(it *QueueItem, row FactRow, sc Scored, labels map[string]string) {
	var keep []string
	for _, why := range it.Reasons {
		if !strings.HasPrefix(why, "low confidence") && why != "not reviewed yet" {
			keep = append(keep, why)
		}
	}
	it.Score = sc.Score
	it.Parts = map[string]float64{"uncertainty": sc.Parts["wrong"]}
	maps.Copy(it.Parts, sc.Parts)
	it.Spot = sc.Spot
	it.Learn = map[string]float64{"p": basic.Round(sc.P, 3), "p0": basic.Round(priorOf(row.Features), 3),
		"teaches": float64(sc.Teaches), "sd": basic.Round(sc.SD, 2)}
	it.Reasons = append(a.why(row, sc, labels), keep...)
	if len(it.Reasons) == 0 {
		it.Reasons = []string{"not reviewed yet"}
	}
}

// why says why the learner put a fact where it is.
func (a *Active) why(row FactRow, sc Scored, labels map[string]string) []string {
	var why []string
	prop := row.PropertyID
	pl, ok := labels[prop]
	if !ok {
		pl = "this property"
	}
	pred := ""
	if loose.Present(row.Features["predicate"]) {
		pred = predicateText(row.Features["predicate"])
	}
	for _, g := range [][2]string{{"pred:" + prop + "|" + pred, "with this wording"}, {"prop:" + prop, "of " + pl}} {
		kept, wrong := a.group(g[0])
		if wrong >= 2 && wrong > kept {
			why = append(why, fmt.Sprintf("people rejected %d of %d checked facts %s", wrong, kept+wrong, g[1]))
			break
		}
	}
	p0 := priorOf(row.Features)
	if p0-sc.P >= 0.1 {
		why = append(why, fmt.Sprintf("confidence lowered from %.2f to %.2f by reviews", p0, sc.P))
	} else if sc.P < 0.75 {
		why = append(why, fmt.Sprintf("low confidence (%.2f)", sc.P))
	}
	if sc.Teaches >= 3 {
		why = append(why, fmt.Sprintf("your answer re-scores about %d similar facts", sc.Teaches))
	}
	return why
}

// raiseProperty raises the risk of a property people keep rejecting facts of.
func (a *Active) raiseProperty(it *QueueItem) {
	kept, wrong := a.group("prop:" + it.ID)
	if wrong < 3 || wrong < 2*kept {
		return
	}
	it.Parts["risk"] = basic.Round(math.Min(1, it.Parts["risk"]+0.6), 2)
	it.Score = classicScore(it.Parts)
	it.Reasons = append([]string{fmt.Sprintf("people rejected %d of %d checked facts that use it", wrong,
		kept+wrong)}, it.Reasons...)
}
