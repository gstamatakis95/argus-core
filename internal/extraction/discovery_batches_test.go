// Consolidating more predicates than one request holds.

package extraction

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// fixedCanon consolidates by rule and records how many rows each request had.
type fixedCanon struct {
	Consolidator
	mu    sync.Mutex
	sizes []int
	drop  string
}

// CanonPredicates puts "owns", "has" and the turned "belongs to" together. It says nothing about the wording to drop.
func (c *fixedCanon) CanonPredicates(_ context.Context, ps []PredWording, _ int) (map[string]PredCanon, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, len(ps))
	out := map[string]PredCanon{}
	for _, p := range ps {
		switch p.Label {
		case c.drop:
		case "owns", "has":
			out[p.Key] = PredCanon{Canonical: "owns"}
		case "belongs to":
			out[p.Key] = PredCanon{Canonical: "owns", Inverse: true}
		default:
			out[p.Key] = PredCanon{Canonical: p.Label, SingleValued: true}
		}
	}
	return out, nil
}

// wordings makes n predicates of their own, and three that mean the same but connect types far apart in the list.
func wordings(n int) []PredWording {
	out := []PredWording{{Key: "owns", Label: "owns", N: 5, SubjectType: "account", ObjectType: "plan"},
		{Key: "has", Label: "has", N: 2, SubjectType: "team", ObjectType: "plan"},
		{Key: "belongs", Label: "belongs to", N: 9, SubjectType: "zone", ObjectType: "account"}}
	for i := range n {
		w := fmt.Sprintf("w%03d", i)
		out = append(out, PredWording{Key: w, Label: w, N: 1, SubjectType: "person", ObjectType: "text"})
	}
	return out
}

// TestLongListsAreComparedInTwoRounds joins wordings that were asked about in different batches.
func TestLongListsAreComparedInTwoRounds(t *testing.T) {
	c := &fixedCanon{}
	got := (&Discovery{}).canonLong(context.Background(), c, wordings(2*canonBatch), 0)
	if len(got) != 2*canonBatch+3 {
		t.Fatalf("%d wordings have an answer", len(got))
	}
	for _, n := range c.sizes {
		if n > canonBatch {
			t.Errorf("a request had %d rows", n)
		}
	}
	if got["owns"].Canonical == got["w000"].Canonical || !got["w000"].SingleValued || got["owns"].SingleValued {
		t.Errorf("owns %+v, w000 %+v", got["owns"], got["w000"])
	}
	seen := map[string]bool{}
	for k, pc := range got {
		if strings.HasPrefix(k, "w") && seen[pc.Canonical] {
			t.Fatalf("%s was joined with another wording", k)
		}
		seen[pc.Canonical] = true
	}
}

// TestShortListsAreAskedOnce leaves a list that fits in one request as it is.
func TestShortListsAreAskedOnce(t *testing.T) {
	c := &fixedCanon{drop: "has"}
	got := (&Discovery{}).canonLong(context.Background(), c, wordings(3), 0)
	if _, ok := got["has"]; ok || len(c.sizes) != 1 || c.sizes[0] != 6 || got["owns"].Canonical != "owns" {
		t.Errorf("requests %v, answers %v", c.sizes, got)
	}
}

// TestRoundsKeepTheDirection joins two groups whose rows were turned in either round.
func TestRoundsKeepTheDirection(t *testing.T) {
	first := map[string]PredCanon{"owns": {Canonical: "owns#0"}, "held by": {Canonical: "owns#0", Inverse: true},
		"belongs to": {Canonical: "in#1"}, "contains": {Canonical: "in#1", Inverse: true},
		"lost": {Canonical: "lost#1"}}
	rows := []PredWording{{Key: "owns", N: 1}, {Key: "held by", N: 7}, {Key: "belongs to", N: 1},
		{Key: "contains", N: 3}, {Key: "lost", N: 1}}
	heads := groupHeads(rows, first)
	if len(heads) != 3 || heads[0].Key != "belongs to" || heads[0].N != 4 || heads[2].Key != "owns" || heads[2].N != 8 {
		t.Fatalf("heads %+v", heads)
	}
	got := throughHeads(first, map[string]PredCanon{"owns": {Canonical: "owns"},
		"belongs to": {Canonical: "owns", Inverse: true}})
	want := map[string]bool{"owns": false, "held by": true, "belongs to": true, "contains": false}
	for k, inv := range want {
		if got[k].Canonical != got["owns"].Canonical || got[k].Inverse != inv {
			t.Errorf("%s: %+v, want turned %v", k, got[k], inv)
		}
	}
	if got["lost"] != first["lost"] {
		t.Errorf("a group without an answer became %+v", got["lost"])
	}
}
