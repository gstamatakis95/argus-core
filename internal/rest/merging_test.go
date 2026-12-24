// Tests of the merge screen: the pairs it offers and those kept apart, what the preview counts, and that an undone or a
// proposed merge moves the entities and facts too.

package rest

import (
	"fmt"
	"strings"
	"testing"
)

// twins serves an ontology in which "client" says the same as "account". Each has a seat count, Acme is in both.
func twins(t *testing.T) client {
	t.Helper()
	l, acme := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_client", "label": "client"},
		map[string]any{"op": "add_property", "id": "prp_places", "label": "places", "domain": "cls_client",
			"range": "string", "kind": "data", "cardinality": "one", "aliases": []any{"seats taken"}})
	l.state(201, acme, "10", "", "")
	twin, other := l.client("Acme Corp"), l.client("Globex")
	l.says(twin, "prp_places", "10")
	l.says(other, "prp_places", "20")
	return l
}

// client adds an entity of the second class.
func (l client) client(name string) string {
	l.t.Helper()
	raw := l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": name, "class_id": "cls_client"})
	return idRe.FindString(string(raw))
}

// says adds a value of any property.
func (l client) says(id, property, value string) {
	l.t.Helper()
	l.do(201, "POST", "/ui/facts", nil, map[string]any{"subject_id": id, "property_id": property, "value": value})
}

// held counts the entities and facts filed under each class and property, written as id=number.
func (l client) held() string {
	l.t.Helper()
	ents, facts, err := l.wb().uses()
	if err != nil {
		l.t.Fatal(err)
	}
	return fmt.Sprintf("account=%d client=%d seats=%d places=%d", ents["cls_account"], ents["cls_client"],
		facts["prp_seats"], facts["prp_places"])
}

// merge merges both the class and the property in one change set, and returns its id.
func (l client) merge() string {
	l.t.Helper()
	return l.ops(map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"},
		map[string]any{"op": "merge", "source": "prp_places", "target": "prp_seats"})["changeset_id"].(string)
}

// The counts before any merge and after one.
const apart, joined = "account=1 client=2 seats=1 places=2", "account=3 client=0 seats=3 places=0"

// TestAnUndoneMergeMovesEverythingBack merges a class and a property and takes it back.
func TestAnUndoneMergeMovesEverythingBack(t *testing.T) {
	l := twins(t)
	l.want(l.held() == apart, "before: %s", l.held())
	cs := l.merge()
	l.want(l.held() == joined, "merged: %s", l.held())
	made := l.obj("GET", "/ui/ontology/duplicates", nil, nil)["merged"].([]any)
	l.want(len(made) == 2 && made[0].(map[string]any)["changeset_id"] == cs, "merges made: %v", made)
	out := l.obj("POST", "/changesets/"+cs+"/revert", nil, nil)
	moved := out["migration"].(map[string]any)
	l.want(moved["retyped"] == 2.0 && moved["repointed"] == 2.0, "moved back: %v", out)
	l.want(l.held() == apart, "undone: %s", l.held())
	made = l.obj("GET", "/ui/ontology/duplicates", nil, nil)["merged"].([]any)
	l.want(len(made) == 0, "still listed: %v", made)
}

// TestAnUndoLeavesWhatCameLater undoes a merge after another entity was filed under the class that stayed, and after
// one that had moved was filed somewhere else.
func TestAnUndoLeavesWhatCameLater(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_partner", "label": "partner"})
	cs := l.merge()
	l.entity("Initech")
	globex := ""
	for _, e := range l.wb().membersOf("cls_account") {
		if e["name"] == "Globex" {
			globex = e["id"].(string)
		}
	}
	l.do(200, "POST", "/ui/entities/retype", nil, map[string]any{"ids": []any{globex}, "class_id": "cls_partner"})
	l.obj("POST", "/changesets/"+cs+"/revert", nil, nil)
	w := l.wb()
	l.want(len(w.membersOf("cls_account")) == 2 && len(w.membersOf("cls_client")) == 1 &&
		len(w.membersOf("cls_partner")) == 1, "account %v, client %v, partner %v", w.membersOf("cls_account"),
		w.membersOf("cls_client"), w.membersOf("cls_partner"))
}

// TestAppliedProposalMovesTheEntities applies a proposed merge.
func TestAppliedProposalMovesTheEntities(t *testing.T) {
	l := twins(t)
	raw := l.do(201, "POST", "/ui/team/proposals", nil, map[string]any{"title": "One class", "ops": []any{
		map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"}}})
	l.do(200, "POST", "/ui/team/proposals/"+idRe.FindString(string(raw))+"/apply", nil, map[string]any{})
	l.want(strings.HasPrefix(l.held(), "account=3 client=0"), "applied: %s", l.held())
}

// TestMergePreview says what moves, what is in both and what does not fit, without changing anything.
func TestMergePreview(t *testing.T) {
	l := twins(t)
	v := l.obj("GET", "/ui/ontology/merge", map[string]string{"source": "cls_client", "target": "cls_account"}, nil)
	l.want(v["kind"] == "class" && v["moves"] == 2.0 && fmt.Sprint(v["same_names"]) == "[Acme Corp]", "classes: %v", v)
	l.want(len(v["shared"].([]any)) == 0, "no name is shared: %v", v["shared"])
	v = l.obj("GET", "/ui/ontology/merge", map[string]string{"source": "prp_places", "target": "prp_seats"}, nil)
	l.want(v["kind"] == "property" && v["moves"] == 2.0 && strings.Contains(fmt.Sprint(v["warnings"]), "will not fit"),
		"properties: %v", v)
	l.want(l.held() == apart, "a preview changed something: %s", l.held())
	l.ops(map[string]any{"op": "add_alias", "target": "prp_places", "alias": "Seats"})
	v = l.obj("GET", "/ui/ontology/merge", map[string]string{"source": "cls_client", "target": "cls_account"}, nil)
	l.want(len(v["shared"].([]any)) == 1, "seats is in both: %v", v["shared"])
	for _, q := range []map[string]string{{"source": "cls_client", "target": "cls_client"},
		{"source": "cls_client", "target": "prp_seats"}} {
		l.do(400, "GET", "/ui/ontology/merge", q, nil)
	}
	l.do(404, "GET", "/ui/ontology/merge", map[string]string{"source": "cls_none", "target": "cls_client"}, nil)
}

// TestKeptApart offers two classes of one name, and not again once a person said that they are different.
func TestKeptApart(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_clients", "label": "clientele", "aliases": []any{"clients"}})
	of := map[string]string{"of": "cls_clients"}
	pairs := l.obj("GET", "/ui/ontology/duplicates", of, nil)["pairs"].([]any)
	l.want(len(pairs) == 1, "pairs: %v", pairs)
	l.obj("POST", "/ui/ontology/keep-apart", nil, map[string]any{"a": "cls_clients", "b": "cls_client"})
	pairs = l.obj("GET", "/ui/ontology/duplicates", of, nil)["pairs"].([]any)
	l.want(len(pairs) == 0, "kept apart and still offered: %v", pairs)
}
