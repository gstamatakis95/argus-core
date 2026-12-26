// Relations that the documents state rarely: taken in when they are the only link between two kinds of things.

package extraction

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// linksBetween lists the relations found from one class to another, by label.
func linksBetween(t *testing.T, lines []string, from, to string) map[string][]string {
	t.Helper()
	return linksRead(t, lineReader{NewHeuristic()}, lines, from, to)
}

// linksRead is linksBetween with a given reader.
func linksRead(t *testing.T, be Backend, lines []string, from, to string) map[string][]string {
	t.Helper()
	ctx, docs, reg := context.Background(), lineDocs(lines), openRegistry(t)
	if _, err := newDiscovery(docs, reg, nil, be, DefaultParams()).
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

// asked reads lines like lineReader and answers whether two relations mean the same, as a model would.
type asked struct {
	lineReader
	verdict string
}

// CanonTypes leaves every type word as it is.
func (asked) CanonTypes(context.Context, []TypeWord, int) (map[string]TypeCanon, error) {
	return nil, nil
}

// CanonPredicates leaves every wording as it is.
func (asked) CanonPredicates(context.Context, []PredWording, int) (map[string]PredCanon, error) {
	return nil, nil
}

// ConsensusSamples is one answer per question.
func (asked) ConsensusSamples() int { return 1 }

// SameConcept gives the fixed verdict on relations and leaves classes to the rules.
func (a asked) SameConcept(ctx context.Context, x, y ConceptCard) (string, float64, error) {
	if x.kind() == "class" {
		return a.lineReader.SameConcept(ctx, x, y)
	}
	return a.verdict, 0.9, nil
}

// TestRareWordingIsAsked puts a rare relation under the only known one unless the model says they differ.
func TestRareWordingIsAsked(t *testing.T) {
	var lines []string
	for i := range 6 {
		lines = append(lines, fmt.Sprintf("Person %d:person | wears | Dress %d:dress", i, i%3))
	}
	lines = append(lines, "Person 0:person | seeks | Dress 1:dress")
	for verdict, want := range map[string]bool{"different": false, "narrower": true} {
		got := linksRead(t, asked{lineReader{NewHeuristic()}, verdict}, lines, "person", "dress")
		if len(got) != 1 || slices.Contains(got["wears"], "seeks") != want {
			t.Errorf("%s: %v, want seeks under wears: %v", verdict, got, want)
		}
	}
}
