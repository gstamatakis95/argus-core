// Discovery against the first version and on small cases.

package extraction

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// TestHeuristicDiscoveryMatchesTheRecording runs discovery over the training split and compares the change set.
func TestHeuristicDiscoveryMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	ctx := context.Background()
	res, err := newDiscovery(docs, reg, nil, NewHeuristic(), DefaultParams()).Run(ctx, fx.Train, "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	var meta []string
	for _, r := range rows {
		got = append(got, store.Map(r, "op"))
		meta = append(meta, metaStr(r["confidence"], r["support"], r["evidence"]))
	}
	if len(got) < 30 {
		t.Fatalf("only %d ops", len(got))
	}
	diff(t, "ops", labelled(fx.Ops), labelled(got))
	var want []string
	for _, m := range fx.OpMeta {
		want = append(want, metaStr(m["confidence"], m["support"], m["evidence"]))
	}
	diff(t, "op meta", want, meta)
	for _, k := range []string{"documents", "ops", "applied", "lock_conflicts", "invalid", "facts_seen",
		"dropped_ungrounded", "version"} {
		if fmt.Sprint(fx.Discovery[k]) != fmt.Sprint(res.Stats[k]) {
			t.Errorf("stat %s: want %v got %v", k, fx.Discovery[k], res.Stats[k])
		}
	}
}

// metaStr renders an op's confidence, support and evidence for comparison.
func metaStr(conf, support, ev any) string {
	b, _ := json.Marshal(store.Normalize(ev))
	return fmt.Sprintf("%.3f %v %s", toF(conf), support, b)
}

// toF reads a number.
func toF(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return -1
}

// TestAnEditThatClashesWithAPlanGoesToReview proposes a class whose label a planned rename will take.
func TestAnEditThatClashesWithAPlanGoesToReview(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "customer"},
		{"op": "rename", "target": "c1", "label": "patron", "effective": "2099-01-01"}}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	rv := knowledge.NewMemReview()
	ops := []proposed{{op: registry.Op{"op": "add_class", "id": "c2", "label": "patron"}, confidence: 0.9},
		{op: registry.Op{"op": "add_class", "id": "c3", "label": "harbour"}, confidence: 0.9}}
	res, err := (&proposer{reg: reg, review: rv, autoApply: true}).propose(ctx, o, ops, proposal{author: "agent"})
	if err != nil || fmt.Sprint(res.Stats["applied"]) != "1" {
		t.Fatalf("applied %v: %v", res, err)
	}
	items, err := rv.Items(ctx, "planned_conflict")
	if err != nil || len(items) != 1 {
		t.Fatalf("items %v: %v", items, err)
	}
}

// TestAnAliasNeverNamesAnotherClass binds a cluster to a class while one of its words is the label of another.
func TestAnAliasNeverNamesAnotherClass(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "person"},
		{"op": "add_class", "id": "c2", "label": "topic"}}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &Discovery{cl: map[string]*cluster{
		"a": {label: "person", aliases: []string{"Topics", "friend", "hobby"}, bound: "c1"},
		"b": {label: "hobby", aliases: []string{"topic", "pastime"}}}}
	if got := d.freeAliases(o, "a"); !slices.Equal(got, []string{"person", "friend"}) {
		t.Errorf("person may also be called %v", got)
	}
	if got := d.freeAliases(o, "b"); !slices.Equal(got, []string{"pastime"}) {
		t.Errorf("hobby may also be called %v", got)
	}
}

// TestALabelWinsOverAnAlias looks a word up that is an alias of the first class and the label of the second.
func TestALabelWinsOverAnAlias(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "person",
		"aliases": []any{"topic", "friend"}}, {"op": "add_class", "id": "c2", "label": "topic"}},
		"human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if names := classNames(o); names["topic"] != "c2" || names["friend"] != "c1" {
		t.Errorf("names %v", names)
	}
}
