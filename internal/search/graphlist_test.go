// Test of the list that orders what was found by its distance from what a question names.

package search

import (
	"slices"
	"testing"
)

// TestGraphListPutsTheBetterMatchFirst checks that the closest come first, that those as far away keep the order of
// the other lists, and that what was not reached is left out.
func TestGraphListPutsTheBetterMatchFirst(t *testing.T) {
	got := ranked{Docs: map[string]Doc{}}
	for _, id := range []string{"a", "b", "c", "far"} {
		got.Docs[id] = Doc{"id": id}
	}
	reach := &Reach{Nodes: map[string]int{"a": 1, "b": 1, "c": 0}}
	lists := map[string][]string{"lexical": {"far", "b", "a", "c"}, "vector": {"far", "c", "x", "y", "a"}}
	if ids := graphList("entities", got, lists, reach); !slices.Equal(ids, []string{"c", "b", "a"}) {
		t.Fatal(ids)
	}
}
