// Tests of themes: what the Leiden method finds, that themes follow the facts and keep their ids, and what is reported.
package knowledge

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// planted groups of things: areas of parts of members, linked more inside a part than an area, and more inside an area
// than outside.
func nested(areas, parts, members int) (Links, []int, []int) {
	r := rand.New(rand.NewPCG(1, 2))
	n := areas * parts * members
	g, area, part := Links{Nodes: n}, make([]int, n), make([]int, n)
	for v := range n {
		part[v], area[v] = v/members, v/(members*parts)
	}
	for a := range n {
		for b := range a {
			chance := 0.0005
			if area[a] == area[b] {
				chance = 0.03
			}
			if part[a] == part[b] {
				chance = 0.6
			}
			if r.Float64() < chance {
				g.A, g.B, g.Weight = append(g.A, int32(a)), append(g.B, int32(b)), append(g.Weight, 1)
			}
		}
	}
	return g, area, part
}

// agreement is the share of the pairs that are together in either grouping that are together in both.
func agreement(of []int32, truth []int) float64 {
	both, either := 0, 0
	for a := range of {
		for b := range a {
			x, y := of[a] == of[b], truth[a] == truth[b]
			if x && y {
				both++
			}
			if x || y {
				either++
			}
		}
	}
	return float64(both) / float64(either)
}

// TestLeidenFindsLevels finds planted areas on the broadest level and their parts on a finer one, every time the same.
func TestLeidenFindsLevels(t *testing.T) {
	g, area, part := nested(6, 5, 12)
	l := leiden{Largest: 14, Resolution: 1, Depth: 6}
	got := l.Levels(g, nil)
	failIf(t, len(got) < 2, "levels: %d", len(got))
	if x := agreement(got[0], area); x < 0.9 {
		t.Errorf("areas: %.2f", x)
	}
	if x := agreement(got[1], part); x < 0.9 {
		t.Errorf("parts: %.2f", x)
	}
	if !reflect.DeepEqual(got, l.Levels(g, nil)) {
		t.Error("a second run differs")
	}
	again := l.Levels(g, got)
	if x := agreement(again[0], ints(got[0])); x < 1 {
		t.Errorf("from its own result it goes elsewhere: %.2f", x)
	}
}

// ints turns group numbers into the type of planted ones.
func ints(of []int32) []int {
	out := make([]int, len(of))
	for i, x := range of {
		out[i] = int(x)
	}
	return out
}

// TestLeidenLevelsAreNested checks that a finer group lies in one broader one, that every group hangs together, and
// that nothing is lost, also on graphs with no links.
func TestLeidenLevelsAreNested(t *testing.T) {
	for seed := range uint64(20) {
		r := rand.New(rand.NewPCG(seed, 9))
		g := Links{Nodes: 60}
		for range int(seed) * 8 {
			g.A, g.B = append(g.A, int32(r.IntN(60))), append(g.B, int32(r.IntN(60)))
			g.Weight = append(g.Weight, float64(1+r.IntN(3)))
		}
		levels := leiden{Largest: 4, Resolution: 1, Depth: 6}.Levels(g, nil)
		for l, of := range levels {
			for v, x := range of {
				if l == 0 && x < 0 || l > 0 && x >= 0 && levels[l-1][v] < 0 {
					t.Fatalf("seed %d: %d is in group %d of level %d", seed, v, x, l)
				}
			}
			if l > 0 && !inside(of, levels[l-1]) {
				t.Fatalf("seed %d: a group of level %d lies in two", seed, l)
			}
			if !together(g, of) {
				t.Fatalf("seed %d: a group of level %d falls apart", seed, l)
			}
		}
	}
}

// inside tells whether each finer group lies in one broader group.
func inside(fine, broad []int32) bool {
	in := map[int32]int32{}
	for v, x := range fine {
		if y, ok := in[x]; x >= 0 && ok && y != broad[v] {
			return false
		}
		in[x] = broad[v]
	}
	return true
}

// together tells whether the links inside each group connect all of it.
func together(g Links, of []int32) bool {
	root := make([]int32, g.Nodes)
	for i := range root {
		root[i] = int32(i)
	}
	find := func(v int32) int32 {
		for root[v] != v {
			v = root[v]
		}
		return v
	}
	for i := range g.A {
		if of[g.A[i]] == of[g.B[i]] {
			root[find(g.A[i])] = find(g.B[i])
		}
	}
	at := map[int32]int32{}
	for v, x := range of {
		if y, ok := at[x]; x >= 0 && ok && y != find(int32(v)) {
			return false
		}
		at[x] = find(int32(v))
	}
	return true
}

// TestLeidenStaysWithWhatWasThere finds groups, links one new thing to one of them, and expects every other thing where
// it was. A group that loses all links between two halves becomes two.
func TestLeidenStaysWithWhatWasThere(t *testing.T) {
	g, _, _ := nested(4, 3, 8)
	l := leiden{Largest: 10, Resolution: 1, Depth: 6}
	first := l.Levels(g, nil)
	g.Nodes++
	n := int32(g.Nodes - 1)
	g.A, g.B, g.Weight = append(g.A, n, n), append(g.B, 0, 1), append(g.Weight, 1, 1)
	for level, of := range l.Levels(g, longer(first)) {
		same := slices.Equal(inOrder(of[:n]), inOrder(first[level]))
		failIf(t, !same || of[n] != of[0], "level %d moved: %v, was %v", level, of, first[level])
	}
	halves := Links{Nodes: 6, A: []int32{0, 1, 0, 3, 4, 3}, B: []int32{1, 2, 2, 4, 5, 5},
		Weight: []float64{1, 1, 1, 1, 1, 1}}
	of := l.Levels(halves, [][]int32{{0, 0, 0, 0, 0, 0}})[0]
	failIf(t, !slices.Equal(inOrder(of), []int32{0, 0, 0, 1, 1, 1}), "two halves with no link: %v", of)
}

// longer adds a node without a group to every level.
func longer(levels [][]int32) [][]int32 {
	out := make([][]int32, len(levels))
	for i, of := range levels {
		out[i] = append(slices.Clone(of), -1)
	}
	return out
}

// inOrder numbers groups in the order they turn up, so that two ways to number the same groups are equal.
func inOrder(of []int32) []int32 {
	out := slices.Clone(of)
	tidy(out)
	return out
}

// circles makes two circles of accounts that share features, and one fact between them.
func circles(t *testing.T) *env {
	var names []string
	for _, side := range []string{"East", "West"} {
		for i := range 4 {
			names = append(names, fmt.Sprint(side, i))
		}
	}
	e := newEnv(t, nil)
	for _, n := range names {
		e.entity(n, "c_acc")
		e.entity("F"+n, "c_feature")
	}
	for i, a := range names {
		for j, b := range names {
			if i/4 == j/4 {
				e.put(raw{s: a, p: "p_uses", o: "F" + b, from: fmt.Sprintf("2024-01-%02d", 1+j%4)})
			}
		}
	}
	e.put(raw{s: "East0", p: "p_uses", o: "FWest0", from: "2024-02-01"})
	return e
}

// TestThemesFollowTheFacts finds the themes on the first read, keeps them while nothing changes, and finds them again
// after a change, where what stayed the same keeps its id.
func TestThemesFollowTheFacts(t *testing.T) {
	e := circles(t)
	first := must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	failIf(t, first.Total != 2 || len(first.Items) != 2 || first.Entities != 16, "themes: %+v", first)
	again := must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	failIf(t, again.MadeAt != first.MadeAt || !again.Current, "found again though nothing changed: %s %s %t",
		first.MadeAt, again.MadeAt, again.Current)
	must(e.k.st.Update(e.ctx, themeRuns, nil, "", store.Row{"took_ms": 0}))
	e.entity("East9", "c_acc")
	for i := range 4 {
		e.put(raw{s: "East9", p: "p_uses", o: fmt.Sprint("FEast", i), from: "2024-03-01"})
	}
	now := must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	failIf(t, now.MadeAt == first.MadeAt || now.Entities != 17, "not found again: %+v", now)
	ids := func(l *ThemeList) []string {
		out := []string{l.Items[0].ID, l.Items[1].ID}
		slices.Sort(out)
		return out
	}
	failIf(t, !slices.Equal(ids(first), ids(now)), "ids changed from %v to %v", ids(first), ids(now))
	of := must(e.k.ListThemes(e.ctx, ThemeQuery{EntityID: e.ids["East9"]}))
	failIf(t, of.Items[0].Size != 9 || of.Items[0].Level != 0, "theme of the new one: %+v", of.Items[0])
}

// TestThemesRest leaves themes that took long to find as they are for a while, and says that they are not current.
func TestThemesRest(t *testing.T) {
	e := circles(t)
	must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	must(e.k.st.Update(e.ctx, themeRuns, nil, "", store.Row{"took_ms": 60_000}))
	e.put(raw{s: "East1", p: "p_uses", o: "FWest1", from: "2024-02-01"})
	got := must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	failIf(t, got.Current || got.Total != 2, "themes: %+v", got)
}

// TestThemesOfThePast shows the themes as they were, and writes nothing.
func TestThemesOfThePast(t *testing.T) {
	e := circles(t)
	must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	kept := e.all(ThemeMembers)
	past := store.WithView(e.ctx, bitemporal.Point{ValidAt: "2024-01-02"})
	got := must(e.k.ListThemes(past, ThemeQuery{}))
	failIf(t, got.Total != 2 || got.Entities != 12, "themes of the past: %+v", got)
	r := must(e.k.Theme(past, got.Items[0].ID))
	failIf(t, r.Size != 6 || len(r.Findings) == 0, "report of the past: %+v", r)
	failIf(t, !reflect.DeepEqual(kept, e.all(ThemeMembers)), "a look at the past changed the themes")
}

// TestThemeReport says what a theme is about, with findings that rest on facts inside it.
func TestThemeReport(t *testing.T) {
	e := circles(t)
	mail := e.fact(planted{s: "East0", p: "p_email", o: "a@east.example", status: "asserted", quote: "a@east.example"})
	e.put(raw{s: "East1", p: "p_uses", o: "FWest1", from: "2024-01-05", negated: true})
	of := must(e.k.ListThemes(e.ctx, ThemeQuery{EntityID: e.ids["East0"]}))
	r := must(e.k.Theme(e.ctx, of.Items[0].ID))
	wantIn(t, r.Summary, "8 linked entities (account and feature)", "16 facts from 4 documents")
	failIf(t, len(r.Findings) != maxFindings && len(r.Findings) < 4, "findings: %+v", r.Findings)
	failIf(t, len(r.Members) != 8 || r.Rating != 10, "report: %+v", r)
	told := false
	for _, f := range r.Findings {
		failIf(t, len(f.FactIDs) == 0 || strings.Contains(f.Text, "West"), "finding: %+v", f)
		told = told || slices.Contains(f.FactIDs, mail)
	}
	failIf(t, !told, "the address is not told: %+v", r.Findings)
	_, err := e.k.Theme(e.ctx, "thm_none")
	errIf(t, err == nil, "a theme that is not there is reported")
}

// TestThemesStayInTheirNamespace finds nothing of one namespace in another.
func TestThemesStayInTheirNamespace(t *testing.T) {
	e := circles(t)
	must(e.k.ListThemes(e.ctx, ThemeQuery{}))
	other := must(e.k.For(e.ctx, scope.Scope{Tenant: "default", Namespace: "other"}))
	got := must(other.ListThemes(e.ctx, ThemeQuery{}))
	failIf(t, got.Total != 0 || got.Entities != 0 || len(got.Items) != 0, "themes of another namespace: %+v", got)
}

// TestWrittenReport keeps the report of a model while its facts stay the same, and drops it with a purge.
func TestWrittenReport(t *testing.T) {
	e := circles(t)
	doc := e.doc("2024-01-01")
	mail := e.fact(planted{s: "East0", p: "p_email", o: "a@east.example", status: "asserted", quote: "a@east.example"})
	must(e.k.AddEvidence(e.ctx, "assertion", mail, Span{DocID: doc, End: 14, Quote: "a@east.example"}))
	id := must(e.k.ListThemes(e.ctx, ThemeQuery{EntityID: e.ids["East0"]})).Items[0].ID
	_, err := e.k.WriteTheme(e.ctx, id, nil)
	errIf(t, err == nil, "a report is written without a model")
	finding := func(text string, facts ...any) any { return map[string]any{"text": text, "facts": facts} }
	said := map[string]any{"title": "The east", "summary": "Accounts of the east.", "rating": 12, "why": "Many.",
		"findings": []any{finding("All use the same.", 1, 2), finding("Made up.", 9999), finding("No fact.")}}
	gen := &fakeGen{answers: map[string]map[string]any{"You write the report": said}}
	e.k.judge = llmJudge{Gen: gen}
	before := must(e.k.Theme(e.ctx, id))
	failIf(t, !before.CanWrite || before.Written != nil, "before: %+v", before)
	r := must(e.k.WriteTheme(e.ctx, id, nil))
	w := r.Written
	failIf(t, w == nil || w.Title != "The east" || w.Rating != 10 || len(w.Findings) != 1 || w.Model != "fast" ||
		len(w.Findings[0].FactIDs) != 2, "the report is %+v", w)
	wantIn(t, gen.reqs[0].GetMessages()[0].GetContent()[0].GetText(), "8 linked entities", "a@east.example")
	failIf(t, must(e.k.Theme(store.WithView(e.ctx, bitemporal.Point{ValidAt: "2024-03-01"}), id)).Written != nil,
		"a look at the past shows a report of today")
	said["findings"] = []any{finding("No fact.")}
	_, err = e.k.WriteTheme(e.ctx, id, nil)
	errIf(t, err == nil, "a report that rests on nothing is kept")
	failIf(t, must(e.k.Theme(e.ctx, id)).Written == nil, "a failed one took the place of the good one")
	e.put(raw{s: "East1", p: "p_uses", o: "FEast1", from: "2024-01-09", negated: true})
	now := must(e.k.Theme(e.ctx, id))
	failIf(t, now.Written != nil || !now.Outdated, "its facts changed: %+v", now)
	must(e.k.PurgeText(e.ctx, []string{doc}))
	failIf(t, len(e.all(themeReports)) != 0, "the words of a purged document are still there")
}
