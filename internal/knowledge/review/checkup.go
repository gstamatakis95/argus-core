// The checkup compares the design of the ontology with the facts that are filed under it. It counts, asks no model and
// changes nothing. Every problem says how many facts or entities speak for it, shows a few of them and carries the
// change that would settle it. A person applies that change like any other edit, or sets the problem aside.
//
// The second half of this file says which facts need a fresh look, because nothing confirmed them for longer than
// their property says a value stays good.

package review

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Problem kinds.
const (
	twoKinds     = "two_kinds"     // the entities of a class fall into two groups that share next to no property
	oneValue     = "one_value"     // a property that may hold many values never holds two at a time
	shortList    = "short_list"    // a text property has a few values that come back all the time
	narrower     = "narrower"      // a property nearly always starts from or points to one subclass
	wider        = "wider"         // facts wait because a property does not reach the class they need
	missingValue = "missing_value" // facts wait because a value is not on the list of allowed ones
	leaving      = "leaving"       // something that is being phased out can go
)

// How much has to speak for a problem before it is shown.
const (
	enough     = 10   // facts, subjects or entities on each side
	nearlyAll  = 0.95 // the share that has to agree
	eachHalf   = 0.9  // the share that has to agree among the older and among the newer half
	fewWaiting = 5    // facts that wait for one class
	sameValue  = 3    // facts that wait for one value
	seenTwice  = 5    // subjects of whom more than one source spoke, before one value at a time means anything
	manyFacts  = 20   // facts before a text property can turn out to be a list
	shortest   = 10   // values that a list has at most
	repeated   = 5    // times that a value of a list comes back on average
	valueRunes = 40   // characters of a value that can be on a list
	shared     = 0.8  // a property that this share of a class has says nothing about its kinds
	rare       = 0.1  // a property that a smaller share has says nothing either
	mixed      = 0.1  // the share of entities that may have two properties before those belong together
	fewShown   = 4    // examples of each problem
)

// asideRule is the kind of rule that remembers which problems a person set aside.
const asideRule = "checkup_aside"

// Problem is one thing about the design of the ontology that the facts speak against. Of is how many were looked at
// and Count how many of those speak for it. Ops is the change that settles it, empty when a person has to choose.
type Problem struct {
	Key      string        `json:"key"`
	Kind     string        `json:"kind"`
	Element  string        `json:"element"` // class or property
	ID       string        `json:"id"`
	Label    string        `json:"label"`
	Title    string        `json:"title"`
	Why      string        `json:"why"`
	Fix      string        `json:"fix"`
	Count    int           `json:"count"`
	Of       int           `json:"of"`
	Examples []Example     `json:"examples"`
	Ops      []registry.Op `json:"ops"`
	Parts    []Part        `json:"parts,omitempty"`
}

// Example is a fact or an entity that shows a problem.
type Example struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Part is one of the two kinds that a class seems to hold: the properties that only it uses, and its entities.
type Part struct {
	Takes   []string `json:"takes"`
	Labels  []string `json:"labels"`
	Members []string `json:"members"`
}

// Aside is a problem that a person set aside, with the rule that remembers it.
type Aside struct {
	RuleID string `json:"rule_id"`
	Key    string `json:"key"`
	Title  string `json:"title"`
	By     string `json:"by"`
}

// CheckupReport is what the checkup found, the problems with the most behind them first.
type CheckupReport struct {
	Items      []*Problem `json:"items"`
	Aside      []Aside    `json:"aside"`
	Facts      int        `json:"facts"`
	Entities   int        `json:"entities"`
	Classes    int        `json:"classes"`
	Properties int        `json:"properties"`
}

// checkup is the state of one run.
type checkup struct {
	ctx   context.Context
	v     *view
	facts map[string][]store.Row // the facts in use, by property
	held  map[string][]store.Row // the facts that wait, by property
	ended map[string]bool        // subject and property pairs that had another value before
	nev   map[string]int
	in    map[string][]string // the entities of each class itself, not of those below it
	out   []*Problem
}

// Checkup looks for problems in the design of the ontology.
func (r *Review) Checkup(ctx context.Context) (_ *CheckupReport, err error) {
	ctx, done := telemetry.Work(ctx, "review", "checkup")
	defer func() { done(err) }()
	c, all, err := r.startCheckup(r.bound(ctx))
	if err != nil {
		return nil, err
	}
	cs, ps := c.v.o.ActiveClasses(), c.v.o.ActiveProperties("")
	for _, x := range cs {
		c.kinds(x)
		c.gone(x.ID)
	}
	for _, p := range ps {
		c.single(p)
		c.list(p)
		c.ends(p)
		c.values(p)
		c.gone(p.ID)
	}
	out := &CheckupReport{Items: []*Problem{}, Facts: all, Classes: len(cs), Properties: len(ps)}
	for _, ids := range c.in {
		out.Entities += len(ids)
	}
	aside, err := r.asides(ctx)
	if err != nil {
		return nil, err
	}
	out.Aside = basic.OrEmpty(slices.Collect(maps.Values(aside)))
	slices.SortFunc(out.Aside, func(a, b Aside) int { return cmp.Compare(a.Title, b.Title) })
	for _, p := range c.out {
		if _, gone := aside[p.Key]; !gone {
			out.Items = append(out.Items, p)
		}
	}
	slices.SortStableFunc(out.Items, func(a, b *Problem) int { return cmp.Compare(b.Count, a.Count) })
	return out, nil
}

// startCheckup reads what the checkup counts, and how many facts that is.
func (r *Review) startCheckup(ctx context.Context) (*checkup, int, error) {
	v, err := r.look(ctx)
	if err != nil {
		return nil, 0, err
	}
	all, rows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, 0, err
	}
	c := &checkup{ctx: ctx, v: v, facts: map[string][]store.Row{}, held: map[string][]store.Row{},
		ended: map[string]bool{}, in: map[string][]string{}}
	if r.graph != nil {
		if c.nev, err = r.graph.EvidenceCounts(ctx); err != nil {
			return nil, 0, err
		}
	}
	for _, a := range all {
		if store.Str(a, "status") == "superseded" {
			c.ended[about(a)] = true
		}
	}
	n := 0
	for _, a := range rows {
		if store.Str(a, "assertion_status") != "asserted" || v.Aside(a) {
			continue
		}
		n++
		p := store.Str(a, "property_id")
		if store.Str(a, "status") == "pending" {
			c.held[p] = append(c.held[p], a)
		} else {
			c.facts[p] = append(c.facts[p], a)
		}
	}
	for _, id := range v.order {
		if e := v.Entities[id]; store.Str(e, "status") == "active" {
			k := store.Str(e, "class_id")
			c.in[k] = append(c.in[k], id)
		}
	}
	return c, n, nil
}

// about names the subject and the property of a fact.
func about(a store.Row) string {
	return store.Str(a, "subject_id") + "\x00" + store.Str(a, "property_id")
}

// add keeps a problem. detail tells two problems of one kind apart that one element can have.
func (c *checkup) add(p *Problem, detail string) {
	p.Element, p.Label, _ = elementOf(c.v.o, p.ID)
	p.Key = strings.Join([]string{p.Kind, p.ID, detail}, ":")
	p.Ops, p.Examples = basic.OrEmpty(p.Ops), basic.OrEmpty(p.Examples)
	c.out = append(c.out, p)
}

// shown are a few facts as a person reads them.
func (c *checkup) shown(rows []store.Row) []Example {
	var out []Example
	for _, a := range rows[:min(len(rows), fewShown)] {
		f := c.v.Fact(a)
		out = append(out, Example{Kind: "fact", ID: f.ID,
			Text: fmt.Sprintf("%s, %s, %s", cmp.Or(f.SubjectName(), "?"), f.Property.Label, basic.Show(f.Says()))})
	}
	return out
}

// inWords lists names in a sentence.
func inWords(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "“" + n + "”"
	}
	if n := len(out); n > 1 {
		return strings.Join(out[:n-1], ", ") + " and " + out[n-1]
	}
	return strings.Join(out, "")
}

// steady tells whether enough of a list agree, in all of it and in its older and newer half. What holds only lately, or
// held only at first, is a change and no rule.
func steady(agrees []bool) bool {
	half := len(agrees) / 2
	return len(agrees) >= enough && share(agrees) >= nearlyAll && share(agrees[:half]) >= eachHalf &&
		share(agrees[half:]) >= eachHalf
}

// share is the part of a list that agrees.
func share(agrees []bool) float64 {
	return float64(yes(agrees)) / float64(max(len(agrees), 1))
}

// yes counts those that agree.
func yes(agrees []bool) int {
	n := 0
	for _, x := range agrees {
		if x {
			n++
		}
	}
	return n
}

// kinds finds a class whose entities fall into two groups that use different properties.
func (c *checkup) kinds(x *registry.ClassDef) {
	uses := c.used(x.ID)
	if len(uses) < 2*enough {
		return
	}
	count, both := map[string]int{}, map[[2]string]int{}
	for _, props := range uses {
		for i, p := range props {
			count[p]++
			for _, q := range props[i+1:] {
				both[[2]string{p, q}]++
			}
		}
	}
	telling := slices.DeleteFunc(basic.SortedKeys(count), func(p string) bool {
		part := float64(count[p]) / float64(len(uses))
		return part >= shared || part < rare
	})
	g := newSets(telling)
	for i, p := range telling {
		for _, q := range telling[i+1:] {
			if float64(both[[2]string{p, q}]) > mixed*float64(min(count[p], count[q])) {
				g.join(p, q)
			}
		}
	}
	c.twoOf(x, uses, g.groups(telling))
}

// used are the properties that each entity of a class itself has, sorted. An entity without any is left out.
func (c *checkup) used(class string) map[string][]string {
	mine := basic.SetOf(c.in[class])
	out := map[string][]string{}
	for _, p := range c.v.o.ActiveProperties("") {
		if !c.v.o.IsA(class, p.Domain) {
			continue
		}
		for _, a := range c.facts[p.ID] {
			if s := store.Str(a, "subject_id"); mine[s] && !slices.Contains(out[s], p.ID) {
				out[s] = append(out[s], p.ID)
			}
		}
	}
	for _, props := range out {
		slices.Sort(props)
	}
	return out
}

// inBoth counts what is in both lists.
func inBoth(a, b []string) int {
	n := 0
	for _, x := range a {
		if slices.Contains(b, x) {
			n++
		}
	}
	return n
}

// twoOf keeps the problem when two groups of properties divide the entities of a class nearly cleanly.
func (c *checkup) twoOf(x *registry.ClassDef, uses map[string][]string, groups [][]string) {
	if len(groups) != 2 {
		return
	}
	parts := []Part{{Members: []string{}}, {Members: []string{}}}
	clean, of := 0, 0
	for _, id := range c.in[x.ID] {
		a, b := inBoth(uses[id], groups[0]), inBoth(uses[id], groups[1])
		if a+b == 0 {
			continue
		}
		of++
		if a == 0 || b == 0 {
			clean++
		}
		side := 0
		if b > a {
			side = 1
		}
		parts[side].Members = append(parts[side].Members, id)
	}
	if len(parts[0].Members) < enough || len(parts[1].Members) < enough || float64(clean) < nearlyAll*float64(of) {
		return
	}
	var shown []Example
	for i, g := range groups {
		for _, p := range g {
			parts[i].Labels = append(parts[i].Labels, c.v.o.LabelOf(p))
			if c.v.o.Properties[p].Domain == x.ID {
				parts[i].Takes = append(parts[i].Takes, p)
			}
		}
		parts[i].Takes = basic.OrEmpty(parts[i].Takes)
		for _, id := range parts[i].Members[:min(2, len(parts[i].Members))] {
			shown = append(shown, Example{Kind: "entity", ID: id, Text: store.Str(c.v.Entities[id], "name")})
		}
	}
	c.add(&Problem{Kind: twoKinds, ID: x.ID, Count: clean, Of: of, Examples: shown, Parts: parts,
		Title: fmt.Sprintf("“%s” holds two kinds of things", x.Label),
		Why: fmt.Sprintf("%d of them have %s and %d have %s. %s", len(parts[0].Members),
			inWords(parts[0].Labels), len(parts[1].Members), inWords(parts[1].Labels), withBoth(of-clean)),
		Fix: "Split it in two and give each part a name."}, "")
}

// withBoth says how many have properties of both groups.
func withBoth(n int) string {
	if n == 0 {
		return "None has some of both."
	}
	return fmt.Sprintf("Only %d with some of both.", n)
}

// single finds a property that may hold many values and never holds two at a time.
func (c *checkup) single(p *registry.PropertyDef) {
	if p.Cardinality != "many" {
		return
	}
	var by groups
	for _, a := range c.facts[p.ID] {
		by.add(store.Str(a, "subject_id"), a)
	}
	if len(by.order) < enough || len(by.differing(valueKey)) > 0 {
		return
	}
	told := 0
	for _, s := range by.order {
		if rows := by.by[s]; len(rows) > 1 || c.ended[about(rows[0])] || c.nev[store.Str(rows[0], "id")] > 1 {
			told++
		}
	}
	if told < seenTwice {
		return
	}
	c.add(&Problem{Kind: oneValue, ID: p.ID, Count: len(by.order), Of: len(by.order),
		Examples: c.shown(c.facts[p.ID]), Title: fmt.Sprintf("“%s” only ever has one value at a time", p.Label),
		Why: fmt.Sprintf("None of the %d that have it has two values at once, and more than one source spoke of %d "+
			"of them.", len(by.order), told),
		Fix: "Say that it holds one value. A new value then replaces the old one, and two at once are a conflict.",
		Ops: []registry.Op{{"op": "set_cardinality", "target": p.ID, "cardinality": "one"}}}, "")
}

// list finds a text property whose values are a short list.
func (c *checkup) list(p *registry.PropertyDef) {
	rows := c.facts[p.ID]
	if p.Kind != "data" || p.Range != "string" || len(rows) < manyFacts {
		return
	}
	names, n := map[string]string{}, map[string]int{}
	for _, a := range rows {
		text := basic.Show(knowledge.FactValue(a))
		key := textutil.ValueKey(text)
		if key == "" || utf8.RuneCountInString(text) > valueRunes {
			return
		}
		if names[key] == "" {
			names[key] = text
		}
		n[key]++
	}
	if len(n) < 2 || len(n) > shortest || len(rows) < repeated*len(n) {
		return
	}
	keys := basic.SortedKeys(n)
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(n[b], n[a]) })
	values := make([]string, len(keys))
	for i, k := range keys {
		values[i] = names[k]
	}
	c.add(&Problem{Kind: shortList, ID: p.ID, Count: len(rows), Of: len(rows), Examples: c.shown(rows),
		Title: fmt.Sprintf("“%s” is a list of %d values", p.Label, len(values)),
		Why:   fmt.Sprintf("Its %d facts say nothing but %s.", len(rows), inWords(values)),
		Fix:   "Allow only these values. Any other one then waits for a person.",
		Ops: []registry.Op{{"op": "set_domain_range", "target": p.ID, "range": "enum",
			"enum_values": basic.Anys(values)}}}, "")
}

// ends looks at the class that a property starts from, and at the one a link points to.
func (c *checkup) ends(p *registry.PropertyDef) {
	c.end(p, "domain", "subject_id", p.Domain)
	if p.Kind == "object" {
		c.end(p, "range", "object_id", p.Range)
	}
}

// end finds out whether one end of a property is set too high or too low in the tree of classes.
func (c *checkup) end(p *registry.PropertyDef, field, col, class string) {
	verb, do := "starts from", "start from"
	if field == "range" {
		verb, do = "points to", "point to"
	}
	at := func(a store.Row) string { return store.Str(c.v.Resolve(store.Str(a, col)), "class_id") }
	if need, rows := c.reach(p, class, at); need != "" {
		label := c.v.o.LabelOf(need)
		c.add(&Problem{Kind: wider, ID: p.ID, Count: len(rows), Of: len(rows) + len(c.facts[p.ID]),
			Examples: c.shown(rows),
			Title:    fmt.Sprintf("“%s” %s too few classes", p.Label, verb),
			Why: fmt.Sprintf("%d facts wait, because it %s “%s” and what they are about is no such thing.",
				len(rows), verb, c.v.o.LabelOf(class)),
			Fix: fmt.Sprintf("Let it %s “%s”. The facts that wait then count.", do, label),
			Ops: []registry.Op{{"op": "set_domain_range", "target": p.ID, field: need}}}, field+":"+need)
		return
	}
	to, out := c.below(p, class, at)
	if to == "" {
		return
	}
	n, label := len(c.facts[p.ID]), c.v.o.LabelOf(to)
	why := fmt.Sprintf("%d of its %d facts do, although “%s” has other things as well.", n-len(out), n,
		c.v.o.LabelOf(class))
	fix := fmt.Sprintf("Set it to “%s”, so that a fact about anything else waits for a person.", label)
	shown := c.shown(c.facts[p.ID])
	if len(out) > 0 {
		fix += fmt.Sprintf(" %d facts that are there would wait too.", len(out))
		shown = c.shown(out)
	}
	c.add(&Problem{Kind: narrower, ID: p.ID, Count: n - len(out), Of: n, Examples: shown,
		Title: fmt.Sprintf("“%s” %s “%s”", p.Label, verb, label), Why: why, Fix: fix,
		Ops: []registry.Op{{"op": "set_domain_range", "target": p.ID, field: to}}}, field+":"+to)
}

// reach is the class that an end of a property would need for the facts that wait on it, with those facts.
func (c *checkup) reach(p *registry.PropertyDef, class string, at func(store.Row) string) (string, []store.Row) {
	var rows []store.Row
	need := []string{class}
	for _, a := range c.held[p.ID] {
		if k := at(a); k != "" && !c.v.o.IsA(k, class) {
			rows, need = append(rows, a), append(need, k)
		}
	}
	if len(rows) < fewWaiting {
		return "", nil
	}
	return c.v.o.LCA(need), rows
}

// below is the lowest class that nearly every fact of a property has at one end, with the facts that do not. It is
// empty when the end is right as it is, or when there is hardly anything else that the facts could have been about.
func (c *checkup) below(p *registry.PropertyDef, class string, at func(store.Row) string) (string, []store.Row) {
	rows, best := c.facts[p.ID], ""
	if len(rows) < enough || len(c.held[p.ID]) >= fewWaiting {
		return "", nil
	}
	for next := class; next != ""; {
		from := next
		next = ""
		for _, ch := range c.v.o.Children(from) {
			agrees := make([]bool, len(rows))
			for i, a := range rows {
				agrees[i] = c.v.o.IsA(at(a), ch)
			}
			if steady(agrees) && c.others(class, ch) >= fewWaiting {
				best, next = ch, ch
			}
		}
	}
	if best == "" {
		return "", nil
	}
	return best, slices.DeleteFunc(slices.Clone(rows), func(a store.Row) bool { return c.v.o.IsA(at(a), best) })
}

// others counts the entities of a class that are not in a class below it.
func (c *checkup) others(class, but string) int {
	n := 0
	for k, ids := range c.in {
		if c.v.o.IsA(k, class) && !c.v.o.IsA(k, but) {
			n += len(ids)
		}
	}
	return n
}

// values finds values that facts wait for because the property does not allow them.
func (c *checkup) values(p *registry.PropertyDef) {
	if p.Range != "enum" || len(p.EnumValues) == 0 {
		return
	}
	by, names := map[string][]store.Row{}, map[string]string{}
	for _, a := range c.held[p.ID] {
		text := basic.Show(knowledge.FactValue(a))
		if key := textutil.ValueKey(text); key != "" && !registry.Allows("enum", p.EnumValues, text) {
			by[key] = append(by[key], a)
			names[key] = cmp.Or(names[key], text)
		}
	}
	for _, key := range basic.SortedKeys(by) {
		rows := by[key]
		if len(rows) < sameValue {
			continue
		}
		c.add(&Problem{Kind: missingValue, ID: p.ID, Count: len(rows), Of: len(rows) + len(c.facts[p.ID]),
			Examples: c.shown(rows), Title: fmt.Sprintf("“%s” does not allow “%s”", p.Label, names[key]),
			Why: fmt.Sprintf("%d facts say it and wait.", len(rows)), Fix: "Add it to the allowed values.",
			Ops: []registry.Op{{"op": "set_domain_range", "target": p.ID,
				"enum_values": basic.Anys(append(slices.Clone(p.EnumValues), names[key]))}}}, key)
	}
}

// gone finds something that is being phased out and can go: its day has come, or nothing uses it any more.
func (c *checkup) gone(id string) {
	l := c.v.o.Leaving(id)
	if l == nil {
		return
	}
	left := len(c.facts[id]) + len(c.held[id]) + len(c.in[id])
	late := l.Until != "" && l.Until <= dayOf(store.NowOf(c.ctx))
	if left > 0 && !late {
		return
	}
	label, to := c.v.o.LabelOf(id), c.v.o.Successor(id)
	why, fix := "Nothing is filed under it any more.", "Retire it."
	ops := []registry.Op{{"op": "deprecate", "target": id}}
	if left > 0 {
		why = fmt.Sprintf("It was to be gone by %s, and %d are still filed under it.", l.Until, left)
		fix, ops = "Move what is left, or give it more time.", nil
	}
	if to != "" {
		fix = fmt.Sprintf("Merge it into “%s”, with everything that is filed under it.", c.v.o.LabelOf(to))
		ops = []registry.Op{{"op": "merge", "source": id, "target": to}}
	}
	if c.stillJoined(id) && to == "" {
		fix, ops = "Move the properties that start from it or point to it, then retire it.", nil
	}
	c.add(&Problem{Kind: leaving, ID: id, Count: left, Of: left, Examples: c.shown(c.facts[id]), Why: why, Fix: fix,
		Ops: ops, Title: fmt.Sprintf("“%s” can go", label)}, l.Until)
}

// stillJoined tells whether a class is an end of a property, which keeps it from being retired.
func (c *checkup) stillJoined(id string) bool {
	return slices.ContainsFunc(c.v.o.ActiveProperties(""), func(p *registry.PropertyDef) bool {
		return p.Domain == id || p.Range == id
	})
}

// asides are the problems that a person set aside, by key.
func (r *Review) asides(ctx context.Context) (map[string]Aside, error) {
	rows, err := r.activeRuleRows(ctx, asideRule)
	if err != nil {
		return nil, err
	}
	out := map[string]Aside{}
	for _, row := range rows {
		p := store.Map(row, "payload")
		out[store.Str(p, "key")] = Aside{RuleID: store.Str(row, "id"), Key: store.Str(p, "key"),
			Title: store.Str(p, "title"), By: store.Str(row, "created_by")}
	}
	return out, nil
}

// SetAside keeps the checkup from showing a problem again, and returns the rule that remembers it. Taking the rule back
// brings the problem back. One that would now ask for another change is a new problem.
func (r *Review) SetAside(ctx context.Context, key, by string) (string, error) {
	if err := knowledge.OnlyPerson(ctx); err != nil {
		return "", err
	}
	found, err := r.Checkup(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range found.Items {
		if p.Key == key {
			telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": "checkup", "action": "aside"})
			return r.AddRule(ctx, asideRule, map[string]any{"key": key, "title": p.Title, "id": p.ID}, by, "review")
		}
	}
	for _, a := range found.Aside {
		if a.Key == key {
			return a.RuleID, nil
		}
	}
	return "", fault.NotFound("the checkup has no such problem now")
}

// sets joins names into groups.
type sets struct{ of map[string]string }

// newSets puts every name in a group of its own.
func newSets(names []string) *sets {
	s := &sets{of: map[string]string{}}
	for _, n := range names {
		s.of[n] = n
	}
	return s
}

// join makes the groups of two names one.
func (s *sets) join(a, b string) {
	from, to := s.of[b], s.of[a]
	for n, g := range s.of {
		if g == from {
			s.of[n] = to
		}
	}
}

// groups are the groups with their names in the order given.
func (s *sets) groups(names []string) [][]string {
	at := map[string]int{}
	var out [][]string
	for _, n := range names {
		g := s.of[n]
		if _, ok := at[g]; !ok {
			at[g] = len(out)
			out = append(out, nil)
		}
		out[at[g]] = append(out[at[g]], n)
	}
	return out
}

// dayOf is the day of an instant.
func dayOf(at string) string {
	return at[:min(len(at), len(time.DateOnly))]
}

// daysBetween counts the days from one day to another, none when one of them is no day.
func daysBetween(from, to string) int {
	a, err := time.Parse(time.DateOnly, from)
	b, no := time.Parse(time.DateOnly, to)
	if err != nil || no != nil {
		return 0
	}
	return int(b.Sub(a).Hours() / 24)
}

// aged says for how many days nothing confirmed each fact that is past its time, and for how many its property says a
// value stays good. Only what holds now can be past its time. A person's confirmation counts as much as a document that
// says it again.
func (r *Review) aged(ctx context.Context, v *view, live []store.Row) (map[string][2]int, error) {
	var ids []string
	good := map[string]int{}
	for _, a := range live {
		p := v.o.Properties[store.Str(a, "property_id")]
		if p != nil && p.GoodFor > 0 && store.Str(a, "status") == "committed" && store.Holds(ctx, a, "") {
			ids = append(ids, store.Str(a, "id"))
			good[store.Str(a, "id")] = p.GoodFor
		}
	}
	if len(ids) == 0 || r.graph == nil {
		return nil, nil
	}
	said, err := r.graph.LastSaid(ctx, ids)
	if err != nil {
		return nil, err
	}
	tags, err := r.tagRows(ctx, "fact")
	if err != nil {
		return nil, err
	}
	now, out := dayOf(store.NowOf(ctx)), map[string][2]int{}
	for _, id := range ids {
		last := dayOf(bitemporal.Day(said[id]))
		if t := tags[id]; t != nil && store.Str(t, "tag") != "UNREVIEWED" {
			last = max(last, dayOf(store.Str(t, "at")))
		}
		if days := daysBetween(last, now); days > good[id] {
			out[id] = [2]int{days, good[id]}
		}
	}
	return out, nil
}
