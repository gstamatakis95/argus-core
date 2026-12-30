// Tests of counting the filed documents, against a count of every single row.

package taxonomies

import (
	"cmp"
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
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// filedAtRandom files 300 documents in none to three places each, and returns their rows.
func filedAtRandom(t *testing.T) (*worker, []store.Row) {
	t.Helper()
	x, err := db.Open(t.Context(), "memory://", Schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Migrate(t.Context(), store.Migrations(), Migrations()); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), x, scope.Scope{Tenant: "filed", Namespace: strings.ToLower(t.Name())}, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	tree := shape.NewTree(shape.Plan{}, []shape.Subject{{ID: "a"}, {ID: "b"}, {ID: "a1", Parent: "a"},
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
		Measures: shape.Measure(w.t, docs, nil, 300), Shared: sharedIn(w.t, docs)}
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
