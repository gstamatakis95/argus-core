// Tests of how many numbered things are shown as one, in the list and in the graph.

package rest

import (
	"fmt"
	"testing"
)

// folded serves incidents 1 to n that affect Checkout, incident 1 also Search, and one incident with a name.
func folded(t *testing.T, n int) (client, map[string]string) {
	t.Helper()
	l, _ := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_incident", "label": "incident"},
		map[string]any{"op": "add_property", "id": "prp_affects", "label": "affects", "domain": "cls_incident",
			"range": "cls_account", "kind": "object", "cardinality": "many"})
	ids := map[string]string{"Checkout": l.entity("Checkout"), "Search": l.entity("Search")}
	affects := func(name, what string) {
		l.do(201, "POST", "/ui/facts", nil, map[string]any{"subject_id": ids[name], "property_id": "prp_affects",
			"object_id": ids[what]})
	}
	for i := range n {
		name := fmt.Sprintf("#incident-%d", 100+i)
		ids[name] = l.typed(name, "cls_incident")
		affects(name, "Checkout")
	}
	affects("#incident-100", "Search")
	ids["The big outage"] = l.typed("The big outage", "cls_incident")
	affects("The big outage", "Checkout")
	return l, ids
}

// typed adds an entity of a class.
func (l client) typed(name, class string) string {
	l.t.Helper()
	raw := l.do(201, "POST", "/ui/entities", nil, map[string]any{"name": name, "class_id": class})
	return idRe.FindString(string(raw))
}

// drawn are the names of the nodes of a graph.
func (l client) drawn(params map[string]string) map[string]map[string]any {
	l.t.Helper()
	out := map[string]map[string]any{}
	for _, n := range l.obj("GET", "/ui/instances/graph", params, nil)["nodes"].([]any) {
		m := n.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

// TestManyNumberedThingsAreOneRow folds the list, opens a class, and finds one by its number.
func TestManyNumberedThingsAreOneRow(t *testing.T) {
	l, _ := folded(t, foldFrom)
	list := func(params map[string]string) map[string]any { return l.obj("GET", "/ui/entities", params, nil) }
	l.want(list(nil)["total"] == 16.0 && list(nil)["folded"] == nil, "without fold the list is whole: %v", list(nil))
	page := list(map[string]string{"fold": "true"})
	l.want(page["total"] == 4.0, "only names are left: %v", page["total"])
	l.want(fmt.Sprint(page["folded"]) == "[map[class:incident class_id:cls_incident n:12]]", "folded: %v",
		page["folded"])
	open := list(map[string]string{"fold": "true", "class_id": "cls_incident"})
	l.want(open["total"] == 13.0, "an opened class is whole: %v", open["total"])
	common := open["common"].([]any)
	l.want(len(common) == 1 && common[0].(map[string]any)["name"] == "Checkout" &&
		common[0].(map[string]any)["n"] == 12.0, "what they share: %v", common)
	one := list(map[string]string{"fold": "true", "q": "incident-100"})["items"].([]any)
	l.want(len(one) == 1 && one[0].(map[string]any)["about"] == "affects Checkout, affects Search", "found: %v", one)
}

// TestAFewNumberedThingsStay leaves a short series as it is.
func TestAFewNumberedThingsStay(t *testing.T) {
	l, _ := folded(t, foldFrom-1)
	page := l.obj("GET", "/ui/entities", map[string]string{"fold": "true"}, nil)
	l.want(page["total"] == 15.0 && page["folded"] == nil, "a short series stays: %v", page)
}

// TestManyNumberedThingsAreOneNode folds the graph, opens a class, hides it, and walks from a focus.
func TestManyNumberedThingsAreOneNode(t *testing.T) {
	l, ids := folded(t, foldFrom)
	l.want(len(l.drawn(nil)) == 15, "without fold every thing is drawn")
	got := l.drawn(map[string]string{"fold": "true"})
	l.want(len(got) == 4 && got["incident (12)"]["folded"] == 12.0 && got["The big outage"]["folded"] == 0.0,
		"one node stands for the numbered: %v", got)
	got = l.drawn(map[string]string{"fold": "true", "unfold": "cls_incident"})
	l.want(len(got) == 15, "an opened class is drawn whole: %d", len(got))
	got = l.drawn(map[string]string{"fold": "true", "hide": "fold:cls_incident"})
	l.want(len(got) == 2, "the node can be hidden: %v", got)
	got = l.drawn(map[string]string{"fold": "true", "focus": ids["Checkout"]})
	l.want(len(got) == 3 && got["incident (12)"] != nil, "around a hub they are one: %v", got)
	got = l.drawn(map[string]string{"fold": "true", "focus": ids["Search"]})
	l.want(len(got) == 2 && got["#incident-100"] != nil, "a single neighbour is itself: %v", got)
	got = l.drawn(map[string]string{"fold": "true", "focus": ids["#incident-100"]})
	l.want(len(got) == 3 && got["#incident-100"]["focus"] == true, "the focus is never folded: %v", got)
}
