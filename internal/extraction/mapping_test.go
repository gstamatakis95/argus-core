// How a fact finds its property: what was said is kept when its ends are of other kinds than the property was made for,
// and no property takes a fact that means something else.

package extraction

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// mapper is a population over people, events and two relations, with a backend that gives one verdict on wordings.
func mapper(t *testing.T, be Backend) *population {
	t.Helper()
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "artist", "label": "artist"},
		{"op": "add_class", "id": "mother", "label": "mother"}, {"op": "add_class", "id": "event", "label": "event"},
		{"op": "add_class", "id": "career", "label": "career option"},
		{"op": "add_property", "id": "looks", "label": "is researching", "domain": "artist", "range": "career"},
		{"op": "add_property", "id": "upset", "label": "upset", "domain": "event", "range": "artist"},
		{"op": "add_property", "id": "age", "label": "age", "kind": "data", "domain": "artist", "range": "integer"},
	}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	pp := newPopulation(nil, reg, nil, be, DefaultPopParams())
	pp.index(o)
	return pp
}

// TestAPropertyTakesOtherKinds keeps a fact whose property exists for other kinds of things, by its own name only.
func TestAPropertyTakesOtherKinds(t *testing.T) {
	pp := mapper(t, asked{lineReader{NewHeuristic()}, "different"})
	ctx := context.Background()
	for _, ends := range [][2]string{{"artist", "career"}, {"artist", "event"}, {"mother", "career"},
		{"mother", "event"}} {
		ref, how, ok := pp.mapObjectProp(ctx, &RawFact{Predicate: "is researching"}, ends[0], ends[1])
		if !ok || ref.id != "looks" || how != "label" {
			t.Errorf("%v: %v %s %v", ends, ref, how, ok)
		}
	}
	if id, _, ok := pp.mapDataProp(ctx, &RawFact{Predicate: "age"}, "mother", "integer"); !ok || id != "age" {
		t.Errorf("an attribute of another kind: %q", id)
	}
	rules := mapper(t, lineReader{NewHeuristic()})
	if id, _, ok := rules.mapDataProp(ctx, &RawFact{Predicate: "age"}, "mother", "integer"); ok {
		t.Errorf("rules took %q for another kind", id)
	}
}

// TestTheOnlyLinkMustMeanIt gives a fact to the only relation between two kinds unless a model says it means another.
func TestTheOnlyLinkMustMeanIt(t *testing.T) {
	attend := &RawFact{Predicate: "attend", Quote: "We had a great time"}
	for verdict, want := range map[string]bool{"different": false, "narrower": true} {
		pp := mapper(t, asked{lineReader{NewHeuristic()}, verdict})
		if _, _, ok := pp.mapObjectProp(context.Background(), attend, "artist", "event"); ok != want {
			t.Errorf("%s: taken %v, want %v", verdict, ok, want)
		}
	}
	if _, how, ok := mapper(t, lineReader{NewHeuristic()}).mapObjectProp(context.Background(), attend, "artist",
		"event"); !ok || how != "signature" {
		t.Errorf("rules: %s %v", how, ok)
	}
}

// TestPredicatesInAnotherAlphabet maps two Greek predicates between the same kinds of things to their own properties,
// and has discovery observe them.
func TestPredicatesInAnotherAlphabet(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{{"op": "add_class", "id": "p", "label": "πρόσωπο"},
		{"op": "add_class", "id": "c", "label": "εταιρεία"},
		{"op": "add_property", "id": "works", "kind": "object", "label": "εργάζεται σε", "domain": "p", "range": "c"},
		{"op": "add_property", "id": "sued", "kind": "object", "label": "μήνυσε", "domain": "p", "range": "c"},
		{"op": "add_property", "id": "is", "kind": "object", "label": "is", "domain": "p", "range": "c"}} {
		if _, err := o.Apply(op, "human"); err != nil {
			t.Fatal(err)
		}
	}
	pp := newPopulation(nil, nil, nil, NewHeuristic(), DefaultPopParams())
	pp.index(o)
	d := newDiscovery(nil, nil, nil, NewHeuristic(), DefaultParams())
	for pred, want := range map[string]string{"εργάζεται σε": "works", "ΜΗΝΥΣΕ": "sued", "has": ""} {
		f := &RawFact{Predicate: pred}
		if ref, _, _ := pp.mapObjectProp(context.Background(), f, "p", "c"); ref.id != want {
			t.Errorf("%s was taken for %q", pred, ref.id)
		}
		if want != "" && d.pkey(f) == "" {
			t.Errorf("discovery does not see %s", pred)
		}
	}
}
