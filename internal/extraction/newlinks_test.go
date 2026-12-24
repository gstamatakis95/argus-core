// Relations that the documents state rarely: taken in when they are the only link between two kinds of things.

package extraction

import (
	"context"
	"fmt"
	"testing"
)

// linksBetween lists the relations found from one class to another, by label.
func linksBetween(t *testing.T, lines []string, from, to string) map[string][]string {
	t.Helper()
	ctx, docs, reg := context.Background(), lineDocs(lines), openRegistry(t)
	if _, err := newDiscovery(docs, reg, nil, lineReader{NewHeuristic()}, DefaultParams()).
		Run(ctx, docs.Order, "", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, p := range o.ActiveProperties("object") {
		if o.Classes[p.Domain].Label == from && o.Classes[p.Range].Label == to {
			out[p.Label] = p.Aliases
		}
	}
	return out
}

// TestRareLinks takes in the only link between two kinds once two pairs state it, in one wording or in two.
func TestRareLinks(t *testing.T) {
	var often []string
	for i := range 6 {
		often = append(often, fmt.Sprintf("Client %d:client | buys | Tool %d:tool", i, i%3),
			fmt.Sprintf("Agent %d:agent | works in | Team %d:team", i, i%3))
	}
	owns := append(often[:len(often):len(often)], "Team 0:team | owns | Tool 0:tool",
		"Team 1:team | owns | Tool 1:tool")
	if got := linksBetween(t, owns, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated twice: %v", got)
	}
	once := owns[:len(owns)-1]
	if got := linksBetween(t, once, "team", "tool"); len(got) != 0 {
		t.Errorf("a link stated once: %v", got)
	}
	two := append(once[:len(once):len(once)], "Team 2:team | looks after | Tool 2:tool")
	if got := linksBetween(t, two, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated once in each of two wordings: %v", got)
	}
	known := append(often[:len(often):len(often)], "Client 0:client | rents | Tool 1:tool",
		"Client 1:client | rents | Tool 2:tool")
	if got := linksBetween(t, known, "client", "tool"); len(got) != 1 {
		t.Errorf("a rare wording for a link that is there: %v", got)
	}
}
