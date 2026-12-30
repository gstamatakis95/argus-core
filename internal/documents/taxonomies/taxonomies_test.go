// Tests of the counts behind the pictures: the periods, the shares and what subjects have in common.

package taxonomies

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestCalendar takes periods that are few enough, and counts documents in them.
func TestCalendar(t *testing.T) {
	for _, c := range []struct {
		first, last, every, from string
		n                        int
	}{
		{"2026-03-04", "2026-03-04", "day", "2026-03-04", 1},
		{"2026-03-01", "2026-03-24", "day", "2026-03-01", 24},
		{"2026-03-04", "2026-05-04", "week", "2026-03-02", 10},
		{"2025-03-04", "2026-05-04", "month", "2025-03-01", 15},
		{"2022-02-04", "2026-05-04", "quarter", "2022-01-01", 18},
		{"2010-02-04", "2026-05-04", "year", "2010-01-01", 17},
		{"1800-02-04", "2026-05-04", "year", "2003-01-01", 24},
	} {
		days := map[string]int{c.last: 1, "": 1}
		days[c.first]++
		got := calendarOf(days)
		if got.every != c.every || len(got.days) != c.n || got.days[0] != c.from {
			t.Errorf("%s to %s: %v", c.first, c.last, got)
		}
		n := got.count(days)
		if sum := n[0] + n[len(n)-1]; sum != 2 && len(n) > 1 || n[len(n)-1] == 0 {
			t.Errorf("%s to %s: counted %v", c.first, c.last, n)
		}
	}
	if got := calendarOf(map[string]int{"": 1}); len(got.count(map[string]int{"": 1})) != 0 {
		t.Error("periods without a day")
	}
}

// TestShared counts a document where its ways through the tree part, once.
func TestShared(t *testing.T) {
	tree := NewTree(Plan{}, []Subject{{ID: "a"}, {ID: "b"}, {ID: "a1", Parent: "a"},
		{ID: "a2", Parent: "a"}}, nil, 0)
	got := sharedIn(tree, map[string][]string{"a1": {"x", "y"}, "a2": {"x", "y"}, "b": {"x"}, "a": {"z"}, "": {"w"}})
	if want := []shared{{"a1", "a2", 2}, {"a", "b", 1}}; !slices.Equal(got, want) {
		t.Errorf("shared %v, not %v", got, want)
	}
}

// Tests of counting the filed documents, against a count of every single row.

// filedAtRandom files 300 documents in none to three places each, and returns their rows.
func filedAtRandom(t *testing.T) (*worker, []store.Row) {
	t.Helper()
	x, err := db.Open(t.Context(), "memory://", Schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Migrate(t.Context(), Migrations()...); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), x, scope.Scope{Tenant: "filed", Namespace: strings.ToLower(t.Name())}, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	tree := NewTree(Plan{}, []Subject{{ID: "a"}, {ID: "b"}, {ID: "a1", Parent: "a"},
		{ID: "a2", Parent: "a"}, {ID: "a11", Parent: "a1"}, {ID: "empty"}}, nil, 0)
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same documents every time
	var rows []store.Row
	for d := range 300 {
		in := []string{"a", "b", "a1", "a2", "a11", "gone"}
		r.Shuffle(len(in), func(i, j int) { in[i], in[j] = in[j], in[i] })
		if in = in[:max(0, r.IntN(5)-1)]; len(in) == 0 {
			in = []string{""}
		}
		day := ""
		if d%7 > 0 {
			day = fmt.Sprintf("2026-%02d-%02d", 1+r.IntN(12), 1+r.IntN(28))
		}
		for _, id := range in {
			rows = append(rows, store.Row{"taxonomy_id": "tax", "subject_id": id, "doc_id": fmt.Sprintf("d%03d", d),
				"day": day, "score": float64(r.IntN(9)) / 10, "found_by": byArgus, "quote": "", "from_at": 0,
				"to_at": 0, "step": int64(1)})
		}
	}
	severally(rows)
	if err := st.InsertMany(t.Context(), filings, rows); err != nil {
		t.Fatal(err)
	}
	return &worker{st: st, id: "tax", t: tree}, rows
}

// oneOf are the documents of some rows in some subjects, each once.
func oneOf(rows []store.Row, in []string) map[string]string {
	out := map[string]string{}
	for _, r := range rows {
		if slices.Contains(in, store.Str(r, "subject_id")) {
			out[store.Str(r, "doc_id")] = store.Str(r, "day")
		}
	}
	return out
}

// TestCountsAreThoseOfTheRows compares the counts and measures of a tree with those of the single rows.
func TestCountsAreThoseOfTheRows(t *testing.T) {
	w, rows := filedAtRandom(t)
	got, err := w.stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	docs, days := map[string][]string{}, map[string]int{}
	for _, r := range rows {
		docs[store.Str(r, "subject_id")] = append(docs[store.Str(r, "subject_id")], store.Str(r, "doc_id"))
		days[store.Str(r, "day")] = 1
	}
	c := calendarOf(days)
	want := stats{Documents: 300, Filed: len(oneOf(rows, []string{"a", "b", "a1", "a2", "a11", "gone"})),
		Here: map[string]int{}, Below: map[string]int{}, Growth: map[string][]int{}, Every: c.every,
		Periods:  c.starts(),
		Measures: Measure(w.t, docs, nil, 300), Shared: sharedIn(w.t, docs)}
	for _, id := range []string{"a", "b", "a1", "a2", "a11"} {
		in := oneOf(rows, w.t.Below(id))
		want.Here[id], want.Below[id] = len(docs[id]), len(in)
		on := map[string]int{}
		for _, day := range in {
			on[day]++
		}
		want.Growth[id] = c.count(on)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("counted\n%+v, not\n%+v", got, want)
	}
	if want.Measures.InMany == 0 || want.Measures.InMany == 1 || len(want.Shared) == 0 {
		t.Errorf("the documents test little: %+v", want)
	}
}

// TestPagesOfASubject reads the documents of subjects page by page: each once, those that fit best first.
func TestPagesOfASubject(t *testing.T) {
	w, rows := filedAtRandom(t)
	for _, in := range [][]string{{""}, {"a1"}, {"a", "a1", "a2", "a11"}, {"empty"}} {
		where := of("tax", expr.In("subject_id", in...))
		score := map[string]float64{}
		for _, r := range rows {
			if id := store.Str(r, "doc_id"); slices.Contains(in, store.Str(r, "subject_id")) {
				score[id] = max(score[id], store.Float(r, "score"))
			}
		}
		var want []string
		for id := range score {
			want = append(want, id)
		}
		slices.SortFunc(want, func(a, b string) int {
			return cmp.Or(cmp.Compare(score[b], score[a]), cmp.Compare(a, b))
		})
		n, err := different(t.Context(), w.st, where)
		if err != nil || n != len(want) {
			t.Fatalf("%v has %d documents, not %d: %v", in, n, len(want), err)
		}
		for _, first := range []int{0, 1, n / 2, n, n + 9} {
			got, err := best(t.Context(), w.st, where, first)
			if err != nil || len(got) != min(first, n) {
				t.Fatalf("the first %d of %v are %d: %v", first, in, len(got), err)
			}
			for i, r := range got {
				if store.Str(r, "doc_id") != want[i] {
					t.Fatalf("number %d of %v is %v, not %s", i, in, r, want[i])
				}
			}
		}
	}
}

// Tests of the algorithms that arrange groups with a model.

// saying is a stand-in for a model that always gives the same answer.
type saying string

// Ask gives the answer.
func (s saying) Ask(_ context.Context, _ string, _ any, _ map[string]any, out any) error {
	return json.Unmarshal([]byte(s), out)
}

// TestGroupsWithNothingInCommon makes no subject of the groups that a model leaves out, and keeps the draft by words
// when it leaves out all of them.
func TestGroupsWithNothingInCommon(t *testing.T) {
	c, _ := kinds(t)
	groups := standardGroups
	groups.Least = 2
	plain, err := groups.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil || len(finest(plain)) < 3 {
		t.Fatalf("the draft by words has %d subjects, %v", len(plain), err)
	}
	a := Arrange{Groups: groups, Examples: 1, ask: saying(`{"subjects": [{"label": "Money", "groups": [0, 1]}]}`)}
	got, err := a.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil || len(got) != 1 || got[0].Label != "Money" || len(got[0].Texts) == 0 {
		t.Errorf("%s %v", outlined(got), err)
	}
	a.ask = saying(`{"subjects": []}`)
	if got, err = a.Build(t.Context(), c, Plan{Depth: 2}); err != nil || outlined(got) != outlined(plain) {
		t.Errorf("%s %v, want %s", outlined(got), err, outlined(plain))
	}
}

// Tests of the algorithms that need no model: filing, names, families of groups, upkeep and measures.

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
	var top []*Branch
	for _, g := range groups {
		top = append(top, &Branch{Texts: g})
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
	low := &Branch{Label: "low", Texts: []int{3}}
	mid := &Branch{Label: "mid", Texts: []int{2, 1}, Under: []*Branch{low, nil}}
	got, err := Tidy([]*Branch{{Label: "top", Under: []*Branch{mid}}, {Label: "empty"}}, 4, 2)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if !slices.Equal(got[0].Texts, []int{1, 2, 3}) || got[0].Under[0].Under != nil {
		t.Errorf("top has %v, and the level below the last is %v", got[0].Texts, got[0].Under[0].Under)
	}
	if _, err := Tidy([]*Branch{{Texts: []int{4}}}, 4, 2); err == nil {
		t.Error("a text that is not there")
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
