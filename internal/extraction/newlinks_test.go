// Relations that the documents state rarely: taken in when they are the only link between two kinds of things.

package extraction

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// linksBetween lists the relations found from one class to another, by label.
func linksBetween(t *testing.T, be Backend, lines []string, from, to string) map[string][]string {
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
	if got := linksBetween(t, lineReader{NewHeuristic()}, owns, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated twice: %v", got)
	}
	once := owns[:len(owns)-1]
	if got := linksBetween(t, lineReader{NewHeuristic()}, once, "team", "tool"); len(got) != 0 {
		t.Errorf("a link stated once: %v", got)
	}
	two := append(once[:len(once):len(once)], "Team 2:team | looks after | Tool 2:tool")
	if got := linksBetween(t, lineReader{NewHeuristic()}, two, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated once in each of two wordings: %v", got)
	}
	known := append(often[:len(often):len(often)], "Client 0:client | rents | Tool 1:tool",
		"Client 1:client | rents | Tool 2:tool")
	if got := linksBetween(t, lineReader{NewHeuristic()}, known, "client", "tool"); len(got) != 1 {
		t.Errorf("a rare wording for a link that is there: %v", got)
	}
}

// oneJudge reads lines, groups nothing by itself and gives one verdict on every two relations.
type oneJudge struct {
	lineReader
	verdict string
	conf    float64
}

// CanonTypes keeps every type word.
func (oneJudge) CanonTypes(_ context.Context, types []TypeWord, _ int) (map[string]TypeCanon, error) {
	out := map[string]TypeCanon{}
	for _, w := range types {
		out[w.Label] = TypeCanon{Canonical: w.Label, Kind: "class"}
	}
	return out, nil
}

// CanonPredicates keeps every wording.
func (oneJudge) CanonPredicates(_ context.Context, preds []PredWording, _ int) (map[string]PredCanon, error) {
	out := map[string]PredCanon{}
	for _, p := range preds {
		out[p.Key] = PredCanon{Canonical: p.Key}
	}
	return out, nil
}

// ConsensusSamples is one reading.
func (oneJudge) ConsensusSamples() int { return 1 }

// SameConcept gives the verdict.
func (j oneJudge) SameConcept(context.Context, ConceptCard, ConceptCard) (string, float64, error) {
	return j.verdict, j.conf, nil
}

// TestRareWordingsAreAsked joins a rare wording to another relation only when a model says that they mean the same. A
// model that says different means it, also with a low confidence.
func TestRareWordingsAreAsked(t *testing.T) {
	var lines []string
	for i := range 6 {
		lines = append(lines, fmt.Sprintf("Client %d:client | buys | Tool %d:tool", i, i%3),
			fmt.Sprintf("Agent %d:agent | works in | Team %d:team", i, i%3))
	}
	lines = append(lines, "Client 0:client | returns | Tool 1:tool", "Team 0:team | fights | Agent 5:agent",
		"Team 1:team | owns | Tool 0:tool", "Team 2:team | dislikes | Tool 2:tool")
	for _, c := range []struct {
		verdict string
		conf    float64
		joined  bool
	}{{"different", 0.1, false}, {"different", 0.9, false}, {"broader", 0.9, false}, {"same", 0.5, false},
		{"same", 0.9, true}, {"narrower", 0.9, true}} {
		be := oneJudge{lineReader{NewHeuristic()}, c.verdict, c.conf}
		for _, l := range [][3]string{{"client", "tool", "returns"}, {"agent", "team", "~fights"},
			{"team", "tool", ""}} {
			got := linksBetween(t, be, lines, l[0], l[1])
			var aliases []string
			for _, as := range got {
				aliases = append(aliases, as...)
			}
			named := l[2] == "" || slices.Contains(aliases, l[2])
			if len(got) != 1 || (len(aliases) > 0) != c.joined || c.joined && !named {
				t.Errorf("%s %.1f, %s to %s: %v", c.verdict, c.conf, l[0], l[1], got)
			}
		}
	}
}
