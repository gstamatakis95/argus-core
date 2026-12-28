// population against the first version: discovery over the training split, then population of the training
// and the test split, compared by stats, facts and entities.

package extraction

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// openKnowledge makes a knowledge domain over a fresh schema that reads the registry's ontology.
func openKnowledge(t *testing.T, reg *registry.Store, review knowledge.Review) *knowledge.Knowledge {
	t.Helper()
	d := dbtest.Schema(t, store.Migrations(), knowledge.Migrations())
	modes := knowledge.Modes{Resolution: "off", Contradiction: "off", Summaries: "off"}
	opts := knowledge.Options{Registry: ontoview.Source{Reg: reg}, Review: review, Modes: &modes}
	k, err := knowledge.Open(context.Background(), d, scope.Default, opts)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestHeuristicPopulationMatchesTheRecording populates after discovery and compares with the first version's run.
func TestHeuristicPopulationMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	ctx := context.Background()
	review := knowledge.NewMemReview()
	disc := newDiscovery(docs, reg, review, NewHeuristic(), DefaultParams())
	if _, err := disc.Run(ctx, fx.Train, "", ""); err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, review)
	for _, split := range []struct {
		name string
		ids  []string
	}{{"train", fx.Train}, {"test", fx.Test}} {
		got, err := newPopulation(docs, reg, k, NewHeuristic(), DefaultPopParams()).Run(ctx, split.ids, "")
		if err != nil {
			t.Fatal(err)
		}
		want := fx.Population[split.name]
		for key, w := range want {
			if fmt.Sprint(w) != fmt.Sprint(got[key]) {
				t.Errorf("%s stat %s: want %v got %v", split.name, key, w, got[key])
			}
		}
		for key, g := range got {
			if _, ok := want[key]; !ok && fmt.Sprint(g) != "0" {
				t.Errorf("%s stat %s: not recorded, got %v", split.name, key, g)
			}
		}
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	facts, ents := dumpABox(t, k, o)
	var wantF, wantE []string
	for _, f := range fx.Facts {
		wantF = append(wantF, factLine(f))
	}
	for _, e := range fx.Entities {
		wantE = append(wantE, entLine(e))
	}
	sort.Strings(wantF)
	sort.Strings(wantE)
	diff(t, "facts", wantF, facts)
	diff(t, "entities", wantE, ents)
}

// dumpABox writes every fact and entity the way the fixture holds them, sorted.
func dumpABox(t *testing.T, k *knowledge.Knowledge, o *registry.Ontology) ([]string, []string) {
	t.Helper()
	ctx := context.Background()
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	name := map[string]string{}
	var outE []string
	for _, e := range ents {
		name[store.Str(e, "id")] = store.Str(e, "name")
		aliases := store.Strings(e, "aliases")
		if aliases == nil {
			aliases = []string{}
		}
		outE = append(outE, entLine(map[string]any{"name": store.Str(e, "name"),
			"class": labelOf(o, store.Str(e, "class_id")), "aliases": aliases, "status": store.Str(e, "status")}))
	}
	facts, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var outF []string
	for _, a := range facts {
		ev, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_id", store.Str(a, "id"))})
		if err != nil {
			t.Fatal(err)
		}
		obj := loose.OrNil(store.Str(a, "value_norm"))
		if oid := store.Str(a, "object_id"); oid != "" {
			obj = name[oid]
		}
		outF = append(outF, factLine(map[string]any{"s": name[store.Str(a, "subject_id")],
			"p": labelOf(o, store.Str(a, "property_id")), "o": obj, "status": store.Str(a, "status"),
			"assertion_status": store.Str(a, "assertion_status"), "valid_from": loose.OrNil(store.Str(a, "valid_from")),
			"valid_to": loose.OrNil(store.Str(a, "valid_to")), "confidence": store.Float(a, "confidence"),
			"evidence": len(ev)}))
	}
	sort.Strings(outF)
	sort.Strings(outE)
	return outF, outE
}

// labelOf is the label of a class or property, its id when unknown.
func labelOf(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return id
}

// factLine renders a fact for comparison.
func factLine(f map[string]any) string {
	return fmt.Sprintf("%v | %v | %v | %v %v | %v..%v | %.6f | %v", f["s"], f["p"], f["o"], f["status"],
		f["assertion_status"], f["valid_from"], f["valid_to"], toF(f["confidence"]), toF(f["evidence"]))
}

// entLine renders an entity for comparison.
func entLine(e map[string]any) string {
	b, _ := json.Marshal(e["aliases"])
	return fmt.Sprintf("%v | %v | %s | %v", e["name"], e["class"], b, e["status"])
}
