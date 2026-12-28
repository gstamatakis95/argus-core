// The work queue (team.work_queue): everything nobody has reviewed yet, most worth a person's minute first.
//
// score = 100 x (0.45 x uncertainty + 0.25 x impact + 0.30 x risk). Uncertainty is one minus the agents'
// confidence, impact is how much hangs on the item, on a log scale, risk adds up known trouble. With the active
// order (the default) facts are then re-scored by the learner. The classic order keeps the fixed formula.

package review

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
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
}

// QueueDetail is what a queue item is about. The field of its kind is set, classes and properties are elements.
type QueueDetail struct {
	Fact    *factview.Cited `json:"fact,omitempty"`
	Entity  *QueueEntity    `json:"entity,omitempty"`
	Element *QueueElement   `json:"element,omitempty"`
}

// QueueEntity is an entity in the queue, with how many facts it has.
type QueueEntity struct {
	factview.Entity
	Facts   int      `json:"facts"`
	Aliases []string `json:"aliases"`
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
}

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
	dup     map[string]*factview.Entity
	opConf  map[string]float64
	inst    map[string]int
	nfacts  map[string]int
	biggest float64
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
		open: map[string]map[string]bool{}, dup: map[string]*factview.Entity{}, opConf: map[string]float64{},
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

// addFacts adds the unreviewed live facts.
func (b *queueBuild) addFacts(d *queueData) {
	for _, a := range d.live {
		if b.v.ReviewTag(a) != "UNREVIEWED" {
			continue
		}
		id := store.Str(a, "id")
		s := b.v.Resolve(store.Str(a, "subject_id"))
		conf := confOf(a)
		deg := d.degree[store.Str(a, "subject_id")]
		risk, why := factRisk(a, d, conf)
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
		b.add(&QueueItem{Kind: "fact", ID: id, Reasons: why, fact: a, classID: cls, clash: d.clash[id]}, cls,
			1-conf, impact, risk)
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
	} else if loose.Present(store.Map(a, "features")["violations"]) {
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

// addEntities adds the unreviewed active entities.
func (b *queueBuild) addEntities(d *queueData) {
	for _, id := range b.v.order {
		e := b.v.Entities[id]
		if store.Str(e, "status") != "active" || b.v.ReviewTag(e) != "UNREVIEWED" {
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
		shown := &QueueEntity{Entity: *b.v.Entity(e), Facts: deg,
			Aliases: append([]string{}, store.Strings(e, "aliases")...)}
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
		if b.q.Kind == "" || it.Kind == b.q.Kind {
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
	var ids []string
	for _, it := range res.Items {
		if it.Kind == "fact" {
			ids = append(ids, it.ID)
		}
	}
	ev := map[string][]factview.Evidence{}
	if r.graph != nil && len(ids) > 0 {
		var err error
		if ev, err = r.graph.Evidence(ctx, ids); err != nil {
			return nil, err
		}
	}
	for _, it := range res.Items {
		if it.Kind == "fact" {
			fact := b.v.Fact(it.fact).Cite(ev[it.ID])
			it.Detail.Fact = &fact
		}
	}
	for _, it := range items {
		if it.Kind == "fact" {
			res.WrongLeft += 1 - confOf(it.fact)
		}
	}
	return res, nil
}
