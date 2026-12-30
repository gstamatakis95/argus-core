// Tests of the algorithms that need no model: filing, names, families of groups, upkeep and measures.

package shape

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// shop is a tree as people make it, with nothing learned yet.
func shop() *Tree {
	return NewTree(Plan{Name: "Shop", Depth: 2}, []Subject{
		{ID: "pay", Label: "Payments"},
		{ID: "ref", Parent: "pay", Label: "Refunds", Others: []string{"money back"}},
		{ID: "inv", Parent: "pay", Label: "Invoices", Definition: "Bills and VAT"},
		{ID: "del", Label: "Delivery", Others: []string{"parcel", "courier"}},
	}, nil, 0)
}

// filedUnder files one text and returns the ids of its subjects.
func filedUnder(t *testing.T, tree *Tree, body string) []string {
	t.Helper()
	got, err := standardFiling.File(context.Background(), tree, []Text{{ID: "x", Body: body}})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, p := range got[0] {
		ids = append(ids, p.Subject)
	}
	return ids
}

// TestFilingByWords files texts under a tree that has only names.
func TestFilingByWords(t *testing.T) {
	for body, want := range map[string]string{
		"The courier lost my parcel.":                     "del",
		"Our payments failed, please send the refund.":    "ref",
		"The parrot sings in the morning.":                "",
		"The payments page shows an invoice without VAT.": "inv",
	} {
		if got := strings.Join(filedUnder(t, shop(), body), " "); got != want {
			t.Errorf("%q is under %q, not %q", body, got, want)
		}
	}
}

// TestWithoutAWord takes a word away from a subject.
func TestWithoutAWord(t *testing.T) {
	tree := shop()
	subjects := slices.Clone(tree.Subjects)
	subjects[3].Without = []string{"parcel"}
	tree = NewTree(tree.Plan, subjects, nil, 0)
	if got := filedUnder(t, tree, "A parcel."); len(got) != 0 {
		t.Errorf("filed under %v by a word that was taken away", got)
	}
	if got := filedUnder(t, tree, "The courier."); len(got) != 1 {
		t.Errorf("the other words do not count any more: %v", got)
	}
}

// TestTheQuoteIsInTheText checks that a quote can be found at its place.
func TestTheQuoteIsInTheText(t *testing.T) {
	x := Text{ID: "x", Body: "Grüße aus Köln.\nThe courier lost my parcel yesterday. Kind regards."}
	p := PlaceIn(shop(), "del", x)
	if p.Quote != "The courier lost my parcel yesterday." {
		t.Errorf("quote %q", p.Quote)
	}
	if got := string([]rune(x.Body)[p.Start:p.End]); got != p.Quote {
		t.Errorf("at its place is %q", got)
	}
}

// byWord puts vectors into groups by the first text of each kind: texts of one kind share a word with it.
type byWord struct{}

// Meaning has no model.
func (byWord) Meaning(context.Context, []string) ([][]float32, error) { return nil, nil }

// Groups joins each vector with the first group whose first member shares a word.
func (byWord) Groups(_ context.Context, vs []Vector, _, most int) ([]int, error) {
	var firsts []Vector
	out := make([]int, len(vs))
	for i, v := range vs {
		at := slices.IndexFunc(firsts, func(f Vector) bool {
			return slices.ContainsFunc(f.At, func(w int32) bool { return slices.Contains(v.At, w) })
		})
		if at < 0 && len(firsts) < most {
			at, firsts = len(firsts), append(firsts, v)
		}
		out[i] = max(at, 0)
	}
	return out, nil
}

// kinds are texts of six kinds. The first two share words, and so do the next two.
func kinds(t *testing.T) (*Corpus, [][]int) {
	t.Helper()
	var ts []Text
	groups := make([][]int, 6)
	for g, words := range []string{"money refund bank transfer", "money invoice bank billing",
		"parcel courier street doorbell", "parcel customs street duty", "tulip soil", "password login"} {
		for i := range 10 {
			groups[g] = append(groups[g], len(ts))
			ts = append(ts, Text{ID: fmt.Sprint(g, "-", i), Body: words})
		}
	}
	return NewCorpus(ts, nil, byWord{}), groups
}

// TestGroupsWithTheSameWordsAreAFamily puts groups under a broader subject only when their words are alike.
func TestGroupsWithTheSameWordsAreAFamily(t *testing.T) {
	c, groups := kinds(t)
	if got := c.families(groups, 0.15); len(got) != 4 || len(got[0]) != 2 || len(got[1]) != 2 {
		t.Errorf("families %v", got)
	}
	if got := c.families(groups, 1); len(got) != 6 {
		t.Errorf("groups that are not the same became one family: %v", got)
	}
}

// TestNamesTellSubjectsApart names six groups by their words.
func TestNamesTellSubjectsApart(t *testing.T) {
	c, groups := kinds(t)
	var top []*Node
	for _, g := range groups {
		top = append(top, &Node{Texts: g})
	}
	if err := standardNames.Name(context.Background(), c, Plan{}, top); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, n := range top {
		if n.Label == "" || seen[n.Label] {
			t.Errorf("the name %q is empty or there twice", n.Label)
		}
		seen[n.Label] = true
	}
}

// TestUpkeepByCounts finds two subjects that are one, and one that is empty. A person's empty subject stays.
func TestUpkeepByCounts(t *testing.T) {
	ids := func(from, to int) (out []string) {
		for i := from; i < to; i++ {
			out = append(out, fmt.Sprint("d", i))
		}
		return out
	}
	tree := NewTree(Plan{Depth: 1}, []Subject{{ID: "a", Label: "Refunds"}, {ID: "b", Label: "Reimbursement"},
		{ID: "c", Label: "Parcels"}, {ID: "d", Label: "Nothing"}, {ID: "e", Label: "Hers", ByPerson: true}}, nil, 0)
	f := &Findings{Tree: tree, Docs: map[string][]string{"a": ids(0, 30), "b": ids(5, 30), "c": ids(30, 70)}, All: 70,
		Seen: map[string]int{}}
	ideas, err := standardCounts.Look(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, x := range ideas {
		kinds = append(kinds, x.Title)
	}
	if len(ideas) != 2 || ideas[0].Kind != Merge || ideas[1].Kind != Drop || ideas[1].Subject != "d" {
		t.Errorf("ideas %v", kinds)
	}
}

// TestMeasures counts how good a tree is.
func TestMeasures(t *testing.T) {
	tree := NewTree(Plan{Depth: 2}, []Subject{{ID: "a", Label: "Refund"}, {ID: "b", Parent: "a", Label: "Refunds"},
		{ID: "c", Label: "Parcels"}}, nil, 0)
	m := Measure(tree, map[string][]string{"b": {"1", "2", "3"}, "c": {"3"}}, nil, 4)
	if m.Filed != 0.75 || m.Levels != 2 || m.Repeats == 0 || m.Single != 1 || m.InMany == 0 {
		t.Errorf("measures %+v", m)
	}
}

// TestParametersThatCannotWork are refused.
func TestParametersThatCannotWork(t *testing.T) {
	for _, err := range []error{Groups{}.Check(), WordNames{}.Check(), WordFiling{Close: 2, Most: 1}.Check(),
		Counts{Unfiled: -1}.Check()} {
		if err == nil {
			t.Error("a parameter that cannot work was taken")
		}
	}
	if err := errors.Join(standardGroups.Check(), standardNames.Check(), standardFiling.Check(),
		standardCounts.Check()); err != nil {
		t.Error(err)
	}
}

// TestTidy brings drafts of other algorithms into shape.
func TestTidy(t *testing.T) {
	low := &Node{Label: "low", Texts: []int{3}}
	mid := &Node{Label: "mid", Texts: []int{2, 1}, Under: []*Node{low, nil}}
	got, err := Tidy([]*Node{{Label: "top", Under: []*Node{mid}}, {Label: "empty"}}, 4, 2)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if !slices.Equal(got[0].Texts, []int{1, 2, 3}) || got[0].Under[0].Under != nil {
		t.Errorf("top has %v, and the level below the last is %v", got[0].Texts, got[0].Under[0].Under)
	}
	if _, err := Tidy([]*Node{{Texts: []int{4}}}, 4, 2); err == nil {
		t.Error("a text that is not there")
	}
}
