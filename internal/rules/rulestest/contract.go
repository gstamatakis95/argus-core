// The contract of rules.Graph, run by every implementation.

package rulestest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
)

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
