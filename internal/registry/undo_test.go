// What an undo refuses and brings back, and which ops the store refuses or tidies so the ontology stays whole.

package registry

import (
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// prop is an op that adds a property of class d.
func prop(id, kind, rng string) Op {
	return Op{"op": "add_property", "id": id, "kind": kind, "label": "label " + id, "domain": "d", "range": rng}
}

// TestUndoThatBreaksTheOntologyIsRefused undoes a change after another one that needs it, without and with force.
func TestUndoThatBreaksTheOntologyIsRefused(t *testing.T) {
	cases := map[string]struct {
		seed         []Op
		first, later Op
	}{
		"cycle": {[]Op{class("b", ""), class("a", "b"), class("c", "a")},
			Op{"op": "set_parent", "target": "a", "parent": ""}, Op{"op": "set_parent", "target": "b", "parent": "c"}},
		"two of one name": {[]Op{class("x", "")},
			Op{"op": "rename", "target": "x", "label": "customer", "keep_alias": false},
			Op{"op": "add_class", "id": "y", "label": "label x"}},
	}
	for name, x := range cases {
		t.Run(name, func(t *testing.T) {
			s, ctx := openStore(t)
			must(s.Change(ctx, x.seed, "seed", "t", ""))
			first := must(s.Change(ctx, []Op{x.first}, "human", "t", ""))
			later := must(s.Change(ctx, []Op{x.later}, "human", "t", ""))
			require(t, len(first.Failed)+len(later.Failed) == 0, "setup", later.Failed)
			for _, force := range []bool{false, true} {
				_, err := s.Revert(ctx, first.ChangesetID, "t", force)
				check(t, refused(err), "undo", err)
			}
			got := must(s.Ontology(ctx, ""))
			check(t, got.VersionString() == later.Version && len(checkTBox(got)) == 0, "after", got.VersionString())
		})
	}
}

// TestUndoOfAnUndoBringsTheChangeBack renames a class, undoes that, and undoes the undo.
func TestUndoOfAnUndoBringsTheChangeBack(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{class("a", "")}, "seed", "t", ""))
	id := must(s.Change(ctx, []Op{{"op": "rename", "target": "a", "label": "new name"}}, "human", "t", "")).ChangesetID
	for _, want := range []string{"label a", "new name", "label a"} {
		id = must(s.Revert(ctx, id, "t", false)).ChangesetID
		got := must(s.Ontology(ctx, "")).Classes["a"].Label
		check(t, got == want, "label", got)
	}
}

// TestDeprecatedPropertyIsNoKey deprecates the property that identifies a class.
func TestDeprecatedPropertyIsNoKey(t *testing.T) {
	o := folded(t, class("d", ""), prop("p", "data", "string"), Op{"op": "set_key", "target": "d", "property": "p"})
	before := o.Copy()
	inv, err := o.Apply(Op{"op": "deprecate", "target": "p"}, "seed")
	require(t, err == nil && basic.Deref(o.Classes["d"].Key) == "", "key", err)
	_, err = o.Apply(inv, "seed")
	check(t, err == nil && sameOntology(before, o), "undone", o.ToDict())
}

// TestUndoOfAnOldRetirementBringsTheKeyBack undoes the retirement of a key whose log row does not name the class, as an
// older argus wrote it.
func TestUndoOfAnOldRetirementBringsTheKeyBack(t *testing.T) {
	s, ctx := openStore(t)
	must(s.Change(ctx, []Op{class("d", ""), prop("p", "data", "string"),
		{"op": "set_key", "target": "d", "property": "p"}}, "seed", "t", ""))
	cs := must(s.Change(ctx, []Op{{"op": "deprecate", "target": "p"}}, "human", "t", "")).ChangesetID
	rows := must(s.St.Rows(ctx, OpLog, store.Query{Where: expr.Eq("changeset_id", cs)}))
	old := slices.DeleteFunc(store.List(store.Map(rows[0], "inverse"), "elements"), func(e any) bool {
		m, _ := e.(map[string]any)
		return store.Str(m, "id") == "d"
	})
	must(s.St.Update(ctx, OpLog, expr.Eq("seq", rows[0]["seq"]), "",
		store.Row{"inverse": Op{"op": "_restore", "elements": old, "remove": []any{}}}))
	must(s.Revert(ctx, cs, "t", false))
	o := must(s.Ontology(ctx, ""))
	check(t, o.Properties["p"].Status == "accepted" && basic.Deref(o.Classes["d"].Key) == "p", "key", o.ToDict())
}

// TestPropertiesThatCannotBeOneAreNotMerged merges a relation into a value, and a relation into its opposite.
func TestPropertiesThatCannotBeOneAreNotMerged(t *testing.T) {
	s, ctx := openStore(t)
	opposite := prop("o", "object", "d")
	opposite["inverse"] = "p"
	must(s.Change(ctx, []Op{class("d", ""), prop("p", "object", "d"), prop("n", "data", "integer"), opposite}, "seed",
		"t", ""))
	for _, target := range []string{"n", "o"} {
		res := must(s.Change(ctx, []Op{{"op": "merge", "source": "p", "target": target}}, "human", "t", ""))
		check(t, len(res.Applied) == 0 && len(res.Failed) == 1, "merge into "+target, res)
	}
}

// TestLinkMLKeepsPropertiesOfOneLabel exports two classes that each have a property of the same label.
func TestLinkMLKeepsPropertiesOfOneLabel(t *testing.T) {
	o := folded(t, class("a", ""), class("b", ""),
		Op{"op": "add_property", "id": "p", "kind": "data", "label": "start", "domain": "a", "range": "date"},
		Op{"op": "add_property", "id": "q", "kind": "data", "label": "start", "domain": "b", "range": "integer"})
	text := must(Export(t.Context(), o, "linkml", ExportOptions{}))
	missing := slices.ContainsFunc([]string{"label_a_start:", "label_b_start:", "alias: start"}, func(s string) bool {
		return !strings.Contains(text, s)
	})
	check(t, !missing, "slots", text)
}
