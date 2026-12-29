// Tests of the grouping: which texts go together, what is said about the groups, and that the same texts always give
// the same groups.

package grouping

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// standard is the standard algorithm for patterns.
func standard(t *testing.T) Patterner {
	t.Helper()
	p, err := Patterns.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// grown is texts taken in one after the other.
func grown(p Patterner, texts []string) *Forest {
	c := p.Open()
	for i, s := range texts {
		c.Weigh(c.Add(p.Wording(s)), 1)
		if i%50 == 7 {
			c.Forest()
		}
	}
	return c.Forest()
}

// lines are texts of two patterns, 8 and 6 of them, and two that are like no other.
func lines() []string {
	var out []string
	names := strings.Fields("alice bob carol dimitra erik fatima hana ivan")
	for i, n := range names {
		out = append(out, fmt.Sprintf("Access denied for user %s from 10.0.0.%d because the session expired", n,
			i))
	}
	for i := range 6 {
		out = append(out, fmt.Sprintf("Backup job %x finished after %d seconds and wrote %d files to the archive",
			0xab12c+i*7919, i*31, i*977))
	}
	return append(out, "The quarterly planning meeting moves to the large room",
		"Καλημέρα από την Αθήνα, όλα πάνε καλά")
}

// TestPatterns groups texts by wording, measures the groups and names them.
func TestPatterns(t *testing.T) {
	texts := lines()
	f := grown(standard(t), texts)
	gs := f.Cut(0.4)
	if len(gs) != 4 || gs[0].Texts != 8 || gs[1].Texts != 6 || gs[3].Texts != 1 {
		t.Fatalf("groups %+v", gs)
	}
	g := gs[0]
	if g.Spread > 0.1 || g.Gap < 0.9 || g.Separation < 0.9 {
		t.Errorf("measures %+v", g.Measures)
	}
	if gs[3].Separation != 0 {
		t.Errorf("a text on its own stands apart by %v", gs[3].Separation)
	}
	name := f.Tell(texts[slices.Index(f.Of, g.Medoid)], f.Fixed(g), f.Frequencies()).Name
	if name != "Access denied for user […] from […] because the session expired" {
		t.Errorf("name %q", name)
	}
	if n := len(f.Cut(1)); n > 4 {
		t.Errorf("%d groups at the largest distance", n)
	}
	if !reflect.DeepEqual(gs, grown(standard(t), texts).Cut(0.4)) {
		t.Error("the same texts give other groups")
	}
	if none := grown(standard(t), nil).Cut(0.4); len(none) != 0 {
		t.Errorf("groups of nothing: %v", none)
	}
}

// TestCutNests checks that a larger distance only joins groups.
func TestCutNests(t *testing.T) {
	var texts []string
	for i := range 120 {
		words := strings.Fields("the service on host web failed to read the table orders in time and gave up at once")
		words[i%7+3], words[i%5+9] = "x"+string(rune('a'+i%11)), "y"+string(rune('a'+i%4))
		texts = append(texts, strings.Join(words, " "))
	}
	f := grown(standard(t), texts)
	before := f.Cut(0)
	for _, d := range []float64{0.1, 0.3, 0.5, 0.7, 0.9, 1} {
		now := f.Cut(d)
		in := map[int]int{}
		for g := range now {
			for _, l := range now[g].Leaves {
				in[l] = g
			}
		}
		for _, g := range before {
			for _, l := range g.Leaves {
				if in[l] != in[g.Leaves[0]] {
					t.Fatalf("a group of the distance before is split at %v", d)
				}
			}
		}
		if len(now) > len(before) {
			t.Fatalf("%d groups at %v, more than %d", len(now), d, len(before))
		}
		before = now
	}
}

// TestManyWordings keeps every text when a neighbourhood has more wordings than are compared.
func TestManyWordings(t *testing.T) {
	var texts []string
	for i := range 60 {
		code := strings.Repeat(string(rune('a'+i%26)), i/26+1)
		texts = append(texts, "the nightly import of the orders table failed with code "+code+" and stopped")
	}
	f := grown(SharedWords{Run: 3, Varied: 1000, Words: 100, Compared: 5, Alike: 0.35}, texts)
	if n := len(f.Leaves); n > 5 {
		t.Errorf("%d wordings are compared", n)
	}
	n := 0
	for _, g := range f.Cut(0.9) {
		n += g.Texts
	}
	if n != len(texts) {
		t.Errorf("%d texts in groups, want %d", n, len(texts))
	}
}

// TestForget takes texts out again and leaves the groups as if they had never been there.
func TestForget(t *testing.T) {
	texts := lines()
	c := standard(t).Open()
	for _, s := range texts {
		c.Weigh(c.Add(standard(t).Wording(s)), 1)
	}
	c.Forest()
	for i := range texts[:8] {
		c.Weigh(i, 0)
	}
	f := c.Forest()
	gs := f.Cut(0.4)
	if len(gs) != 3 || gs[0].Texts != 6 || f.Texts != len(texts)-8 || f.Of[0] != -1 {
		t.Errorf("groups %+v", gs)
	}
}

// circle are points around some directions of a plane, n for each, that hardly differ.
func circle(n int, angles ...float64) Points {
	p := Points{Dims: 2}
	for i := range n {
		for _, a := range angles {
			x := a + 0.02*float64(i%5)
			p.Vectors = append(p.Vectors, Dense([]float32{float32(math.Cos(x)), float32(math.Sin(x))}))
			p.Texts = append(p.Texts, 1+i%3)
		}
	}
	return p
}

// TestTopics finds the right number of topics and measures them.
func TestTopics(t *testing.T) {
	by, err := Topics.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := circle(30, 0, 1.5, 3)
	if n := Suggest(p, by); n != 3 {
		t.Errorf("suggested %d topics, want 3", n)
	}
	cs := by.Centres(p, 3)
	of := make([]int, len(p.Vectors))
	for i, v := range p.Vectors {
		of[i], _ = Closest(v, cs)
	}
	ts := Describe(p, of, len(cs))
	if len(ts) != 3 {
		t.Fatalf("%d topics", len(ts))
	}
	for _, x := range ts {
		if len(x.Points) != 30 || x.Spread > 0.01 || x.Separation < 0.95 || x.Gap < 0.8 || x.Nearest < 0 {
			t.Errorf("topic %+v", x.Measures)
		}
	}
	if !reflect.DeepEqual(cs, by.Centres(p, 3)) {
		t.Error("the same points give other centres")
	}
}

// TestMerged makes a topic of small groups that lie side by side, and leaves the one that is far away alone.
func TestMerged(t *testing.T) {
	p := circle(10, 0, 0.2, 0.4, 3)
	at := func(angle float64) []float32 { return []float32{float32(math.Cos(angle)), float32(math.Sin(angle))} }
	got := merged(p, [][]float32{at(3), at(0), at(0.2), at(0.4), at(1.7)}, 2)
	if len(got) != 2 {
		t.Fatalf("%d topics", len(got))
	}
	of := p.Assign(got)
	for i, g := range of {
		if want := of[0]; (g == want) != (i%4 < 3) {
			t.Errorf("point %d is in topic %d", i, g)
		}
	}
}

// TestFewPoints asks for more topics than there are points.
func TestFewPoints(t *testing.T) {
	by, err := Topics.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(by.Centres(circle(1, 0, 1), 9)); n != 2 {
		t.Errorf("%d topics of two points", n)
	}
	if n := len(by.Centres(Points{}, 3)); n != 0 {
		t.Errorf("%d topics of nothing", n)
	}
	if n := Suggest(circle(1, 0), by); n != 1 {
		t.Errorf("suggested %d topics for one point", n)
	}
}

// TestSeparation compares the quick silhouette with the one that compares every pair.
func TestSeparation(t *testing.T) {
	p := circle(12, 0, 0.6, 2)
	of := make([]int, len(p.Vectors))
	for i := range of {
		of[i] = i % 3
	}
	for i, got := range separations(p, of, 3, 1) {
		sum, n := make([]float64, 3), make([]float64, 3)
		for j, v := range p.Vectors {
			w := float64(p.Texts[j])
			sum[of[j]] += w * (1 - v.Dot(p.Vectors[i].Val))
			n[of[j]] += w
		}
		own, other := sum[of[i]]/(n[of[i]]-1), math.Inf(1)
		for g := range sum {
			if g != of[i] {
				other = min(other, sum[g]/n[g])
			}
		}
		if want := (other - own) / max(own, other); math.Abs(got-want) > 1e-3 {
			t.Fatalf("point %d: %v, want %v", i, got, want)
		}
	}
}

// readWords numbers the words of a text.
func readWords(w *Words, s string) []int32 {
	var out []int32
	for _, x := range strings.Fields(s) {
		out = append(out, w.add(x))
	}
	return out
}

// TestWordVectors puts texts on one subject closer than others, and names the subjects.
func TestWordVectors(t *testing.T) {
	w := newWords()
	var texts [][]int32
	for _, s := range []string{"the invoice and the payment", "the payment of an invoice", "the login and the password",
		"the password of a login"} {
		texts = append(texts, readWords(w, s))
	}
	one := []int{1, 1, 1, 1}
	vs, dims := WordVectors(texts, one, w)
	near, far := make([]float32, dims), make([]float32, dims)
	vs[1].addTo(near, 1)
	vs[2].addTo(far, 1)
	if vs[0].Dot(near) <= vs[0].Dot(far) {
		t.Errorf("%v is not above %v", vs[0].Dot(near), vs[0].Dot(far))
	}
	got := TellingWords(texts, one, []int{0, 0, 1, 1}, 2, 2, w)
	if !reflect.DeepEqual(got, [][]string{{"invoice", "payment"}, {"login", "password"}}) {
		t.Errorf("words %v", got)
	}
}

// TestParameters refuses values that cannot work.
func TestParameters(t *testing.T) {
	for _, bad := range []map[string]any{{"run": 0}, {"varied": 1}, {"compared": 100000}} {
		if _, err := Patterns.Build(struct{}{}, algo.Spec{Params: bad}, nil); err == nil {
			t.Errorf("%v is taken", bad)
		}
	}
	for _, bad := range []map[string]any{{"restarts": 0}, {"sample": 1}, {"small": 0}} {
		if _, err := Topics.Build(struct{}{}, algo.Spec{Params: bad}, nil); err == nil {
			t.Errorf("%v is taken", bad)
		}
	}
}

// TestSplit cuts texts that are in parts. One part has the groups of all, and with two parts no group crosses the
// border.
func TestSplit(t *testing.T) {
	texts := lines()
	f := grown(standard(t), texts)
	shares := func(part func(text int) int) []Share {
		n := map[[2]int]int{}
		for i := range texts {
			if p := part(i); p >= 0 {
				n[[2]int{p, f.Of[i]}]++
			}
		}
		out := []Share{}
		for k, texts := range n {
			out = append(out, Share{k[0], k[1], texts})
		}
		return out
	}
	for _, distance := range []float64{0.1, 0.4, 0.9, 1} {
		if one := f.Split(shares(func(int) int { return 0 })); !reflect.DeepEqual(one.Cut(distance), f.Cut(distance)) {
			t.Errorf("one part has other groups at %v", distance)
		}
	}
	two := f.Split(shares(func(i int) int { return min(i%3, 2) - 1 }))
	if two.Texts != 10 {
		t.Errorf("%d texts are in parts", two.Texts)
	}
	for _, g := range two.Cut(0.4) {
		if g.Texts > 3 || g.Nearest >= 0 && g.Gap == 0 {
			t.Errorf("a group crosses the border: %+v", g)
		}
	}
}
