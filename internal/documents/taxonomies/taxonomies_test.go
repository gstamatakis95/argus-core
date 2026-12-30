// Tests of the counts behind the pictures: the periods, the shares and what subjects have in common.

package taxonomies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
)

// Tests of counting the filed documents, against a count of every single row.

// Tests of the algorithms that arrange groups with a model.

// Tests of the algorithms that need no model: filing, names, families of groups, upkeep and measures.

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

// Tests of drafting from the top down, with a stand-in that answers as a model could, also wrongly.

// reader is a stand-in for a model. It knows the broad and the narrow topic of a text by its words, and stops after
// some calls when that is set.
type reader struct {
	calls, stop int
	asked       []string
}

// readerKinds are the words of the texts of kinds, with what they are about.
var readerKinds = [][3]string{{"refund", "Payments", "Refunds"}, {"invoice", "Payments", "Invoices"},
	{"courier", "Parcels", "Delivery"}, {"customs", "Parcels", "Customs"}, {"tulip", "Garden", "Tulips"},
	{"password", "", ""}}

// Ask answers both prompts. A level takes one subject at a time, so that the rest needs another call.
func (r *reader) Ask(_ context.Context, prompt string, in any, _ map[string]any, out any) error {
	r.calls++
	r.asked = append(r.asked, prompt)
	if r.stop > 0 && r.calls > r.stop {
		return fmt.Errorf("%w: enough", ErrModel)
	}
	var q struct {
		Above     []string
		Documents []struct{ Text string }
		Topics    []struct {
			N     int
			Topic string
		}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return err
	}
	answer := map[string]any{}
	if prompt == "taxonomies/topics" {
		ds := []map[string]any{{"n": 99, "topic": "Not there"}, {"n": -1, "topic": "Not there"}}
		for n, d := range q.Documents {
			for _, k := range readerKinds {
				if strings.Contains(d.Text, k[0]) {
					ds = append(ds, map[string]any{"n": n, "topic": k[min(len(q.Above), 1)+1]})
				}
			}
		}
		answer["documents"] = ds
	} else {
		first := map[string]any{"label": q.Topics[0].Topic, "definition": " One. ", "other_names": []string{},
			"topics": []int{q.Topics[0].N, 77, -2}}
		answer["subjects"] = []any{first, map[string]any{"label": " ", "topics": []int{1}}}
	}
	if raw, err = json.Marshal(answer); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// outlined is a tree as text, with the number of texts of each subject.
func outlined(ns []*Branch) string {
	var out []string
	for _, n := range ns {
		s := fmt.Sprintf("%s %d", n.Label, len(n.Texts))
		if len(n.Under) > 0 {
			s += " (" + outlined(n.Under) + ")"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// TestTopDown reads all of the texts, then a part of them, and with a model that stops.
func TestTopDown(t *testing.T) {
	c, _ := kinds(t)
	way := standardTopDown
	way.Batch, way.Dense = 7, 10
	draft := func(w TopDown, r *reader) (string, error) {
		w.ask = r
		top, err := w.Build(t.Context(), c, Plan{Depth: 2})
		return outlined(top), err
	}
	whole := "Garden 10, Parcels 20 (Customs 10, Delivery 10), Payments 20 (Invoices 10, Refunds 10)"
	if got, err := draft(way, &reader{}); got != whole || err != nil {
		t.Errorf("the tree is %s, %v", got, err)
	}
	part := way
	part.Sample = 30
	if got, err := draft(part, &reader{}); err != nil || got != "Garden 5, Parcels 10 (Customs 5, Delivery 5), "+
		"Payments 10 (Invoices 5, Refunds 5)" && got != "Parcels 10, Payments 10" {
		t.Errorf("the tree of a sample is %s, %v", got, err)
	}
	if got, err := draft(way, &reader{stop: 13}); !errors.Is(err, ErrModel) ||
		got != "Garden 10, Parcels 20, Payments 20" {
		t.Errorf("a model that stopped after the first level leaves %s, %v", got, err)
	}
	plain, err := standardGroups.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := draft(way, &reader{stop: 3}); !errors.Is(err, ErrModel) || got != outlined(plain) {
		t.Errorf("a model that stopped at once leaves %s, %v", got, err)
	}
	if top, err := way.Build(t.Context(), c, Plan{Depth: 2}); err != nil || outlined(top) != outlined(plain) {
		t.Errorf("without a model the tree is %s, %v", outlined(top), err)
	}
}
