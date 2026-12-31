// The work queue (team.work_queue): everything nobody has reviewed yet, most worth a person's minute first.
//
// score = 100 x (0.45 x uncertainty + 0.25 x impact + 0.30 x risk). Uncertainty is one minus the agents'
// confidence, impact is how much hangs on the item, on a log scale, risk adds up known trouble. With the active
// order (the default) facts are then re-scored by the learner. The classic order keeps the fixed formula.

package review

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// QueueItem is one item of the work queue.
type QueueItem struct {
	Kind     string
	ID       string
	Score    int
	Reasons  []string
	Assignee string
	Owner    string
	Parts    map[string]float64
	Spot     bool
	Learn    map[string]float64
	Detail   QueueDetail
	fact     store.Row
	classID  string
	clash    bool
	aged     bool // nothing confirmed it for longer than its value stays good
	again    bool // somebody looked at it before, and it is past its time
}

// QueueDetail is what a queue item is about. The field of its kind is set, classes and properties are elements.
type QueueDetail struct {
	Fact    *knowledge.Cited `json:"fact,omitempty"`
	Entity  *QueueEntity     `json:"entity,omitempty"`
	Element *QueueElement    `json:"element,omitempty"`
}

// QueueEntity is an entity in the queue, with how many facts it has.
type QueueEntity struct {
	knowledge.EntityView
	Facts   int      `json:"facts"`
	Aliases []string `json:"aliases"`
	List    string   `json:"list,omitempty"`    // the class whose fixed list it is not on
	Nearest []Near   `json:"nearest,omitempty"` // what is on that list and is called most like it
}

// Near is an entity on a fixed list and how alike a name is to its own, from 0 to 1.
type Near struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Alike float64 `json:"alike"`
}

// QueueElement is a class or a property in the queue, with how many entities or facts use it. The hint of a property
// says which classes it connects.
type QueueElement struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Definition string `json:"definition"`
	Uses       int    `json:"uses"`
	Hint       string `json:"hint"`
}

// QueueResult is a page of the queue with its total, counts per kind, the order used and what the learner knows.
type QueueResult struct {
	Total     int
	Items     []*QueueItem
	Facets    map[string]int
	Order     string
	Learned   map[string]any
	WrongLeft float64
	Aged      int // how many facts are past their time
}

// Aged is the kind that asks a queue for the facts past their time, whether somebody reviewed them before or not.
const Aged = "aged"

// QueueQuery says which part of the queue to read: scope all, mine or unassigned, order active or classic.
type QueueQuery struct {
	Actor  string
	Scope  string
	Kind   string
	Offset int
	Limit  int
	Order  string
}

// queueBuild is the state of one queue read.
type queueBuild struct {
	q        QueueQuery
	v        *view
	own      map[string]string
	assigned map[string]string
	items    []*QueueItem
}

// add scores an item and keeps it when it falls in the asked scope.
func (b *queueBuild) add(it *QueueItem, cls string, u, impact, risk float64) {
	who, owner := b.assigned[it.ID], b.own[cls]
	me := strings.TrimSpace(b.q.Actor)
	if b.q.Scope == "mine" && (me == "" || !textutil.SameName(me, who) && !textutil.SameName(me, owner)) {
		return
	}
	if b.q.Scope == "unassigned" && who != "" {
		return
	}
	it.Assignee, it.Owner = who, owner
	it.Parts = map[string]float64{"uncertainty": basic.Round(u, 2), "impact": basic.Round(impact, 2),
		"risk": basic.Round(math.Min(1, risk), 2)}
	it.Score = classicScore(it.Parts)
	b.items = append(b.items, it)
}

// classicScore is the fixed formula over the parts.
func classicScore(p map[string]float64) int {
	return int(math.RoundToEven(100 * (0.45*p["uncertainty"] + 0.25*p["impact"] + 0.30*p["risk"])))
}

// queueData is what the queue counts over the live graph.
type queueData struct {
	live    []store.Row
	degree  map[string]int
	confOf  map[string][]float64
	top     float64
	nev     map[string]int
	clash   map[string]bool
	open    map[string]map[string]bool
	dup     map[string]*knowledge.EntityView
	opConf  map[string]float64
	inst    map[string]int
	nfacts  map[string]int
	biggest float64
	aged    map[string][2]int // the facts that nothing confirmed for too long
}

// WorkQueue reads a page of the work queue.
func (r *Review) WorkQueue(ctx context.Context, q QueueQuery) (*QueueResult, error) {
	if q.Limit <= 0 {
		q.Limit = 25
	}
	ctx = r.bound(ctx)
	if err := r.reopen(ctx, Items); err != nil {
		return nil, err
	}
	var act *Active
	if q.Order != "classic" && store.ViewOf(ctx) == nil && r.graph != nil {
		act = r.active()
		if _, err := act.Sync(ctx, r, false); err != nil {
			return nil, err
		}
	}
	b, d, err := r.queueStart(ctx, q)
	if err != nil {
		return nil, err
	}
	b.addFacts(d)
	b.addEntities(d)
	b.addElements(d)
	res := &QueueResult{Order: "classic", Facets: map[string]int{}}
	if act != nil {
		if res.Learned, err = act.Rerank(ctx, r, b.items, b.v.o); err != nil {
			return nil, err
		}
		res.Order = "active"
	}
	return r.queuePage(ctx, b, res)
}

// queueStart reads what the queue is built from.
func (r *Review) queueStart(ctx context.Context, q QueueQuery) (*queueBuild, *queueData, error) {
	v, err := r.look(ctx)
	if err != nil {
		return nil, nil, err
	}
	b := &queueBuild{q: q, v: v, assigned: map[string]string{}}
	if b.own, err = r.OwnerMap(ctx, v.o); err != nil {
		return nil, nil, err
	}
	as, err := r.OpenAssignments(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range slices.Backward(as) {
		b.assigned[store.Str(a, "target_id")] = store.Str(a, "assignee")
	}
	d, err := r.queueCounts(ctx, v)
	return b, d, err
}

// queueCounts counts degrees, evidence, conflicts, open items and duplicates.
func (r *Review) queueCounts(ctx context.Context, v *view) (*queueData, error) {
	_, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	d := &queueData{live: liveRows, degree: map[string]int{}, confOf: map[string][]float64{}, nev: map[string]int{},
		open: map[string]map[string]bool{}, dup: map[string]*knowledge.EntityView{}, opConf: map[string]float64{},
		inst: map[string]int{}, nfacts: map[string]int{}}
	maxDeg := 0
	for _, a := range liveRows {
		s := store.Str(a, "subject_id")
		d.degree[s]++
		d.confOf[s] = append(d.confOf[s], confOf(a))
		if o := store.Str(a, "object_id"); o != "" {
			d.degree[o]++
		}
		d.nfacts[store.Str(a, "property_id")]++
	}
	for _, n := range d.degree {
		maxDeg = max(maxDeg, n)
	}
	d.top = math.Log1p(float64(max(maxDeg, 1)))
	if r.graph != nil {
		if d.nev, err = r.graph.EvidenceCounts(ctx); err != nil {
			return nil, err
		}
	}
	d.clash = clashing(ctx, liveRows, v.o)
	if d.aged, err = r.aged(ctx, v, liveRows); err != nil {
		return nil, err
	}
	if err := r.queueItems(ctx, v, d); err != nil {
		return nil, err
	}
	big := 1
	for _, id := range v.order {
		if e := v.Entities[id]; store.Str(e, "status") == "active" {
			d.inst[store.Str(e, "class_id")]++
		}
	}
	for _, n := range d.inst {
		big = max(big, n)
	}
	for _, n := range d.nfacts {
		big = max(big, n)
	}
	d.biggest = math.Log1p(float64(big))
	return d, nil
}

// queueItems reads the open review items, the duplicate pairs and the agents' confidence in schema elements.
func (r *Review) queueItems(ctx context.Context, v *view, d *queueData) error {
	its, err := r.rows(ctx, Items, InState(StateOpen))
	if err != nil {
		return err
	}
	for _, it := range its {
		id := store.Str(it, "target_id")
		if d.open[id] == nil {
			d.open[id] = map[string]bool{}
		}
		d.open[id][store.Str(it, "kind")] = true
	}
	pairs, err := r.dupPairs(ctx, v, 200)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		a, b := p.A.ID, p.B.ID
		if _, ok := d.dup[a]; !ok {
			d.dup[a] = p.B
		}
		if _, ok := d.dup[b]; !ok {
			d.dup[b] = p.A
		}
	}
	if r.schema != nil {
		if d.opConf, err = r.schema.OpConfidence(ctx); err != nil {
			return err
		}
	}
	return nil
}

// confOf is a fact's confidence, one half when it has none.
func confOf(a store.Row) float64 {
	if a["confidence"] == nil {
		return 0.5
	}
	return store.Float(a, "confidence")
}

// addFacts adds the live facts that nobody reviewed or that are past their time. One that is held only because an
// entity of it waits is settled with that entity.
func (b *queueBuild) addFacts(d *queueData) {
	for _, a := range d.live {
		id := store.Str(a, "id")
		old, again := d.aged[id]
		again = again && b.v.ReviewTag(a) != "UNREVIEWED"
		if b.v.ReviewTag(a) != "UNREVIEWED" && !again || b.v.waits(a) {
			continue
		}
		s := b.v.Resolve(store.Str(a, "subject_id"))
		conf := confOf(a)
		deg := d.degree[store.Str(a, "subject_id")]
		risk, why := factRisk(a, d, conf)
		doubt := 1 - conf
		if old[0] > 0 {
			risk, doubt = risk+0.4, max(doubt, 1-float64(old[1])/float64(old[0]))
			why = slices.Insert(why, 0, fmt.Sprintf("not confirmed for %d days, stays good for %d",
				old[0], old[1]))
		}
		if s != nil && deg >= 6 {
			why = append(why, fmt.Sprintf("%s carries %d facts", store.Str(s, "name"), deg))
		}
		if len(why) == 0 {
			why = []string{"not reviewed yet"}
		}
		cls := ""
		if s != nil {
			cls = store.Str(s, "class_id")
		}
		impact := 0.0
		if d.top != 0 {
			impact = math.Log1p(float64(deg)) / d.top
		}
		b.add(&QueueItem{Kind: "fact", ID: id, Reasons: why, fact: a, classID: cls, clash: d.clash[id],
			aged: old[0] > 0, again: again}, cls, doubt, impact, risk)
	}
}

// factRisk adds up the known trouble of a fact.
func factRisk(a store.Row, d *queueData, conf float64) (float64, []string) {
	id := store.Str(a, "id")
	risk, why := 0.0, []string{}
	if conf < 0.75 {
		why = append(why, fmt.Sprintf("low confidence (%.2f)", conf))
	}
	if d.clash[id] {
		risk += 0.7
		why = append(why, "conflicts with another fact")
	}
	if knowledge.InDoubt(a) {
		risk += 0.5
		why = append(why, "its source never names the subject")
	} else if basic.Present(store.Map(a, "features")["violations"]) {
		risk += 0.5
		why = append(why, "does not fit the ontology")
	}
	if d.open[id]["audit"] {
		risk += 0.2
		why = append(why, "picked for a spot check")
	}
	if d.nev[id] <= 1 && store.Str(a, "origin") == "agent" {
		risk += 0.15
		why = append(why, "only one source says it")
	}
	if store.Str(a, "status") == "pending" {
		risk += 0.3
		why = append(why, "held back by the agents")
	}
	return risk, why
}

// waits tells whether a fact is held only because an entity of it is not on the fixed list of its class.
func (v *view) waits(a store.Row) bool {
	return store.Str(a, "status") == "pending" &&
		heldByList(a) &&
		(v.waitsFor(v.Entities[store.Str(a, "subject_id")]) != nil ||
			v.waitsFor(v.Entities[store.Str(a, "object_id")]) != nil)
}

// waitsFor is the class with the fixed list that an entity waits to be put on, nil when it does not wait.
func (v *view) waitsFor(e store.Row) *registry.ClassDef {
	if store.Str(e, "status") != knowledge.Waiting {
		return nil
	}
	class := store.Str(e, "class_id")
	return v.o.Classes[cmp.Or(knowledge.FixedList(knowledge.OntologyView{O: v.o}, class), class)]
}

// heldByList tells whether a fact waits only because an entity of it is not on its fixed list.
func heldByList(a store.Row) bool {
	return knowledge.OnlyUnlisted(store.List(store.Map(a, "features"), "violations"))
}

// nearest are the few entities on a fixed list whose names are most like that of one that waits for it.
func (v *view) nearest(e store.Row) []Near {
	list := v.waitsFor(e)
	if list == nil {
		return nil
	}
	name, out := store.Str(e, "name"), []Near{}
	for _, m := range v.active(func(m store.Row) bool { return v.o.IsA(store.Str(m, "class_id"), list.ID) }) {
		best := knowledge.Alike(name, store.Str(m, "name"))
		for _, n := range store.Strings(m, "aliases") {
			best = max(best, knowledge.Alike(name, n))
		}
		if best >= alikeEnough {
			out = append(out, Near{ID: store.Str(m, "id"), Name: store.Str(m, "name"), Alike: basic.Round(best, 2)})
		}
	}
	slices.SortStableFunc(out, func(a, b Near) int { return cmp.Compare(b.Alike, a.Alike) })
	return out[:min(len(out), fewNear)]
}

const (
	alikeEnough = 0.6 // from here on, two names are close enough to offer one for the other
	fewNear     = 3   // how many entities of a list are offered
)

// addEntities adds the unreviewed entities that count or wait.
func (b *queueBuild) addEntities(d *queueData) {
	for _, id := range b.v.order {
		e := b.v.Entities[id]
		if !knowledge.IsPresent(e) || b.v.ReviewTag(e) != "UNREVIEWED" {
			continue
		}
		cs := d.confOf[id]
		if len(cs) == 0 {
			cs = []float64{0.6}
		}
		deg := d.degree[id]
		risk, why := 0.0, []string{}
		if p, ok := d.dup[id]; ok {
			risk += 0.7
			why = append(why, fmt.Sprintf("may be the same as %s", p.Name))
		}
		if d.open[id]["retype"] {
			risk += 0.5
			why = append(why, "seen under two classes")
		}
		if deg >= 6 {
			why = append(why, fmt.Sprintf("carries %d facts", deg))
		}
		mean := 0.0
		for _, c := range cs {
			mean += c
		}
		mean /= float64(len(cs))
		if mean < 0.75 {
			why = append(why, fmt.Sprintf("its facts average %.2f confidence", mean))
		}
		if len(why) == 0 {
			why = []string{"not reviewed yet"}
		}
		shown := &QueueEntity{EntityView: *b.v.Entity(e), Facts: deg,
			Aliases: append([]string{}, store.Strings(e, "aliases")...)}
		if list := b.v.waitsFor(e); list != nil {
			risk += 0.7
			shown.List, why = list.Label, slices.Insert(why, 0, "not on the fixed list of "+list.Label)
		}
		impact := 0.0
		if d.top != 0 {
			impact = math.Log1p(float64(deg)) / d.top
		}
		b.add(&QueueItem{Kind: "entity", ID: id, Reasons: why, Detail: QueueDetail{Entity: shown}},
			store.Str(e, "class_id"), 1-mean, impact, risk)
	}
}

// addElements adds the unreviewed active classes and properties.
func (b *queueBuild) addElements(d *queueData) {
	o := b.v.o
	for _, c := range o.ActiveClasses() {
		b.addElement(d, "class", c.ID, c.ID, c.Label, c.Definition, c.Origin, d.inst[c.ID], "")
	}
	for _, p := range o.ActiveProperties("") {
		hint := ""
		if dc, ok := o.Classes[p.Domain]; ok {
			hint = dc.Label
		}
		rng := p.Range
		if rc, ok := o.Classes[p.Range]; ok {
			rng = rc.Label
		}
		b.addElement(d, "property", p.ID, p.Domain, p.Label, p.Definition, p.Origin, d.nfacts[p.ID],
			hint+" to "+rng)
	}
}

// addElement adds one class or property unless someone reviewed it.
func (b *queueBuild) addElement(d *queueData, kind, id, cls, label, def, origin string, n int, hint string) {
	tag := b.v.Tags[id]
	if tag == "" {
		tag = "UNREVIEWED"
		if origin == "human" || origin == "seed" {
			tag = "REVIEWED"
		}
	}
	if tag != "UNREVIEWED" {
		return
	}
	conf, ok := d.opConf[id]
	if !ok {
		conf = 0.6
	}
	risk, why := 0.0, []string{}
	if def == "" {
		risk += 0.3
		why = append(why, "has no definition")
	}
	what := "facts"
	if kind == "class" {
		what = "entities"
	}
	if n == 0 {
		risk += 0.3
		why = append(why, "nothing uses it yet")
	} else {
		why = append(why, fmt.Sprintf("%d %s depend on it", n, what))
	}
	if conf < 0.75 {
		why = append(why, fmt.Sprintf("proposed with low confidence (%.2f)", conf))
	}
	impact := 0.0
	if d.biggest != 0 {
		impact = math.Log1p(float64(n)) / d.biggest
	}
	b.add(&QueueItem{Kind: kind, ID: id, Reasons: why, Detail: QueueDetail{Element: &QueueElement{ID: id,
		Label: label, Definition: def, Uses: n, Hint: hint}}}, cls, 1-conf, impact, risk)
}

// queuePage filters, orders and cuts the page, and attaches each fact with its evidence.
func (r *Review) queuePage(ctx context.Context, b *queueBuild, res *QueueResult) (*QueueResult, error) {
	items := b.items[:0:0]
	for _, it := range b.items {
		res.Facets[it.Kind]++
		if it.aged {
			res.Aged++
		}
		if b.q.Kind == "" || it.Kind == b.q.Kind || b.q.Kind == Aged && it.aged {
			items = append(items, it)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].ID < items[j].ID
	})
	res.Total = len(items)
	lo := min(max(b.q.Offset, 0), len(items))
	res.Items = items[lo:min(lo+b.q.Limit, len(items))]
	if err := r.fillIn(ctx, b, res.Items); err != nil {
		return nil, err
	}
	for _, it := range items {
		if it.Kind == "fact" {
			res.WrongLeft += 1 - confOf(it.fact)
		}
	}
	return res, nil
}

// fillIn adds what only the items of a page show: the quotes of a fact, and what an entity that waits may be a name of.
func (r *Review) fillIn(ctx context.Context, b *queueBuild, page []*QueueItem) error {
	var ids []string
	for _, it := range page {
		if it.Kind == "fact" {
			ids = append(ids, it.ID)
		}
	}
	ev := map[string][]knowledge.EvidenceView{}
	if r.graph != nil && len(ids) > 0 {
		var err error
		if ev, err = r.graph.Evidence(ctx, ids); err != nil {
			return err
		}
	}
	for _, it := range page {
		if it.Kind == "fact" {
			fact := b.v.Fact(it.fact).Cite(ev[it.ID])
			it.Detail.Fact = &fact
		}
		if it.Detail.Entity != nil && it.Detail.Entity.List != "" {
			it.Detail.Entity.Nearest = b.v.nearest(b.v.Entities[it.ID])
		}
	}
	return nil
}

// Deciding review items (review.decide_item): accept, reject, edit or defer. A fact item commits, rejects or
// corrects the fact, a retype item moves the entity. A duplicate item merges or keeps apart. A contradiction item
// retires the older fact or keeps both. A lock-conflict item applies the agent's op as a person's or remembers
// that it was refused, and so does a planned-conflict item.

// EditIn is what a reviewer changes with an edit verdict.
type EditIn struct {
	Fact         knowledge.FactEdit
	SubjectClass string
	ClassID      string
	ValidTo      string
}

// statusOf is the item status a decision leaves.
var statusOf = map[string]string{"accept": "accepted", "reject": "rejected", "edit": "edited", "defer": "deferred"}

// Item reads one review item, nil when there is none.
func (r *Review) Item(ctx context.Context, id string) (store.Row, error) {
	return r.st.Get(ctx, Items, id)
}

// openItem reads an item that still waits for a decision.
func (r *Review) openItem(ctx context.Context, id string) (store.Row, error) {
	if err := r.reopen(ctx, Items); err != nil {
		return nil, err
	}
	it, err := r.st.Get(ctx, Items, id)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, fault.Missing(id)
	}
	if s := store.Str(it, "status"); s != "open" {
		return nil, takenError("this item", s)
	}
	return it, nil
}

// DecideItem decides an open review item and returns its new status and what the decision did.
func (r *Review) DecideItem(ctx context.Context, id, action, reviewer, reason string, edit EditIn) (string,
	map[string]any, error) {
	it, err := r.openItem(ctx, id)
	if err != nil {
		return "", nil, err
	}
	status, ok := statusOf[action]
	if !ok {
		return "", nil, fault.Invalid("unknown action %s", action)
	}
	if action == "edit" && refusedKind(store.Str(it, "kind")) {
		return "", nil, fault.Invalid("this change can only be accepted or rejected")
	}
	if action != "defer" {
		if err := knowledge.OnlyPerson(ctx); err != nil {
			return "", nil, err
		}
	}
	ctx = r.acting(ctx, reviewer, "decide item")
	vals := store.Row{"status": status, "decided_by": reviewer, "decided_at": store.NowOf(ctx)}
	if action != "defer" {
		vals["status"], vals["reason"] = deciding, basic.NilIfBlank(reason)
	}
	if won, err := r.claim(ctx, Items, it, vals); err != nil || !won {
		return "", nil, cmp.Or(err, r.decidedAlready(ctx, id))
	}
	telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": store.Str(it, "kind"), "action": action})
	if action == "defer" {
		return status, map[string]any{}, nil
	}
	result, err := r.decideKind(ctx, itemOf(it), action, reviewer, reason, edit)
	if err != nil {
		return "", nil, r.release(ctx, Items, it, vals, err)
	}
	return status, result, r.finish(ctx, Items, it, vals, store.Row{"status": status})
}

// decidedAlready is the error for an item that someone else decided first.
func (r *Review) decidedAlready(ctx context.Context, id string) error {
	it, err := r.st.Get(ctx, Items, id)
	if err != nil {
		return err
	}
	return takenError("this item", store.Str(it, "status"))
}

// refusedKind tells whether items of a kind hold an agent's change that was refused.
func refusedKind(kind string) bool {
	return kind == "lock_conflict" || kind == "planned_conflict"
}

// decideKind carries out a decision on an item of its kind.
func (r *Review) decideKind(ctx context.Context, it knowledge.Item, action, reviewer, reason string, edit EditIn) (
	map[string]any, error) {
	if refusedKind(it.Kind) {
		return r.decideRefused(ctx, it, action, reviewer, reason)
	}
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	yes := action == "accept" || action == "edit"
	switch it.Kind {
	case "retype":
		if !yes {
			return map[string]any{}, nil
		}
		cls := edit.ClassID
		if cls == "" {
			cls = store.Str(it.Payload, "suggested")
		}
		if cls == "" {
			return nil, fault.Invalid("a class_id is required")
		}
		return map[string]any{}, r.graph.Retype(ctx, it.TargetID, cls, reviewer)
	case "duplicate":
		return r.decidePair(ctx, it, yes, reviewer)
	case "contradiction":
		return r.graph.DecideContradiction(ctx, it, yes, reviewer, edit.ValidTo)
	}
	return r.decideFact(ctx, it, action, reviewer, reason, edit)
}

// decidePair answers whether two entities are one. The answer to a merge counts the facts that fit differently now.
func (r *Review) decidePair(ctx context.Context, it knowledge.Item, yes bool, reviewer string) (map[string]any, error) {
	if !yes {
		return r.graph.DecideDuplicate(ctx, it, yes, reviewer)
	}
	var out map[string]any
	fit, err := r.Refit(ctx, knowledge.Part{Entities: store.Strings(it.Payload, "pair")},
		func(ctx context.Context) (err error) {
			out, err = r.graph.DecideDuplicate(ctx, it, yes, reviewer)
			return err
		})
	if err != nil {
		return nil, err
	}
	out["revalidation"] = fit
	return out, nil
}

// decideRefused answers an agent's change that was refused, because of a lock or of a planned change. Accepting it
// applies it as a person's edit, which fails while the planned change still stands in the way.
func (r *Review) decideRefused(ctx context.Context, it knowledge.Item, action, reviewer, reason string) (
	map[string]any, error) {
	op, _ := it.Payload["op"].(map[string]any)
	if action == "accept" {
		if err := r.fitsPlans(ctx, it.Kind, op); err != nil {
			return nil, err
		}
		res, err := r.HumanOps(ctx, []registry.Op{op}, reviewer, "accepted lock override proposal")
		if err != nil {
			return nil, err
		}
		return res.object(), nil
	}
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		reason = "other"
	}
	_, err = r.AddRule(ctx, "rejected_op", map[string]any{"signature": OpSignature(op, o), "reason": reason},
		reviewer, "review")
	return map[string]any{}, err
}

// fitsPlans is the error an op of a planned_conflict item would still be refused with.
func (r *Review) fitsPlans(ctx context.Context, kind string, op registry.Op) error {
	if kind != "planned_conflict" {
		return nil
	}
	if err := r.needSchema(); err != nil {
		return err
	}
	_, failed, err := r.schema.DryRun(ctx, []registry.Op{op})
	if err != nil || len(failed) == 0 {
		return err
	}
	return fault.Invalid("%s", failed[0].Err)
}

// decideFact accepts, rejects or corrects the fact an item is about.
func (r *Review) decideFact(ctx context.Context, it knowledge.Item, action, reviewer, reason string, edit EditIn) (
	map[string]any, error) {
	a, err := r.graph.Fact(ctx, it.TargetID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fault.Missing(it.TargetID)
	}
	switch action {
	case "accept":
		return map[string]any{}, r.graph.AcceptFact(ctx, it.TargetID, reviewer, "decide item")
	case "reject":
		if reason == "" {
			reason = "other"
		}
		return map[string]any{}, r.graph.RejectFact(ctx, it.TargetID, reviewer, reason, "decide item")
	}
	if edit.SubjectClass != "" {
		if err := r.graph.Retype(ctx, store.Str(a, "subject_id"), edit.SubjectClass, reviewer); err != nil {
			return nil, err
		}
	}
	if reason == "" {
		reason = "wrong_value"
	}
	nid, err := r.graph.EditFact(ctx, it.TargetID, edit.Fact, reviewer, reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"assertion_id": nid}, nil
}

// The part that follows the verdicts: it reads the verdicts given since the last look,
// records what the service believed about each just before it was given, refits, writes the new confidence on
// the unchecked agent facts the refit moved, and re-scores the fact items of the work queue. Nothing here blocks
// anything: facts are live from the start, a verdict only changes what is shown first and how sure the service
// says it is about the rest.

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
		out.rows[id] = FactRow{ID: id, Features: signals(f), PropertyID: store.Str(f, "property_id"),
			AssertionStatus: store.Str(f, "assertion_status"), ClassID: cls, Clash: clash[id]}
	}
	out.tags, err = r.tagRows(ctx, "fact")
	return out, err
}

// signals are the features of a fact. An older one that does not say how sure its reader was has the confidence it
// stands at instead, so that a verdict on another fact does not pull it to the default.
func signals(f store.Row) map[string]any {
	out := store.Map(f, "features")
	if _, ok := out[knowledge.ReaderSure]; ok || f["confidence"] == nil {
		return out
	}
	out = store.MapCopy(f, "features")
	out[knowledge.ReaderSure] = store.Float(f, "confidence")
	return out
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
		if it.Kind == "fact" && !it.again {
			facts = append(facts, it)
			rows = append(rows, FactRow{ID: it.ID, Features: signals(it.fact),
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
	if it.aged {
		it.Reasons = append(keep, a.why(row, sc, labels)...)
	}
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
	if basic.Present(row.Features["predicate"]) {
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

// The review order: each unchecked fact is scored by the chance it is wrong times what
// hangs on it, by how much one verdict on it would teach the model about the other unchecked facts (the expected
// reduction of their predictive variance) and by trouble already known. The first page is picked greedily, each
// pick treated as answered, so a page is not fifteen copies of one question. Every n-th place is a spot check
// drawn at random, so the queue also learns how right the rest is.

// Weights mix the three parts of the review score (they sum to one) and shape them.
type Weights struct {
	Fix         float64 `json:"fix"`
	Learn       float64 `json:"learn"`
	Risk        float64 `json:"risk"`
	ImpactFloor float64 `json:"impact_floor"`
	LearnScale  float64 `json:"learn_scale"`
	SpotEvery   int     `json:"spot_every"`
}

// DefaultWeights are active.Weights().
func DefaultWeights() Weights {
	return Weights{Fix: 0.70, Learn: 0.20, Risk: 0.10, ImpactFloor: 0.5, LearnScale: 3.0, SpotEvery: 5}
}

// Scored is one fact in the review order.
type Scored struct {
	ID      string             `json:"id"`
	Rank    int                `json:"rank"`
	Score   int                `json:"score"`
	P       float64            `json:"p"`
	SD      float64            `json:"sd"`
	Teaches int                `json:"teaches"`
	Spot    bool               `json:"spot"`
	Parts   map[string]float64 `json:"parts"`
}

// mostTaught is how many places of the order say how many facts a verdict there would teach about.
const mostTaught = 500

// lessons are what verdicts would teach, kept over the weights of the model and not over pairs of facts, so that its
// cost grows with the number of facts and not with its square. cov is the covariance of the weights, open the sum of
// the outer products of the unchecked facts, and gain is cov times open times cov.
type lessons struct {
	x     []sparse
	noise []float64
	cov   [][]float64
	open  [][]float64
	gain  [][]float64
	scale float64
}

// newLessons starts with every fact unchecked. It fills in gain only for pairs of weights that some fact has both of,
// since nothing else is ever read.
func newLessons(x []sparse, cov [][]float64, noise []float64, scale float64) *lessons {
	d := len(cov)
	t := &lessons{x: x, noise: noise, cov: zeros(d), open: zeros(d), gain: zeros(d), scale: scale}
	paired := make([][]bool, d)
	for a := range cov {
		copy(t.cov[a], cov[a])
		paired[a] = make([]bool, d)
	}
	for _, row := range x {
		for i, a := range row.idx {
			for j, b := range row.idx {
				t.open[a][b] += row.val[i] * row.val[j]
				paired[a][b] = true
			}
		}
	}
	half := times(cov, t.open)
	for a := range d {
		for b := range d {
			if paired[a][b] {
				t.gain[a][b] = dotAll(cov[a], half[b])
			}
		}
	}
	return t
}

// learn is what one verdict on a fact would teach: the logit variance it removes from the other unchecked facts,
// scaled to 0..1.
func (t *lessons) learn(i int) float64 {
	x := t.x[i]
	v := x.quad(t.cov, x)
	gain := math.Max(0, x.quad(t.gain, x)-v*v) / (v + t.noise[i])
	return 1 - math.Exp(-gain/t.scale)
}

// learnAll is learn for every fact.
func (t *lessons) learnAll() []float64 {
	out := make([]float64, len(t.x))
	for i := range out {
		out[i] = t.learn(i)
	}
	return out
}

// answered changes the matrices as if a fact had been answered: it is no longer unchecked, and the covariance of the
// weights shrinks along it. gain follows by the same steps, without multiplying matrices again.
func (t *lessons) answered(i int) {
	x := t.x[i]
	along := x.times(t.cov)
	den := x.dot(along) + t.noise[i]
	for a, ja := range x.idx {
		for b, jb := range x.idx {
			t.open[ja][jb] -= x.val[a] * x.val[b]
		}
	}
	left := make([]float64, len(along))
	for a := range left {
		left[a] = dotAll(t.open[a], along)
	}
	back := make([]float64, len(along))
	for a := range back {
		back[a] = dotAll(t.cov[a], left)
	}
	both := dotAll(along, left)/(den*den) - 1
	for a := range along {
		for b := range along {
			t.gain[a][b] += both*along[a]*along[b] - (along[a]*back[b]+back[a]*along[b])/den
			t.cov[a][b] -= along[a] * along[b] / den
		}
	}
}

// teachCount is how many other unchecked facts one verdict on a fact is expected to move visibly (0.25 on the logit).
func teachCount(x []sparse, cov [][]float64, i int, noise float64) int {
	along := x[i].times(cov)
	least := 0.25 * math.Sqrt(math.Pi/2) * math.Sqrt(x[i].dot(along)+noise)
	n := 0
	for j := range x {
		if j != i && math.Abs(x[j].dot(along)) >= least {
			n++
		}
	}
	return n
}

// acquisition orders unchecked facts for review, best first. greedy is how many places are picked one by one.
func acquisition(model *Learner, rows []FactRow, w Weights, greedy int) []Scored {
	n := len(rows)
	if n == 0 {
		return nil
	}
	x := model.design(rows)
	p, _, v := model.predictX(x)
	noise, fix, risk := make([]float64, n), make([]float64, n), make([]float64, n)
	for i, r := range rows {
		noise[i] = 1 / math.Max(p[i]*(1-p[i]), 1e-4)
		fix[i] = (1 - p[i]) * (w.ImpactFloor + (1-w.ImpactFloor)*r.Impact)
		risk[i] = math.Max(0, math.Min(1, r.Risk))
	}
	alive := make([]bool, n)
	for i := range alive {
		alive[i] = true
	}
	teach := newLessons(x, model.Cov, noise, w.LearnScale)
	learn := teach.learnAll()
	g := greedyPicks{w: w, fix: fix, risk: risk, alive: alive, teach: teach, cur: learn}
	g.shown = make([]float64, n)
	for i := range g.shown {
		g.shown[i] = w.Fix*fix[i] + w.Learn*learn[i] + w.Risk*risk[i]
	}
	g.run(rows, greedy)
	out := make([]Scored, 0, n)
	for rank, i := range g.final() {
		teaches := 0
		if rank < mostTaught {
			teaches = teachCount(x, model.Cov, i, noise[i])
		}
		out = append(out, Scored{ID: rows[i].ID, Rank: rank, Score: int(math.RoundToEven(100 * g.shown[i])), P: p[i],
			SD: math.Sqrt(math.Max(0, v[i])), Teaches: teaches, Spot: g.spots[i],
			Parts: map[string]float64{"fix": basic.Round(fix[i], 3), "learn": basic.Round(learn[i], 3),
				"risk": basic.Round(risk[i], 3), "wrong": basic.Round(1-p[i], 3),
				"impact": basic.Round(rows[i].Impact, 3)}})
	}
	return out
}

// greedyPicks is the state of the greedy first page.
type greedyPicks struct {
	w          Weights
	fix, risk  []float64
	alive      []bool
	teach      *lessons
	cur, shown []float64
	order      []int
	spots      map[int]bool
}

// scores is the current score of every fact, -1 for those already picked.
func (g *greedyPicks) scores() []float64 {
	s := make([]float64, len(g.fix))
	for i := range s {
		s[i] = g.w.Fix*g.fix[i] + g.w.Learn*g.cur[i] + g.w.Risk*g.risk[i]
		if !g.alive[i] {
			s[i] = -1
		}
	}
	return s
}

// run picks the first places one by one, each treated as answered before the next.
func (g *greedyPicks) run(rows []FactRow, greedy int) {
	n := len(rows)
	pos := make(map[string]int, n)
	ids := make([]string, n)
	for i, r := range rows {
		pos[r.ID], ids[i] = i, r.ID
	}
	var draw []int
	for _, id := range lottery(ids) {
		draw = append(draw, pos[id])
	}
	g.spots = map[int]bool{}
	for step := range min(greedy, n) {
		s := g.scores()
		i := argmax(s)
		if g.w.SpotEvery > 0 && step%g.w.SpotEvery == g.w.SpotEvery-1 {
			for _, j := range draw {
				if g.alive[j] {
					i = j
					break
				}
			}
			g.spots[i] = true
			if len(g.order) > 0 {
				s[i] = g.shown[g.order[len(g.order)-1]]
			}
		}
		g.order = append(g.order, i)
		g.shown[i] = s[i]
		g.alive[i] = false
		if !anyTrue(g.alive) {
			break
		}
		g.teach.answered(i)
		g.cur = g.teach.learnAll()
	}
}

// final is the whole order: the greedy picks, then the rest by their score once those were answered.
func (g *greedyPicks) final() []int {
	s := g.scores()
	var rest []int
	for i := range g.shown {
		if g.alive[i] {
			g.shown[i] = s[i]
			rest = append(rest, i)
		}
	}
	sort.SliceStable(rest, func(a, b int) bool { return g.shown[rest[a]] > g.shown[rest[b]] })
	return append(append([]int(nil), g.order...), rest...)
}

// argmax is the index of the first largest value.
func argmax(s []float64) int {
	best := 0
	for i, v := range s {
		if v > s[best] {
			best = i
		}
	}
	return best
}

// anyTrue tells whether any value is true.
func anyTrue(xs []bool) bool {
	for _, x := range xs {
		if x {
			return true
		}
	}
	return false
}

// The learner: a Bayesian logistic model of "would a reviewer keep this fact", fitted by Newton steps
// with a Gaussian prior and the Laplace covariance, and the scores that check its predictions (Brier, ECE, AUROC).
// Before any verdict it repeats the out-of-the-box confidence. One effect per property, per wording of a property
// and per class, shrunk towards zero, lets three rejections of one wording lower every other fact with it.

// dense are the names of the pipeline signals every fact has, in column order.
var dense = []string{"bias", "stated", "verified", "support", "signature", "pronoun", "type_inferred", "table",
	"hedged", "violation", "clash", "picked"}

// precision is the prior precision of each kind of weight. The stated confidence starts at weight one and the rest
// at zero, so before anyone has reviewed anything the model repeats the out-of-the-box confidence exactly.
var precision = map[string]float64{"bias": 8.0, "stated": 8.0, "dense": 4.0, "prop": 0.3, "pred": 0.3, "cls": 6.0,
	"picked": 0.5}

// pickedCol is the column of the "picked" offset.
const pickedCol = 11

// FactRow is what the learner reads of a fact, plus the impact and risk the queue gives it.
type FactRow struct {
	ID              string
	Features        map[string]any
	PropertyID      string
	AssertionStatus string
	ClassID         string
	Clash           bool
	Impact          float64
	Risk            float64
}

// flag reads a truth value from features, def when missing.
func flag(f map[string]any, k string, def bool) bool {
	v, ok := f[k]
	if !ok {
		return def
	}
	return basic.Present(v)
}

// calibratorPrior is population.Calibrator.prior: the pipeline's confidence before anyone reviewed anything.
func calibratorPrior(f map[string]any) float64 {
	p := basic.Number(f, knowledge.ReaderSure, 0.8)
	if s, _ := f["mapped_by"].(string); s == "signature" {
		p *= 0.7
	}
	if !flag(f, "verified", true) {
		p *= 0.5
	} else if basic.Number(f, "verify_conf", 0.0) >= 0.85 {
		p = 1 - (1-p)*0.4
	}
	if basic.Present(f["type_inferred"]) {
		p *= 0.9
	}
	return math.Min(0.99, 1-(1-p)*math.Pow(0.6, math.Max(1, basic.Number(f, "support", 1))-1))
}

// priorOf is the out-of-the-box confidence of a fact's features, kept inside 0.01..0.99.
func priorOf(f map[string]any) float64 {
	return math.Min(0.99, math.Max(0.01, calibratorPrior(f)))
}

// predicateText writes a value that a predicate can hold. A whole number keeps one decimal.
func predicateText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return ""
}

// groupsOf are the group effects a fact takes part in: its property, its wording of the property, its class.
func groupsOf(r FactRow) []string {
	prop := r.PropertyID
	if prop == "" {
		prop = "?"
	}
	pred := ""
	if basic.Present(r.Features["predicate"]) {
		pred = predicateText(r.Features["predicate"])
	}
	out := []string{"prop:" + prop, "pred:" + prop + "|" + pred}
	if r.ClassID != "" {
		out = append(out, "cls:"+r.ClassID)
	}
	return out
}

// denseOf is the dense part of a fact's row of the design matrix.
func denseOf(r FactRow) []float64 {
	hedged := r.AssertionStatus != "" && r.AssertionStatus != "asserted"
	return append(readingVector(r.Features), basic.BitF(hedged), basic.BitF(basic.Present(r.Features["violations"])),
		basic.BitF(r.Clash), 0)
}

// readingVector is what the reading of a fact says about it: the prior, the check of its quote, how often it was
// found and how it was read.
func readingVector(f map[string]any) []float64 {
	p0 := priorOf(f)
	return []float64{1, math.Log(p0 / (1 - p0)), basic.BitF(flag(f, "verified", true)),
		math.Log(math.Max(1, basic.Number(f, "support", 1))), basic.BitF(f["mapped_by"] == "signature"),
		basic.BitF(basic.Present(f["pronoun"])), basic.BitF(basic.Present(f["type_inferred"])),
		basic.BitF(basic.Present(f["table"]))}
}

// lottery puts ids in one fixed random order, by a hash of each. Spot checks work through it from the front.
func lottery(ids []string) []string {
	out := append([]string(nil), ids...)
	h := make(map[string]string, len(out))
	for _, id := range out {
		s := sha256.Sum256([]byte(id))
		h[id] = hex.EncodeToString(s[:])
	}
	sort.SliceStable(out, func(i, j int) bool { return h[out[i]] < h[out[j]] })
	return out
}

// SpotSample is the set of reviewed facts that form a fair random sample of everything: the front of the lottery
// order as far as every fact in it has a verdict.
func SpotSample(ids []string, labelled map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, id := range lottery(ids) {
		if !labelled[id] {
			break
		}
		out[id] = true
	}
	return out
}

// Labelled is a fact with the reviewer's verdict: kept or not.
type Labelled struct {
	Row  FactRow
	Kept bool
}

// Learner is the fitted model: the group vocabulary, the weights and their Laplace covariance.
type Learner struct {
	Vocab map[string]int
	W     []float64
	Cov   [][]float64
	N     int
}

// vocabulary numbers the groups of some facts after the dense columns, in sorted order.
func vocabulary(rows []FactRow) map[string]int {
	set := map[string]bool{}
	for _, r := range rows {
		for _, g := range groupsOf(r) {
			set[g] = true
		}
	}
	names := make([]string, 0, len(set))
	for g := range set {
		names = append(names, g)
	}
	sort.Strings(names)
	out := make(map[string]int, len(names))
	for i, g := range names {
		out[g] = len(dense) + i
	}
	return out
}

// dim is the number of weights.
func (l *Learner) dim() int {
	return len(dense) + len(l.Vocab)
}

// design is the design matrix of some facts, one sparse row each.
func (l *Learner) design(rows []FactRow) []sparse {
	out := make([]sparse, len(rows))
	for i, r := range rows {
		var s sparse
		for j, v := range denseOf(r) {
			if v != 0 {
				s.idx, s.val = append(s.idx, j), append(s.val, v)
			}
		}
		for _, g := range groupsOf(r) {
			if j, ok := l.Vocab[g]; ok && !s.has(j) {
				s.idx, s.val = append(s.idx, j), append(s.val, 1)
			}
		}
		out[i] = s
	}
	return out
}

// prior returns the prior mean and precision of every weight.
func (l *Learner) prior() ([]float64, []float64) {
	d := l.dim()
	m, lam := make([]float64, d), make([]float64, d)
	for i := range lam {
		lam[i] = precision["dense"]
	}
	m[1] = 1
	lam[0], lam[1], lam[pickedCol] = precision["bias"], precision["stated"], precision["picked"]
	for g, j := range l.Vocab {
		lam[j] = precision[strings.SplitN(g, ":", 2)[0]]
	}
	return m, lam
}

// Fit fits the learner. labelled are the facts with a verdict, pool are facts whose groups the model should know
// about though nobody judged one yet. spot are the labelled facts that form a fair random sample. The others
// were looked at because something made them suspicious and carry the "picked" offset.
func Fit(labelled []Labelled, pool []FactRow, spot map[string]bool) *Learner {
	all := make([]FactRow, 0, len(labelled)+len(pool))
	for _, lb := range labelled {
		all = append(all, lb.Row)
	}
	all = append(all, pool...)
	l := &Learner{Vocab: vocabulary(all), N: len(labelled)}
	m, lam := l.prior()
	w := append([]float64(nil), m...)
	h := diag(lam)
	if len(labelled) > 0 {
		rows := make([]FactRow, len(labelled))
		y := make([]float64, len(labelled))
		for i, lb := range labelled {
			rows[i] = lb.Row
			if lb.Kept {
				y[i] = 1
			}
		}
		x := l.design(rows)
		for i, lb := range labelled {
			x[i].set(pickedCol, 1)
			if spot[lb.Row.ID] {
				x[i].set(pickedCol, 0)
			}
		}
		w, h = newton(x, y, m, lam, w)
	}
	l.W, l.Cov = w, inverse(h)
	return l
}

// newton runs the Newton steps of the penalised fit and returns the weights and the Hessian at them.
func newton(x []sparse, y, m, lam, w []float64) ([]float64, [][]float64) {
	for range 40 {
		p := sigmoids(x, w)
		h := hessian(x, p, lam)
		g := make([]float64, len(w))
		for i, row := range x {
			row.axpy(p[i]-y[i], g)
		}
		for j := range g {
			g[j] += lam[j] * (w[j] - m[j])
		}
		step := solve(h, g)
		big := 0.0
		for j := range w {
			w[j] -= step[j]
			big = math.Max(big, math.Abs(step[j]))
		}
		if big < 1e-7 {
			break
		}
	}
	return w, hessian(x, sigmoids(x, w), lam)
}

// sigmoids is the predicted probability of every row.
func sigmoids(x []sparse, w []float64) []float64 {
	p := make([]float64, len(x))
	for i, row := range x {
		p[i] = basic.Sigmoid(row.dot(w))
	}
	return p
}

// hessian is Xᵀ diag(p(1-p)) X + diag(lam).
func hessian(x []sparse, p, lam []float64) [][]float64 {
	h := diag(lam)
	for i, row := range x {
		c := p[i] * (1 - p[i])
		for a, ja := range row.idx {
			for b, jb := range row.idx {
				h[ja][jb] += c * row.val[a] * row.val[b]
			}
		}
	}
	return h
}

// Predict returns, for each fact, the chance a reviewer keeps it, the mean logit and the variance of the logit.
func (l *Learner) Predict(rows []FactRow) ([]float64, []float64, []float64) {
	return l.predictX(l.design(rows))
}

// predictX is Predict over a design matrix.
func (l *Learner) predictX(x []sparse) ([]float64, []float64, []float64) {
	p, mu, v := make([]float64, len(x)), make([]float64, len(x)), make([]float64, len(x))
	for i, row := range x {
		mu[i] = row.dot(l.W)
		v[i] = row.quad(l.Cov, row)
		p[i] = basic.Sigmoid(mu[i])
	}
	return p, mu, v
}

// Weight returns the mean and standard deviation of one group effect (0 and the prior's when it is unknown).
func (l *Learner) Weight(name string) (float64, float64) {
	j, ok := l.Vocab[name]
	if !ok {
		return 0, 1 / math.Sqrt(precision[strings.SplitN(name, ":", 2)[0]])
	}
	return l.W[j], math.Sqrt(math.Max(0, l.Cov[j][j]))
}

// Brier is the mean squared error of predictions against verdicts, nil without any.
func Brier(p []float64, y []bool) *float64 {
	n := min(len(p), len(y))
	if n == 0 {
		return nil
	}
	s := 0.0
	for i, yi := range y[:n] {
		d := p[i] - basic.BitF(yi)
		s += d * d
	}
	v := basic.Round(s/float64(n), 4)
	return &v
}

// ECE is the expected calibration error over equal-width bins, nil without any verdict.
func ECE(p []float64, y []bool, bins int) *float64 {
	n := min(len(p), len(y))
	if n == 0 {
		return nil
	}
	acc := map[int]*[3]float64{}
	var order []int
	for i := range n {
		k := min(bins-1, int(p[i]*float64(bins)))
		if acc[k] == nil {
			acc[k] = &[3]float64{}
			order = append(order, k)
		}
		acc[k][0]++
		acc[k][1] += p[i]
		acc[k][2] += basic.BitF(y[i])
	}
	s := 0.0
	for _, k := range order {
		a := acc[k]
		s += math.Abs(a[1]/a[0]-a[2]/a[0]) * a[0]
	}
	v := basic.Round(s/float64(n), 4)
	return &v
}

// AUROC is the chance that a kept fact is scored above a rejected one (ties count half), nil without both.
func AUROC(p []float64, y []bool) *float64 {
	type pair struct {
		p float64
		y bool
	}
	n := min(len(p), len(y))
	ps := make([]pair, n)
	pos := 0
	for i, yi := range y[:n] {
		ps[i] = pair{p[i], yi}
		if yi {
			pos++
		}
	}
	neg := n - pos
	if pos == 0 || neg == 0 {
		return nil
	}
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].p != ps[j].p {
			return ps[i].p < ps[j].p
		}
		return !ps[i].y && ps[j].y
	})
	rank := 0.0
	for i := 0; i < n; {
		j := i
		for j < n && ps[j].p == ps[i].p {
			j++
		}
		k := 0
		for t := i; t < j; t++ {
			if ps[t].y {
				k++
			}
		}
		rank += float64(k) * float64(i+j+1) / 2
		i = j
	}
	v := basic.Round((rank-float64(pos*(pos+1))/2)/float64(pos*neg), 4)
	return &v
}

// What the Learning screen shows (active.overview): how many verdicts there are, what they changed, whether the
// service's confidence is getting better at predicting the next verdict, and the patterns it learned, and the
// calibrator refit from decided review items (population.fit_calibrator_from_reviews).

// learnEvent is one recorded verdict.
type learnEvent struct {
	label      bool
	p, p0      float64
	verdict    string
	nBefore    int64
	decidedAt  string
	id, factID string
}

// skill scores the predictions of some events against their verdicts, the learned and the out-of-the-box ones.
func skill(evs []learnEvent) map[string]any {
	y, pm, pb := make([]bool, len(evs)), make([]float64, len(evs)), make([]float64, len(evs))
	wrong, fm, fb := 0, 0, 0
	for i, e := range evs {
		y[i], pm[i], pb[i] = e.label, e.p, e.p0
		if !e.label {
			wrong++
		}
		if (e.p >= 0.5) == e.label {
			fm++
		}
		if (e.p0 >= 0.5) == e.label {
			fb++
		}
	}
	return map[string]any{"n": len(evs), "brier": Brier(pm, y), "brier_box": Brier(pb, y), "ece": ECE(pm, y, 5),
		"ece_box": ECE(pb, y, 5), "foreseen": fm, "foreseen_box": fb, "wrong": wrong}
}

// reliability bins predictions and says what share was kept in each bin.
func reliability(ps []float64, y []bool) []any {
	edges := []float64{0.0, 0.5, 0.7, 0.8, 0.9, 1.0001}
	out := []any{}
	for k := range len(edges) - 1 {
		lo, hi := edges[k], edges[k+1]
		n, said, kept := 0, 0.0, 0
		for i, q := range ps {
			if lo <= q && q < hi {
				n++
				said += q
				if y[i] {
					kept++
				}
			}
		}
		row := map[string]any{"lo": lo, "hi": math.Min(1, hi), "n": n, "said": nil, "kept": nil}
		if n > 0 {
			row["said"], row["kept"] = basic.Round(said/float64(n), 3), basic.Round(float64(kept)/float64(n), 3)
		}
		out = append(out, row)
	}
	return out
}

// events reads the recorded verdicts in the order they were taken in.
func (r *Review) events(ctx context.Context) ([]learnEvent, error) {
	rows, err := r.st.Rows(ctx, learnEvents, store.Query{})
	if err != nil {
		return nil, err
	}
	out := make([]learnEvent, 0, len(rows))
	for _, e := range rows {
		out = append(out, learnEvent{label: store.Bool(e, "label"), p: store.Float(e, "p"), p0: store.Float(e, "p0"),
			verdict: store.Str(e, "verdict"), nBefore: store.Int(e, "n_before"),
			decidedAt: store.Str(e, "decided_at"), id: store.Str(e, "id"), factID: store.Str(e, "fact_id")})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.nBefore != b.nBefore {
			return a.nBefore < b.nBefore
		}
		if a.decidedAt != b.decidedAt {
			return a.decidedAt < b.decidedAt
		}
		return a.id < b.id
	})
	return out, nil
}

// Overview is everything the Learning screen shows.
func (r *Review) Overview(ctx context.Context) (map[string]any, error) {
	ctx = r.bound(ctx)
	a := r.active()
	if _, err := a.Sync(ctx, r, false); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	ev, err := r.events(ctx)
	if err != nil {
		return nil, err
	}
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	pool := append([]FactRow(nil), a.pool...)
	pNow, _, _ := a.model.Predict(pool)
	pBox := make([]float64, len(pool))
	for i, row := range pool {
		pBox[i] = priorOf(row.Features)
	}
	out := a.overviewHead(ev, pNow, pBox)
	out["patterns"] = a.patterns(v, pool, pNow, pBox)
	if out["last"], err = a.lastBrief(ctx, r, v); err != nil {
		return nil, err
	}
	if out["snapshots"], err = a.get(ctx, r, "snapshots"); err != nil {
		return nil, err
	}
	if out["snapshots"] == nil {
		out["snapshots"] = []any{}
	}
	if out["taught"], err = r.taught(ctx); err != nil {
		return nil, err
	}
	order, err := ChosenOrder(ctx)
	if err != nil {
		return nil, err
	}
	w, _ := order.(Weights)
	out["weights"] = map[string]any{"fix": w.Fix, "learn": w.Learn, "risk": w.Risk,
		"impact_floor": w.ImpactFloor, "learn_scale": w.LearnScale, "spot_every": w.SpotEvery}
	return out, nil
}

// overviewHead is the counts, skill, trend and reliability of the overview.
func (a *Active) overviewHead(ev []learnEvent, pNow, pBox []float64) map[string]any {
	kept, edited := 0, 0
	for _, l := range a.labels {
		if l.Kept {
			kept++
		}
	}
	y, pm, pb := make([]bool, len(ev)), make([]float64, len(ev)), make([]float64, len(ev))
	for i, e := range ev {
		y[i], pm[i], pb[i] = e.label, e.p, e.p0
		if e.verdict == "edited" {
			edited++
		}
	}
	const window = 20
	trend := []any{}
	for k := 1; k <= len(ev); k++ {
		lo := max(0, k-window)
		hit := 0
		for _, t := range y[lo:k] {
			if !t {
				hit++
			}
		}
		trend = append(trend, map[string]any{"n": k, "learned": Brier(pm[lo:k], y[lo:k]),
			"box": Brier(pb[lo:k], y[lo:k]), "hit": basic.Round(float64(hit)/float64(k-lo), 3)})
	}
	spotN, spotKept := 0, 0
	for _, l := range a.labels {
		if a.spot[l.Row.ID] {
			spotN++
			if l.Kept {
				spotKept++
			}
		}
	}
	wl, wb := 0.0, 0.0
	for i := range pNow {
		wl += 1 - pNow[i]
		wb += 1 - pBox[i]
	}
	return map[string]any{"labels": len(a.labels), "kept": kept, "wrong": len(a.labels) - kept, "edited": edited,
		"unchecked": len(a.pool), "wrong_left": basic.Round(wl, 1), "wrong_left_box": basic.Round(wb, 1),
		"spot":  map[string]any{"n": spotN, "kept": spotKept},
		"skill": map[string]any{"all": skill(ev), "recent": skill(ev[max(0, len(ev)-30):])},
		"trend": trend, "window": window,
		"reliability": map[string]any{"learned": reliability(pm, y), "box": reliability(pb, y)}}
}

// patterns is what was learned group by group: the properties and wordings whose verdicts moved the rest.
func (a *Active) patterns(v *view, pool []FactRow, pNow, pBox []float64) []any {
	members := map[string][]int{}
	for k, row := range pool {
		for _, g := range groupsOf(row) {
			members[g] = append(members[g], k)
		}
	}
	var out []map[string]any
	for g, c := range a.groups {
		if p := a.pattern(v, pool, members, g, c[0], c[1], pNow, pBox); p != nil {
			out = append(out, p)
		}
	}
	gain := func(p map[string]any) float64 {
		b, _ := p["before"].(float64)
		af, _ := p["after"].(float64)
		return math.Abs(af-b) * float64(p["unchecked"].(int))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if gi, gj := gain(out[i]), gain(out[j]); gi != gj {
			return gi > gj
		}
		if ei, ej := math.Abs(out[i]["effect"].(float64)), math.Abs(out[j]["effect"].(float64)); ei != ej {
			return ei > ej
		}
		return out[i]["key"].(string) < out[j]["key"].(string)
	})
	res := []any{}
	for _, p := range out[:min(12, len(out))] {
		res = append(res, p)
	}
	return res
}

// means are the mean prior and current belief over some facts, and the two rounded for display (nil when none).
func means(idx []int, pBox, pNow []float64) (bf, af float64, before, after any) {
	if len(idx) == 0 {
		return 0, 0, nil, nil
	}
	for _, k := range idx {
		bf += pBox[k]
		af += pNow[k]
	}
	bf, af = bf/float64(len(idx)), af/float64(len(idx))
	return bf, af, basic.Round(bf, 3), basic.Round(af, 3)
}

// pattern describes one group, nil when it says nothing worth showing.
func (a *Active) pattern(v *view, pool []FactRow, members map[string][]int, g string, kept, wrong int, pNow,
	pBox []float64) map[string]any {
	kind, key, _ := strings.Cut(g, ":")
	idx := members[g]
	if kind == "cls" || kept+wrong < 2 {
		return nil
	}
	pid, wording, _ := strings.Cut(key, "|")
	prop, ok := v.o.Properties[pid]
	if !ok {
		return nil
	}
	if kind == "pred" {
		pk, pw := a.group("prop:" + prop.ID)
		if pk == kept && pw == wrong && len(members["prop:"+prop.ID]) == len(idx) {
			return nil
		}
	}
	bf, af, before, after := means(idx, pBox, pNow)
	w, sd := a.model.Weight(g)
	if math.Abs(w) < 0.35 && (len(idx) == 0 || math.Abs(af-bf) < 0.05) {
		return nil
	}
	var dom, word any
	if c, ok := v.o.Classes[prop.Domain]; ok {
		dom = c.Label
	}
	pk := "property"
	if kind == "pred" {
		pk, word = "wording", wording
	}
	ids := []any{}
	for _, k := range idx[:min(200, len(idx))] {
		ids = append(ids, pool[k].ID)
	}
	return map[string]any{"key": g, "kind": pk, "property_id": prop.ID, "property": prop.Label, "domain": dom,
		"wording": word, "kept": kept, "wrong": wrong, "unchecked": len(idx), "before": before, "after": after,
		"effect": basic.Round(w, 2), "doubt": basic.Round(sd, 2), "ids": ids}
}

// lastBrief is what the last verdict changed, with each moved fact described.
func (a *Active) lastBrief(ctx context.Context, r *Review, v *view) (any, error) {
	raw, err := a.get(ctx, r, "last")
	last, _ := raw.(map[string]any)
	if err != nil || last == nil {
		return raw, err
	}
	out := map[string]any{}
	maps.Copy(out, last)
	top := []any{}
	for _, m := range store.List(last, "top") {
		mm, _ := m.(map[string]any)
		b, err := r.brief(ctx, v, store.Str(mm, "id"))
		if err != nil {
			return nil, err
		}
		if b != nil {
			c := map[string]any{"fact": b}
			maps.Copy(c, mm)
			top = append(top, c)
		}
	}
	out["top"] = top
	if id := store.Str(last, "because"); id != "" {
		b, err := r.brief(ctx, v, id)
		if err != nil {
			return nil, err
		}
		out["because"] = nil
		if b != nil {
			out["because"] = b
		}
	}
	return out, nil
}

// factBrief is a fact in one line, with its review tag.
type factBrief struct {
	ID       string `json:"id"`
	Subject  string `json:"subject"`
	Property string `json:"property"`
	Object   any    `json:"object"`
	Review   string `json:"review"`
}

// brief describes one fact, nil when it is gone.
func (r *Review) brief(ctx context.Context, v *view, id string) (*factBrief, error) {
	row, err := r.graph.Fact(ctx, id)
	if err != nil || row == nil {
		return nil, err
	}
	f := v.Fact(row)
	return &factBrief{ID: id, Subject: f.SubjectName(), Property: f.Property.Label, Object: f.Says(),
		Review: f.Review}, nil
}

// taught counts the rules reviews taught: blocked facts, examples, wordings and names.
func (r *Review) taught(ctx context.Context) (map[string]any, error) {
	rows, err := r.activeRuleRows(ctx, "")
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, ru := range rows {
		if store.Str(ru, "source") == "review" {
			n[store.Str(ru, "kind")]++
		}
	}
	return map[string]any{"blocked_facts": n["block_fact"], "examples": n["fact_example"] + n["type_example"],
		"wordings": n["predicate_status"], "names": n["forbid_entity"] + n["cannot_link"] + n["must_link"]}, nil
}

// fitCalibrator is population.Calibrator.fit: nil weights under 15 verdicts, else a penalised logistic fit by
// gradient descent with two pseudo-observations at the mean.
func fitCalibrator(feats []map[string]any, kept []bool) []float64 {
	if len(feats) < 15 {
		return nil
	}
	x := make([][]float64, 0, len(feats)+2)
	y := make([]float64, 0, len(feats)+2)
	mean := make([]float64, 8)
	for i, f := range feats {
		v := readingVector(f)
		x = append(x, v)
		y = append(y, basic.BitF(kept[i]))
		for j := range v {
			mean[j] += v[j] / float64(len(feats))
		}
	}
	x, y = append(x, mean, mean), append(y, 1, 0)
	w := make([]float64, 8)
	w[1] = 1
	n := float64(len(y))
	for range 800 {
		g := make([]float64, 8)
		for i, row := range x {
			d := basic.Sigmoid(basic.Dot(row, w)) - y[i]
			for j := range g {
				g[j] += row[j] * d
			}
		}
		for j := range w {
			pen := 0.0
			if j > 0 {
				pen = w[j]
			}
			w[j] -= 0.5 * (g[j]/n + pen/n)
		}
	}
	return w
}

// Calibrate refits the calibrator on every decided fact review item (accepted is kept, rejected or edited is
// not), stores it for extraction, and scores the out-of-the-box and the fitted confidence.
func (r *Review) Calibrate(ctx context.Context) (map[string]any, error) {
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	ctx = r.bound(ctx)
	its, err := r.rows(ctx, Items, expr.And(expr.In("kind", "assertion", "audit", "conflict"),
		expr.In("status", "accepted", "rejected", "edited")))
	if err != nil {
		return nil, err
	}
	var feats []map[string]any
	var kept []bool
	for _, it := range its {
		a, err := r.graph.Fact(ctx, store.Str(it, "target_id"))
		if err != nil {
			return nil, err
		}
		if f := store.Map(a, "features"); a != nil && len(f) > 0 {
			feats, kept = append(feats, f), append(kept, store.Str(it, "status") == "accepted")
		}
	}
	w := fitCalibrator(feats, kept)
	pb, pa := make([]float64, len(feats)), make([]float64, len(feats))
	for i, f := range feats {
		pb[i], pa[i] = calibratorPrior(f), calibratorPrior(f)
		if w != nil {
			pa[i] = basic.Sigmoid(basic.Dot(readingVector(f), w))
		}
	}
	out := map[string]any{"fitted": w != nil, "weights": nil, "verdicts": len(feats), "ece_before": ECE(pb, kept, 10),
		"ece_after": ECE(pa, kept, 10)}
	if w != nil {
		out["weights"] = w
		if err := r.graph.SetCalibrator(ctx, anyFloats(w)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// anyFloats turns numbers into a JSON list.
func anyFloats(xs []float64) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// The little linear algebra the learner needs: sparse rows of the design matrix, and the solve and inverse of a
// symmetric positive definite matrix (the penalised Hessian), by Cholesky.

// sparse is one row of the design matrix: column indices and their values.
type sparse struct {
	idx []int
	val []float64
}

// has tells whether the row holds a column.
func (s *sparse) has(j int) bool {
	return slices.Contains(s.idx, j)
}

// set sets one column of the row, dropping it when the value is zero.
func (s *sparse) set(j int, v float64) {
	for k, i := range s.idx {
		if i == j {
			if v == 0 {
				s.idx = append(s.idx[:k], s.idx[k+1:]...)
				s.val = append(s.val[:k], s.val[k+1:]...)
				return
			}
			s.val[k] = v
			return
		}
	}
	if v != 0 {
		s.idx, s.val = append(s.idx, j), append(s.val, v)
	}
}

// dot is the row times a vector.
func (s sparse) dot(w []float64) float64 {
	out := 0.0
	for k, j := range s.idx {
		out += s.val[k] * w[j]
	}
	return out
}

// axpy adds a times the row to y.
func (s sparse) axpy(a float64, y []float64) {
	for k, j := range s.idx {
		y[j] += a * s.val[k]
	}
}

// quad is the row times a matrix times another row.
func (s sparse) quad(m [][]float64, t sparse) float64 {
	out := 0.0
	for a, i := range s.idx {
		for b, j := range t.idx {
			out += s.val[a] * m[i][j] * t.val[b]
		}
	}
	return out
}

// times is the matrix times the row (a dense vector).
func (s sparse) times(m [][]float64) []float64 {
	out := make([]float64, len(m))
	for i := range m {
		v := 0.0
		for k, j := range s.idx {
			v += m[i][j] * s.val[k]
		}
		out[i] = v
	}
	return out
}

// dotAll is the product of two dense vectors.
func dotAll(a, b []float64) float64 {
	out := 0.0
	for i, v := range a {
		out += v * b[i]
	}
	return out
}

// zeros is a square matrix of zeros.
func zeros(n int) [][]float64 {
	m := make([][]float64, n)
	for i := range m {
		m[i] = make([]float64, n)
	}
	return m
}

// times is the product of two square matrices. It skips the zeros of the second, which most of its entries are.
func times(a, b [][]float64) [][]float64 {
	out := zeros(len(a))
	for k, row := range b {
		for j, v := range row {
			if v == 0 {
				continue
			}
			for i := range out {
				out[i][j] += a[i][k] * v
			}
		}
	}
	return out
}

// diag is the diagonal matrix of a vector.
func diag(v []float64) [][]float64 {
	m := zeros(len(v))
	for i := range v {
		m[i][i] = v[i]
	}
	return m
}

// cholesky returns the lower triangular L with L Lᵀ = a. A pivot that is not positive is floored, so a matrix
// that is only just positive definite still factors.
func cholesky(a [][]float64) [][]float64 {
	n := len(a)
	l := zeros(n)
	for j := range n {
		s := a[j][j]
		for k := range j {
			s -= l[j][k] * l[j][k]
		}
		l[j][j] = math.Sqrt(math.Max(s, 1e-300))
		for i := j + 1; i < n; i++ {
			t := a[i][j]
			for k := range j {
				t -= l[i][k] * l[j][k]
			}
			l[i][j] = t / l[j][j]
		}
	}
	return l
}

// cholSolve solves L Lᵀ x = b.
func cholSolve(l [][]float64, b []float64) []float64 {
	n := len(b)
	y := make([]float64, n)
	for i := range n {
		s := b[i]
		for k := range i {
			s -= l[i][k] * y[k]
		}
		y[i] = s / l[i][i]
	}
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		s := y[i]
		for k := i + 1; k < n; k++ {
			s -= l[k][i] * x[k]
		}
		x[i] = s / l[i][i]
	}
	return x
}

// solve solves a x = b for a symmetric positive definite a.
func solve(a [][]float64, b []float64) []float64 {
	return cholSolve(cholesky(a), b)
}

// inverse inverts a symmetric positive definite matrix.
func inverse(a [][]float64) [][]float64 {
	n := len(a)
	l := cholesky(a)
	out := zeros(n)
	e := make([]float64, n)
	for j := range n {
		e[j] = 1
		col := cholSolve(l, e)
		e[j] = 0
		for i := range n {
			out[i][j] = col[i]
		}
	}
	return out
}

// The stage of review whose algorithm can be swapped: the order in which unchecked facts are put before a person. An
// algorithm sees the facts and the learner that people's verdicts have trained, and returns the facts scored, best
// first. It is chosen by name (package algo).

// Orderer puts unchecked facts in the order a person should see them. page is how many places are seen at once, so an
// algorithm can keep near copies of one question off the same page.
type Orderer interface {
	Order(model *Learner, rows []FactRow, page int) []Scored
}

// orderers are the algorithms of the review order.
var orderers = algo.NewStage[struct{}, Orderer]("review_order", "learned")

// init registers the algorithms of this package.
func init() {
	algo.Register(orderers, "learned", "Puts first the facts that are likely wrong, matter most and teach the most "+
		"about the rest, with a random spot check now and then.", DefaultWeights(),
		func(_ struct{}, w Weights) (Orderer, error) { return w, nil })
}

// Check refuses weights that cannot score a fact: the weights and spot_every are at least 0, impact_floor lies between
// 0 and 1, and learn_scale is above 0, since the score divides by it.
func (w Weights) Check() error {
	for _, v := range []float64{w.Fix, w.Learn, w.Risk, float64(w.SpotEvery)} {
		if !(v >= 0) || math.IsInf(v, 1) {
			return errors.New("fix, learn, risk and spot_every must be 0 or more")
		}
	}
	if !(w.ImpactFloor >= 0 && w.ImpactFloor <= 1) {
		return errors.New("impact_floor must be between 0 and 1")
	}
	if !(w.LearnScale > 0) || math.IsInf(w.LearnScale, 1) {
		return errors.New("learn_scale must be above 0")
	}
	return nil
}

// Order is the learned order (Acquisition) with these weights.
func (w Weights) Order(model *Learner, rows []FactRow, page int) []Scored {
	return acquisition(model, rows, w, page)
}

// ChosenOrder is the review order the settings choose.
func ChosenOrder(ctx context.Context) (Orderer, error) {
	return orderers.Build(struct{}{}, kset.Algorithm(ctx, orderers.Name()), nil)
}

// Who is on the team: the people and agents who can read the namespace, as the access domain has them. This domain only
// keeps when it last saw each of them, and where.

// Member is somebody on the team. Role is the name of the role that lets them do most here, and Actions is all they may
// do. Sample says that they are made up with the sample data: a name on what it says they did, and in no list. For is
// the name of whom an agent works for, empty when nobody with a name added it.
type Member struct {
	ID, Name, Kind, Role string
	Actions              []string
	Sample               bool
	For                  string
}

// Can tells whether a member may take an action.
func (m Member) Can(action string) bool {
	return slices.Contains(m.Actions, action)
}

// Team knows who is on the team of a namespace.
type Team interface {
	Members(ctx context.Context, s scope.Scope) ([]Member, error)
}

// SetTeam sets who knows the team. Without it nobody is on it.
func (r *Review) SetTeam(t Team) {
	r.team = t
}

// Members lists the team by name.
func (r *Review) Members(ctx context.Context) ([]Member, error) {
	if r.team == nil {
		return nil, nil
	}
	ms, err := r.team.Members(ctx, r.st.Scope())
	slices.SortStableFunc(ms, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	return ms, err
}

// Member finds a member by name, case aside, nil when there is none.
func (r *Review) Member(ctx context.Context, name string) (*Member, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	ms, err := r.Members(ctx)
	i := slices.IndexFunc(ms, func(m Member) bool { return textutil.SameName(m.Name, name) })
	if err != nil || i < 0 {
		return nil, err
	}
	return &ms[i], nil
}

// Agents are the agents that did something here or may, by the name their work is under, each with how to call it: who
// it works for is part of that. One that used the sign-in of a person has the name of that person.
func (r *Review) Agents(ctx context.Context) (map[string]string, error) {
	ms, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.st.Rows(ctx, AgentChanges, store.Query{Cols: []string{"actor"}})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, x := range rows {
		n := store.Str(x, "actor")
		out[n] = n
	}
	delete(out, "agent")
	for _, m := range ms {
		_, did := out[m.Name]
		switch {
		case m.Kind == access.Agent && m.For != "":
			out[m.Name] = m.Name + ", for " + m.For
		case m.Kind == access.Agent:
			out[m.Name] = m.Name
		case did:
			out[m.Name] = "An agent, for " + m.Name
		}
	}
	return out, nil
}

// teamName is a member's name as the team writes it. The name of someone who is not on the team stays as it is given.
func (r *Review) teamName(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return name, err
	}
	return m.Name, nil
}

// onTeam is a member's name as the team writes it, and an error for someone who is not on the team.
func (r *Review) onTeam(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return "", cmp.Or(err, fault.Invalid("“%s” is not on the team", name))
	}
	return m.Name, nil
}

// Seen notes that a member is here now, looking at a screen.
func (r *Review) Seen(ctx context.Context, name, route string) error {
	cut := []rune(route)
	return r.upsert(ctx, presence, name,
		store.Row{"at": store.Now(), "route": string(cut[:min(len(cut), 200)])})
}

// Sighting is when and where a member was last seen.
type Sighting struct{ At, Route string }

// Sightings are the last sightings of everybody by name.
func (r *Review) Sightings(ctx context.Context) (map[string]Sighting, error) {
	rows, err := r.st.Rows(ctx, presence, store.Query{})
	out := make(map[string]Sighting, len(rows))
	for _, x := range rows {
		out[store.Str(x, "name")] = Sighting{At: store.Str(x, "at"), Route: store.Str(x, "route")}
	}
	return out, err
}
