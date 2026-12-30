// Package rulestest holds a graph in memory for tests and for a process that runs the rules service alone, and the
// contract that every rules.Graph must meet.
package rulestest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
)

// Graph is a small graph in memory: things that belong to a class, and one value per property.
type Graph struct {
	mu      sync.Mutex
	set     *flow.Set
	things  map[string]map[string]any
	facts   map[string]map[string]any
	matches []rules.Match
	past    []rules.Event
	n       int
	// Matched is called after a change that started rules.
	Matched func()
}

var _ rules.Graph = (*Graph)(nil)

// New makes an empty graph.
func New() *Graph {
	return &Graph{things: map[string]map[string]any{}, facts: map[string]map[string]any{}}
}

// words is the ontology of the graph: services that a person owns, with a tier and uses of each other.
type words struct{}

// Classes lists the classes.
func (words) Classes() []string { return []string{"Person", "Service"} }

// Properties lists the properties.
func (words) Properties() []flow.Property {
	return []flow.Property{{ID: "ownedBy", Domain: "Service", Range: "Person", Value: flow.ThingValue},
		{ID: "tier", Domain: "Service", Value: flow.TextValue},
		{ID: "uses", Domain: "Service", Range: "Service", Value: flow.ThingValue, Many: true}}
}

// Under is the class itself.
func (words) Under(class string) []string { return []string{class} }

// Above is the class itself.
func (words) Above(class string) []string { return []string{class} }

// Vocabulary gives the ontology.
func (g *Graph) Vocabulary(context.Context) (flow.Vocabulary, error) { return words{}, nil }

// Add adds a thing and returns its id, which is its name.
func (g *Graph) Add(ctx context.Context, class, name string) (string, error) {
	g.mu.Lock()
	t := map[string]any{"id": name, "name": name, "class": class, "classes": []any{class}}
	g.things[name], g.facts[name] = t, map[string]any{}
	g.mu.Unlock()
	return name, g.changed(ctx, map[string]any{"kind": flow.EntityAdded, "subject": t})
}

// Own gives a service an owner. The id of a person is its name.
func (g *Graph) Own(ctx context.Context, service, person string) error {
	g.mu.Lock()
	before, now := g.facts[service]["ownedBy"], g.things[person]
	g.facts[service]["ownedBy"] = now
	e := map[string]any{"kind": flow.Added, "subject": g.things[service], "property": "ownedBy", "before": nil,
		"after": side(now)}
	g.mu.Unlock()
	if before != nil {
		e["kind"], e["before"] = flow.Replaced, side(before)
	}
	return g.changed(ctx, e)
}

// side is one side of a change.
func side(v any) map[string]any {
	return map[string]any{"id": "fact", "value": v, "from": nil, "until": nil}
}

// changed matches a change and keeps it.
func (g *Graph) changed(ctx context.Context, data map[string]any) error {
	g.mu.Lock()
	g.n++
	now := time.Now().UTC()
	data["id"], data["at"] = fmt.Sprintf("chg_%d", g.n), now.Format(time.RFC3339)
	e := rules.Event{At: now, Data: data}
	g.past = append([]rules.Event{e}, g.past...)
	n, err := g.match(ctx, g.set, e)
	g.mu.Unlock()
	if n > 0 && g.Matched != nil {
		g.Matched()
	}
	return err
}

// match keeps a match for every rule a change starts.
func (g *Graph) match(ctx context.Context, set *flow.Set, e rules.Event) (int, error) {
	hits, err := set.Match(ctx, rules.ChangeOf(e))
	if err != nil {
		return 0, err
	}
	for _, h := range hits {
		g.n++
		b, err := json.Marshal(e.Data)
		if err != nil {
			return 0, err
		}
		g.matches = append(g.matches, rules.Match{ID: fmt.Sprintf("mat_%d", g.n), Rule: h.Rule, Version: h.Version,
			Change: b, Data: e.Data, Fault: h.Fault, Due: e.At})
	}
	return len(hits), nil
}

// Publish keeps the rules.
func (g *Graph) Publish(_ context.Context, defs []flow.Def) error {
	set, err := flow.NewSet(defs)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.set = set
	return nil
}

// Matches lists the matches.
func (g *Graph) Matches(_ context.Context, limit int) ([]rules.Match, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.matches[:min(limit, len(g.matches))]), nil
}

// Take forgets a match.
func (g *Graph) Take(_ context.Context, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.matches = slices.DeleteFunc(g.matches, func(m rules.Match) bool { return m.ID == id })
	return nil
}

// Stands tells whether the value after a change is still the value.
func (g *Graph) Stands(_ context.Context, change json.RawMessage) (bool, error) {
	var c struct {
		Kind    string
		Subject struct{ ID string }
		After   struct{ Value struct{ ID string } }
	}
	if err := json.Unmarshal(change, &c); err != nil {
		return false, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if c.Kind == flow.EntityAdded {
		return g.things[c.Subject.ID] != nil, nil
	}
	now, _ := g.facts[c.Subject.ID]["ownedBy"].(map[string]any)
	return now != nil && now["id"] == c.After.Value.ID, nil
}

// Past lists the last changes.
func (g *Graph) Past(_ context.Context, entity string, limit int) ([]rules.Event, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []rules.Event
	for _, e := range g.past {
		if s, _ := e.Data["subject"].(map[string]any); (entity == "" || s["id"] == entity) && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

// WouldStart counts what StartNow would match.
func (g *Graph) WouldStart(ctx context.Context, defs []flow.Def) (int, error) {
	g.mu.Lock()
	had := slices.Clone(g.matches)
	g.mu.Unlock()
	n, err := g.StartNow(ctx, defs, len(g.past))
	g.mu.Lock()
	g.matches = had
	g.mu.Unlock()
	return n, err
}

// StartNow matches the last change of every property and thing again.
func (g *Graph) StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error) {
	set, err := flow.NewSet(defs)
	if err != nil {
		return 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	total, had, seen := 0, len(g.matches), map[string]bool{}
	for _, e := range g.past {
		s, _ := e.Data["subject"].(map[string]any)
		key := fmt.Sprint(s["id"], e.Data["property"])
		if seen[key] {
			continue
		}
		seen[key] = true
		n, err := g.match(ctx, set, e)
		if total += n; err != nil || total > limit {
			g.matches = g.matches[:had]
			return 0, fmt.Errorf("more than %d matches: %w", limit, err)
		}
	}
	for i := range g.matches[had:] {
		g.matches[had+i].Holds = true
	}
	return total, nil
}

// Facts are the facts of a thing.
func (g *Graph) Facts(_ context.Context, entity string) (map[string]any, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f := g.facts[entity]
	return map[string]any{"ownedBy": f["ownedBy"], "tier": f["tier"], "uses": []any{}}, nil
}

// Incoming lists the services a person owns.
func (g *Graph) Incoming(_ context.Context, entity, property string) ([]any, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []any{}
	for id, f := range g.facts {
		if o, _ := f["ownedBy"].(map[string]any); o != nil && o["id"] == entity &&
			(property == "" || property == "ownedBy") {
			out = append(out, g.things[id])
		}
	}
	return out, nil
}

// Put puts a match back, as when the service stopped before it was taken.
func (g *Graph) Put(m rules.Match) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.matches = append(g.matches, m)
}

// The contract of rules.Graph, run by every implementation.

// Driver changes the graph under test. Its ontology has the classes Service and Person and the property ownedBy.
type Driver interface {
	Add(ctx context.Context, class, name string) (id string, err error)
	Own(ctx context.Context, service, person string) error
}

// Contract checks a graph. open gives a new one and a driver for it.
func Contract(t *testing.T, open func(t *testing.T) (rules.Graph, Driver)) {
	for name, fn := range map[string]func(*testing.T, *world){"matches": matches, "stands": stands, "past": past,
		"now": now, "reads": reads} {
		t.Run(name, func(t *testing.T) {
			g, d := open(t)
			w := &world{t: t, ctx: context.Background(), g: g, d: d}
			w.service, w.ann, w.bob = w.add("Service", "Billing"), w.add("Person", "Ann"), w.add("Person", "Bob")
			fn(t, w)
		})
	}
}

// world is a service and two people.
type world struct {
	t                 *testing.T
	ctx               context.Context
	g                 rules.Graph
	d                 Driver
	service, ann, bob string
}

// add adds a thing.
func (w *world) add(class, name string) string {
	w.t.Helper()
	id, err := w.d.Add(w.ctx, class, name)
	w.ok(err)
	return id
}

// ok fails the test on an error.
func (w *world) ok(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// own gives the service an owner.
func (w *world) own(person string) {
	w.t.Helper()
	w.ok(w.d.Own(w.ctx, w.service, person))
}

// watch publishes a rule on every new owner.
func (w *world) watch() []flow.Def {
	w.t.Helper()
	defs := []flow.Def{{Rule: "owner", Version: 3, Type: "argus.fact.(added|replaced)", Class: "Service",
		Property: "ownedBy", When: `.after.value.name != "nobody"`}}
	w.ok(w.g.Publish(w.ctx, defs))
	return defs
}

// all lists the matches.
func (w *world) all() []rules.Match {
	w.t.Helper()
	ms, err := w.g.Matches(w.ctx, 10)
	w.ok(err)
	return ms
}

// matches checks that a change is matched from publishing on, with its data, until the match is taken.
func matches(t *testing.T, w *world) {
	w.own(w.ann)
	if len(w.all()) != 0 {
		t.Fatal("a match without a rule")
	}
	w.watch()
	w.own(w.bob)
	ms := w.all()
	if len(ms) != 1 || ms[0].Rule != "owner" || ms[0].Version != 3 || ms[0].ID == "" || !json.Valid(ms[0].Change) {
		t.Fatalf("%+v", ms)
	}
	d := ms[0].Data
	after, _ := d["after"].(map[string]any)
	value, _ := after["value"].(map[string]any)
	if d["kind"] != flow.Replaced || d["property"] != "ownedBy" || value["name"] != "Bob" ||
		value["class"] != "Person" {
		t.Errorf("%v", d)
	}
	w.ok(w.g.Take(w.ctx, ms[0].ID))
	if len(w.all()) != 0 {
		t.Error("a match that was taken is still there")
	}
	w.ok(w.g.Publish(w.ctx, nil))
	w.own(w.ann)
	if len(w.all()) != 0 {
		t.Error("a match after the rule was taken away")
	}
}

// stands checks that a change stands until the next one.
func stands(t *testing.T, w *world) {
	w.watch()
	w.own(w.ann)
	m := w.all()[0]
	if ok, err := w.g.Stands(w.ctx, m.Change); err != nil || !ok {
		t.Errorf("a new owner: %v %v", ok, err)
	}
	w.own(w.bob)
	if ok, err := w.g.Stands(w.ctx, m.Change); err != nil || ok {
		t.Errorf("after the next owner: %v %v", ok, err)
	}
}

// past checks the list of changes that happened.
func past(t *testing.T, w *world) {
	w.own(w.ann)
	w.own(w.bob)
	es, err := w.g.Past(w.ctx, w.service, 10)
	if err != nil || len(es) != 3 || es[0].Data["kind"] != flow.Replaced || es[1].Data["kind"] != flow.Added ||
		es[2].Data["kind"] != flow.EntityAdded || es[0].At.IsZero() {
		t.Errorf("%v %v", es, err)
	}
	if es, err := w.g.Past(w.ctx, "", 1); err != nil || len(es) != 1 {
		t.Errorf("%v %v", es, err)
	}
}

// now checks that a rule can start on what holds, and not on too much.
func now(t *testing.T, w *world) {
	w.own(w.ann)
	w.own(w.bob)
	defs := w.watch()
	if _, err := w.g.StartNow(w.ctx, defs, 0); err == nil || len(w.all()) != 0 {
		t.Errorf("more than allowed: %v", err)
	}
	if n, err := w.g.WouldStart(w.ctx, defs); err != nil || n != 1 || len(w.all()) != 0 {
		t.Errorf("counted %d, %v", n, err)
	}
	if n, err := w.g.StartNow(w.ctx, defs, 5); err != nil || n != 1 || len(w.all()) != 1 || !w.all()[0].Holds {
		t.Errorf("%d %v", n, err)
	}
}

// reads checks what actions read.
func reads(t *testing.T, w *world) {
	w.own(w.ann)
	facts, err := w.g.Facts(w.ctx, w.service)
	owner, _ := facts["ownedBy"].(map[string]any)
	if err != nil || owner["name"] != "Ann" {
		t.Errorf("%v %v", facts, err)
	}
	for person, n := range map[string]int{w.ann: 1, w.bob: 0} {
		in, err := w.g.Incoming(w.ctx, person, "ownedBy")
		if err != nil || len(in) != n {
			t.Errorf("%s: %v %v", person, in, err)
		}
	}
	v, err := w.g.Vocabulary(w.ctx)
	if err != nil || len(v.Classes()) == 0 || len(v.Properties()) == 0 {
		t.Errorf("%v %v", v, err)
	}
}
