// The structure helpers and the TBox checks against values recorded from the first version, and the ported unit
// tests of tests/test_core.py that need no database.

package registry

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// baseOps are BASE of tests/test_core.py.
func baseOps() []Op {
	return []Op{
		{"op": "add_class", "id": "c_org", "label": "organization"},
		{"op": "add_class", "id": "c_acc", "label": "account", "parent": "c_org", "aliases": []any{"client"}},
		{"op": "add_class", "id": "c_plan", "label": "plan"},
		{"op": "add_property", "id": "p_sub", "kind": "object", "label": "subscribes to", "domain": "c_acc",
			"range": "c_plan", "cardinality": "one"},
		{"op": "add_property", "id": "p_seats", "kind": "data", "label": "seat count", "domain": "c_acc",
			"range": "integer", "cardinality": "one"},
	}
}

// onto folds baseOps as an agent.
func onto(t *testing.T) *Ontology {
	t.Helper()
	o := New()
	for _, op := range baseOps() {
		if _, err := o.Apply(op, "agent"); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

// stripLocks renders to_dict without seq and locked, as the first version's test compares states.
func stripLocks(t *testing.T, o *Ontology) string {
	t.Helper()
	d := roundJSON(t, o.ToDict()).(map[string]any)
	delete(d, "seq")
	for _, k := range []string{"classes", "properties"} {
		for _, e := range d[k].([]any) {
			delete(e.(map[string]any), "locked")
		}
	}
	b, _ := json.Marshal(d)
	return string(b)
}

// TestEveryOpHasAnInverseThatRestoresTheState ports test_every_op_has_an_inverse_that_restores_the_state.
func TestEveryOpHasAnInverseThatRestoresTheState(t *testing.T) {
	o := onto(t)
	before := stripLocks(t, o)
	for _, op := range []Op{{"op": "rename", "target": "c_acc", "label": "customer"},
		{"op": "set_parent", "target": "c_plan", "parent": "c_org"},
		{"op": "add_alias", "target": "c_plan", "alias": "tier"},
		{"op": "merge", "source": "c_plan", "target": "c_org"}, {"op": "deprecate", "target": "p_seats"},
		{"op": "set_cardinality", "target": "p_sub", "cardinality": "many"}} {
		inv, err := o.Apply(op, "human")
		if err != nil {
			t.Fatal(err)
		}
		if stripLocks(t, o) == before {
			t.Errorf("%v changed nothing", op)
		}
		if _, err := o.Apply(inv, "seed"); err != nil {
			t.Fatal(err)
		}
		if got := stripLocks(t, o); got != before {
			t.Errorf("%v: undo gave %s", op, got)
		}
	}
}

// TestInvalidOpsAreRefused ports test_invalid_ops_are_refused.
func TestInvalidOpsAreRefused(t *testing.T) {
	o := onto(t)
	for _, op := range []Op{{"op": "set_parent", "target": "c_org", "parent": "c_acc"},
		{"op": "add_class", "id": "x", "label": "Account"},
		{"op": "add_property", "id": "p2", "kind": "object", "label": "x", "domain": "nope", "range": "c_plan"}} {
		var oe *OpError
		if _, err := o.Apply(op, "agent"); !errors.As(err, &oe) {
			t.Errorf("%v: %v", op, err)
		}
	}
	_, err := o.Apply(Op{"op": "add_class", "label": "x"}, "agent")
	if err == nil || err.Error() != `incomplete: add_class needs "id"` {
		t.Errorf("missing id: %v", err)
	}
}

// TestHumanEditsLockAndAgentsCannotOverride ports test_human_edits_lock_and_agents_cannot_override.
func TestHumanEditsLockAndAgentsCannotOverride(t *testing.T) {
	o := onto(t)
	if _, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "customer"}, "human"); err != nil {
		t.Fatal(err)
	}
	if !o.Classes["c_acc"].Locked {
		t.Fatal("a person's rename did not lock")
	}
	var oe *OpError
	_, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "account"}, "agent")
	require(t, errors.As(err, &oe) && oe.Code == "locked", "agent rename", err)
	if _, err := o.Apply(Op{"op": "rename", "target": "c_acc", "label": "buyer"}, "human"); err != nil {
		t.Fatal(err)
	}
}

// TestVersionBumpsFollowTheKindOfChange ports test_version_bumps_follow_the_kind_of_change.
func TestVersionBumpsFollowTheKindOfChange(t *testing.T) {
	for want, ops := range map[string][]Op{"patch": {{"op": "add_alias"}},
		"minor": {{"op": "add_class"}, {"op": "add_alias"}}, "major": {{"op": "add_class"}, {"op": "merge"}}} {
		if got := bumpLevel(ops); got != want {
			t.Errorf("%v: %s, want %s", ops, got, want)
		}
	}
	if got := bump([3]int{1, 2, 3}, "minor"); got != [3]int{1, 3, 0} {
		t.Errorf("bump minor: %v", got)
	}
}

// hierarchyGolden is the shape of testdata/hierarchy.json.
type hierarchyGolden struct {
	Ancestors    map[string][]string `json:"ancestors"`
	Children     map[string][]string `json:"children"`
	Descendants  map[string][]string `json:"descendants"`
	Depth        map[string]int      `json:"depth"`
	LCA          [][2]any            `json:"lca"`
	IsA          [][3]any            `json:"is_a"`
	FindClass    map[string]*string  `json:"find_class"`
	FindProperty map[string]*string  `json:"find_property"`
}

// TestHierarchyMatchesTheRecording compares ancestors, children, descendants, depth, lca, is_a and find_*.
func TestHierarchyMatchesTheRecording(t *testing.T) {
	var want hierarchyGolden
	golden(t, "hierarchy.json", &want)
	o := exportOntology(t)
	_, err := o.Apply(Op{"op": "add_class", "id": "c_sub", "label": "subteam", "parent": "c_team"}, "agent")
	require(t, err == nil, "add subteam", err)
	checkTree(t, o, &want)
	checkLCA(t, o, want.LCA)
	for _, c := range want.IsA {
		check(t, o.IsA(c[0].(string), c[1].(string)) == c[2].(bool), "is_a", c)
	}
	for l, w := range want.FindClass {
		check(t, sameElement(o.FindClass(l), w), "find_class", l)
	}
	for k, w := range want.FindProperty {
		label, kind, _ := strings.Cut(k, "|")
		if kind == "None" {
			kind = ""
		}
		check(t, sameElement(o.FindProperty(label, kind), w), "find_property", k)
	}
}

// checkTree compares ancestors, children, descendants and depth of every class in the golden file.
func checkTree(t *testing.T, o *Ontology, want *hierarchyGolden) {
	t.Helper()
	for id := range want.Ancestors {
		same := reflect.DeepEqual(o.Ancestors(id), want.Ancestors[id]) &&
			reflect.DeepEqual(o.Children(id), want.Children[id]) &&
			reflect.DeepEqual(o.Descendants(id), want.Descendants[id]) && o.Depth(id) == want.Depth[id]
		check(t, same, id, []any{o.Ancestors(id), o.Children(id), o.Descendants(id), o.Depth(id)})
	}
}

// checkLCA compares the lowest common ancestor of each id list in the golden file.
func checkLCA(t *testing.T, o *Ontology, cases [][2]any) {
	t.Helper()
	for _, c := range cases {
		var ids []string
		for _, x := range c[0].([]any) {
			ids = append(ids, x.(string))
		}
		w, _ := c[1].(string)
		check(t, o.LCA(ids) == w, "lca", ids)
	}
}

// sameElement reports whether a found element has the wanted id, or both are absent.
func sameElement[E interface{ *ClassDef | *PropertyDef }](got E, want *string) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	switch g := any(got).(type) {
	case *ClassDef:
		return g.ID == *want
	case *PropertyDef:
		return g.ID == *want
	}
	return false
}

// TestCheckTBoxMatchesTheRecording runs check_tbox over a broken ontology.
func TestCheckTBoxMatchesTheRecording(t *testing.T) {
	var want struct {
		Ontology   json.RawMessage `json:"ontology"`
		Violations []Violation     `json:"violations"`
	}
	golden(t, "tbox.json", &want)
	o, err := FromDict(want.Ontology)
	if err != nil {
		t.Fatal(err)
	}
	if got := checkTBox(o); !reflect.DeepEqual(got, want.Violations) {
		t.Errorf("check_tbox\n got %v\nwant %v", got, want.Violations)
	}
	if got := checkTBox(onto(t)); len(got) != 0 {
		t.Errorf("a clean ontology: %v", got)
	}
}

// check reports a failed expectation.
func check(t *testing.T, ok bool, what string, v any) {
	t.Helper()
	if !ok {
		t.Errorf("%s: %v", what, v)
	}
}

// require stops the test on a failed expectation.
func require(t *testing.T, ok bool, what string, v any) {
	t.Helper()
	if !ok {
		t.Fatalf("%s: %v", what, v)
	}
}
