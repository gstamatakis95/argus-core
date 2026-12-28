// Quality (team.quality): how much of the graph people looked at, what they decided about the agents' facts by
// how sure the agents were, precision per property, the review work per day, the gaps (no definition, no owner,
// unused) and the conflicts.

package review

import (
	"context"
	"sort"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// qualityBuild is the state of one quality read.
type qualityBuild struct {
	v        *view
	own      map[string]string
	all      []store.Row
	live     []store.Row
	active   []store.Row
	withFact map[string]bool
}

// Quality is the quality report.
func (r *Review) Quality(ctx context.Context) (map[string]any, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	b := &qualityBuild{v: v, withFact: map[string]bool{}}
	if b.own, err = r.OwnerMap(ctx, v.o); err != nil {
		return nil, err
	}
	if b.all, b.live, err = r.liveFacts(ctx); err != nil {
		return nil, err
	}
	for _, id := range v.order {
		if e := v.Entities[id]; store.Str(e, "status") == "active" {
			b.active = append(b.active, e)
		}
	}
	bands, props, kept, wrong := b.verdicts()
	through, err := r.throughput(ctx)
	if err != nil {
		return nil, err
	}
	con, err := r.Conflicts(ctx)
	if err != nil {
		return nil, err
	}
	head, err := r.headline(ctx, b, kept, wrong, con["total"])
	if err != nil {
		return nil, err
	}
	conflicts := map[string]any{}
	for k, n := range con {
		if k != "total" {
			conflicts[k] = n
		}
	}
	return map[string]any{"headline": head, "classes": b.classes(), "bands": bands, "properties": props,
		"throughput": through, "gaps": b.gaps(), "conflicts": conflicts}, nil
}

// classes counts the entities and facts of every active class by review tag, busiest first.
func (b *qualityBuild) classes() []any {
	per := map[string][2]map[string]int{}
	cnt := func(c string) [2]map[string]int {
		if _, ok := per[c]; !ok {
			per[c] = [2]map[string]int{{}, {}}
		}
		return per[c]
	}
	for _, e := range b.active {
		cnt(store.Str(e, "class_id"))[0][b.v.ReviewTag(e)]++
	}
	for _, a := range b.live {
		for _, x := range []string{store.Str(a, "subject_id"), store.Str(a, "object_id")} {
			if x != "" {
				b.withFact[x] = true
			}
		}
		if s := b.v.Resolve(store.Str(a, "subject_id")); s != nil {
			cnt(store.Str(s, "class_id"))[1][b.v.ReviewTag(a)]++
		}
	}
	sum := func(m map[string]int) int {
		n := 0
		for _, x := range m {
			n += x
		}
		return n
	}
	cs := b.v.o.ActiveClasses()
	sort.SliceStable(cs, func(i, j int) bool {
		pi, pj := cnt(cs[i].ID), cnt(cs[j].ID)
		return sum(pi[0])+sum(pi[1]) > sum(pj[0])+sum(pj[1])
	})
	out := []any{}
	for _, c := range cs {
		p := cnt(c.ID)
		var owner any
		if w := b.own[c.ID]; w != "" {
			owner = w
		}
		out = append(out, map[string]any{"id": c.ID, "label": c.Label, "owner": owner, "entities": p[0],
			"facts": p[1], "review": elementTag(b.v.Tags, c.ID, c.Origin)})
	}
	return out
}

// elementTag is the review tag of a class or property: its tag, else REVIEWED for what a person or the seed made.
func elementTag(tags map[string]string, id, origin string) string {
	if t := tags[id]; t != "" {
		return t
	}
	if origin == "human" || origin == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// band counts the facts of a confidence band or a property by what people decided.
type band struct{ total, kept, wrong, unreviewed int }

// count adds one fact with its tag.
func (x *band) count(tag string) {
	x.total++
	switch tag {
	case "ACCEPTED":
		x.kept++
	case "REJECTED":
		x.wrong++
	default:
		x.unreviewed++
	}
}

// verdicts bins the agents' facts by confidence with what people decided, and sums it per property.
func (b *qualityBuild) verdicts() ([]any, []any, int, int) {
	bands := make([]band, 7)
	byProp := map[string]*band{}
	var order []string
	for _, a := range b.all {
		s := store.Str(a, "status")
		if store.Str(a, "origin") != "agent" || s == "superseded" || s == "retracted" {
			continue
		}
		tag := b.v.ReviewTag(a)
		k := max(0, min(6, int(confOf(a)*10)-3))
		pid := store.Str(a, "property_id")
		if byProp[pid] == nil {
			byProp[pid] = &band{}
			order = append(order, pid)
		}
		bands[k].count(tag)
		byProp[pid].count(tag)
	}
	outB := []any{}
	kept, wrong := 0, 0
	for i, x := range bands {
		kept, wrong = kept+x.kept, wrong+x.wrong
		outB = append(outB, map[string]any{"lo": float64(i+3) / 10, "hi": float64(i+4) / 10, "total": x.total,
			"kept": x.kept, "wrong": x.wrong, "unreviewed": x.unreviewed})
	}
	props := make([]map[string]any, 0, len(order))
	for _, pid := range order {
		c := byProp[pid]
		label := pid
		if p, ok := b.v.o.Properties[pid]; ok {
			label = p.Label
		}
		var prec any
		if c.kept+c.wrong > 0 {
			prec = basic.Round(float64(c.kept)/float64(c.kept+c.wrong), 2)
		}
		props = append(props, map[string]any{"id": pid, "label": label, "kept": c.kept, "wrong": c.wrong,
			"unreviewed": c.unreviewed, "precision": prec})
	}
	sort.SliceStable(props, func(i, j int) bool {
		pi, iok := props[i]["precision"].(float64)
		pj, jok := props[j]["precision"].(float64)
		if iok != jok {
			return iok
		}
		if iok && pi != pj {
			return pi < pj
		}
		return props[i]["wrong"].(int) > props[j]["wrong"].(int)
	})
	outP := []any{}
	for _, p := range props[:min(12, len(props))] {
		outP = append(outP, p)
	}
	return outB, outP, kept, wrong
}

// throughput counts the review work per person and day over the last fortnight (from the review tags).
func (r *Review) throughput(ctx context.Context) (map[string]any, error) {
	now := time.Now().UTC()
	days := make([]string, 14)
	for i := range 14 {
		days[13-i] = now.AddDate(0, 0, -i).Format("2006-01-02")
	}
	tags, err := r.st.Rows(ctx, ReviewTags, store.Query{Where: expr.Ge("at", days[0])})
	if err != nil {
		return nil, err
	}
	work := map[string]map[string]int{}
	total := map[string]int{}
	for _, d := range days {
		work[d] = map[string]int{}
	}
	for _, t := range tags {
		if store.Str(t, "target_kind") == "fact" && store.Str(t, "tag") != "REVIEWED" &&
			store.Str(t, "tag") != "UNREVIEWED" {
			continue
		}
		who, at := store.Str(t, "by"), store.Str(t, "at")
		if who == "" || len(at) < 10 || work[at[:10]] == nil {
			continue
		}
		work[at[:10]][who]++
		total[who]++
	}
	people := make([]string, 0, len(total))
	for p := range total {
		people = append(people, p)
	}
	sort.Slice(people, func(i, j int) bool {
		if total[people[i]] != total[people[j]] {
			return total[people[i]] > total[people[j]]
		}
		return people[i] < people[j]
	})
	counts := map[string]any{}
	for _, d := range days {
		counts[d] = work[d]
	}
	return map[string]any{"days": days, "people": people[:min(6, len(people))], "counts": counts}, nil
}

// els lists elements as id and label, by label, at most 40.
func els[T interface {
	*registry.ClassDef | *registry.PropertyDef
}](xs []T, id, label func(T) string) []any {
	sort.SliceStable(xs, func(i, j int) bool { return label(xs[i]) < label(xs[j]) })
	out := []any{}
	for _, x := range xs[:min(40, len(xs))] {
		out = append(out, map[string]any{"id": id(x), "label": label(x)})
	}
	return out
}

// gaps lists what is missing: definitions, owners, uses, facts and sources.
func (b *qualityBuild) gaps() []any {
	o := b.v.o
	cid := func(c *registry.ClassDef) string { return c.ID }
	clab := func(c *registry.ClassDef) string { return c.Label }
	pid := func(p *registry.PropertyDef) string { return p.ID }
	plab := func(p *registry.PropertyDef) string { return p.Label }
	inst := map[string]int{}
	for _, e := range b.active {
		inst[store.Str(e, "class_id")]++
	}
	used := map[string]bool{}
	for _, a := range b.live {
		used[store.Str(a, "property_id")] = true
	}
	var noDef, noOwner, empty []*registry.ClassDef
	for _, c := range o.ActiveClasses() {
		if c.Definition == "" {
			noDef = append(noDef, c)
		}
		if b.own[c.ID] == "" {
			noOwner = append(noOwner, c)
		}
		n := inst[c.ID]
		for _, d := range o.Descendants(c.ID) {
			n += inst[d]
		}
		if n == 0 {
			empty = append(empty, c)
		}
	}
	var pNoDef, unused []*registry.PropertyDef
	for _, p := range o.ActiveProperties("") {
		if p.Definition == "" {
			pNoDef = append(pNoDef, p)
		}
		if !used[p.ID] {
			unused = append(unused, p)
		}
	}
	return b.gapRows(els(noDef, cid, clab), els(pNoDef, pid, plab), els(noOwner, cid, clab), els(empty, cid, clab),
		els(unused, pid, plab))
}

// gapRows assembles the gap list.
func (b *qualityBuild) gapRows(noDef, pNoDef, noOwner, empty, unused []any) []any {
	var noFacts []any
	n := 0
	for _, e := range b.active {
		if !b.withFact[store.Str(e, "id")] {
			n++
			if len(noFacts) < 40 {
				noFacts = append(noFacts, map[string]any{"id": e["id"], "label": e["name"]})
			}
		}
	}
	if noFacts == nil {
		noFacts = []any{}
	}
	g := func(key, label string, items []any, to string) map[string]any {
		return map[string]any{"key": key, "label": label, "n": len(items), "items": items, "to": to}
	}
	ents := g("entity_no_facts", "Entities with no facts", noFacts, "#/entities?sort=facts")
	ents["n"] = n
	return []any{
		g("class_no_definition", "Classes without a definition", noDef, "#/glossary?missing=1"),
		g("property_no_definition", "Properties without a definition", pNoDef, "#/glossary?missing=1&kind=property"),
		g("class_no_owner", "Classes nobody owns", noOwner, "#/people"),
		g("class_empty", "Classes with no entities", empty, "#/ontology"),
		g("property_unused", "Properties with no facts", unused, "#/ontology"),
		ents,
	}
}

// defined counts the active elements with a definition, and the classes someone owns.
func (b *qualityBuild) defined(cs []*registry.ClassDef, ps []*registry.PropertyDef) (defs, owned int) {
	for _, c := range cs {
		if c.Definition != "" {
			defs++
		}
		if b.own[c.ID] != "" {
			owned++
		}
	}
	for _, p := range ps {
		if p.Definition != "" {
			defs++
		}
	}
	return defs, owned
}

// headline is the report's first line of numbers.
func (r *Review) headline(ctx context.Context, b *qualityBuild, kept, wrong, conflicts int) (map[string]any, error) {
	o := b.v.o
	looked, entLooked := 0, 0
	var confs []float64
	for _, a := range b.live {
		if b.v.ReviewTag(a) != "UNREVIEWED" {
			looked++
		}
		if store.Str(a, "origin") == "agent" && a["confidence"] != nil {
			confs = append(confs, store.Float(a, "confidence"))
		}
	}
	for _, e := range b.active {
		if b.v.ReviewTag(e) != "UNREVIEWED" {
			entLooked++
		}
	}
	sort.Float64s(confs)
	var prec, median any
	if kept+wrong > 0 {
		prec = basic.Round(float64(kept)/float64(kept+wrong), 3)
	}
	if len(confs) > 0 {
		median = confs[len(confs)/2]
	}
	cs, ps := o.ActiveClasses(), o.ActiveProperties("")
	defs, owned := b.defined(cs, ps)
	talks, err := r.openThreads(ctx)
	if err != nil {
		return nil, err
	}
	props, err := r.st.Count(ctx, Proposals, InState(StateOpen))
	if err != nil {
		return nil, err
	}
	return map[string]any{"facts": len(b.live), "facts_looked_at": looked, "entities": len(b.active),
		"entities_looked_at": entLooked, "checked": kept + wrong, "precision": prec, "median_confidence": median,
		"definitions": []any{defs, len(cs) + len(ps)}, "owned": []any{owned, len(cs)}, "conflicts": conflicts,
		"open_discussions": talks, "open_proposals": props}, nil
}

// openThreads counts the discussions not resolved.
func (r *Review) openThreads(ctx context.Context) (int, error) {
	rows, err := r.st.Rows(ctx, Comments, store.Query{Where: expr.Eq("resolved", false)})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range rows {
		if store.Str(c, "id") == store.Str(c, "thread_id") {
			n++
		}
	}
	return n, nil
}

// qualityMetrics flattens the headline of a quality report into numbers.
func qualityMetrics(q map[string]any) map[string]float64 {
	out := map[string]float64{}
	h, _ := q["headline"].(map[string]any)
	for k, v := range h {
		switch x := v.(type) {
		case int:
			out[k] = float64(x)
		case float64:
			out[k] = x
		case []any:
			if len(x) == 2 {
				out[k], out[k+"_total"] = float64(x[0].(int)), float64(x[1].(int))
			}
		}
	}
	return out
}
