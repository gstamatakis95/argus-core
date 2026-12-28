// Tests of facts about things that nothing links to what a question names, and of the passages that places are in.

package search_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// TestAskFindsFactsNothingLinksToTheName asks with the name of a thing that no fact links to anything and the words of
// other facts. The recipe of Ask finds those facts, the standard one keeps to the neighbourhood, which has none.
func TestAskFindsFactsNothingLinksToTheName(t *testing.T) {
	env, b := open(t)
	if _, err := env.K.Store().Insert(env.Ctx, knowledge.Entities, store.Row{"id": "ent_alone",
		"name": "Quetzalcoatl", "norm": "quetzalcoatl", "status": "active"}); err != nil {
		t.Fatal(err)
	}
	for recipe, found := range map[string]bool{"ask": true, "default": false} {
		got := must(t, b, search.Request{Q: "Quetzalcoatl seat count", Kinds: []string{"facts"}, Recipe: recipe,
			Trace: true})
		if as := got["anchors"].([]map[string]any); len(as) != 1 || as[0]["id"] != "ent_alone" {
			t.Fatal("the walk starts from the name", as)
		}
		if n := len(got["results"].([]map[string]any)); (n > 0) != found {
			t.Errorf("%s: %d facts", recipe, n)
		}
	}
}

// TestPassagesAtPlaces finds the passage around a place once, in the order asked, and leaves out what is not there.
func TestPassagesAtPlaces(t *testing.T) {
	env, b := open(t)
	c := env.World.Chunks
	doc, other := c[1]["doc_id"].(string), c[0]["doc_id"].(string)
	got, err := b.P.X.PassagesAt(env.Ctx, []search.Place{{DocID: doc}, {DocID: "doc_none"}, {DocID: other},
		{DocID: doc}, {DocID: other, Start: 1 << 20}})
	if err != nil || len(got) != 2 || got[0]["doc_id"] != doc || got[1]["doc_id"] != other || got[0]["text"] == "" {
		t.Fatal(got, err)
	}
}
