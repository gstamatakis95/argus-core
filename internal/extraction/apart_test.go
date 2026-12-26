// When type words that name mostly the same things stay two classes.

package extraction

import (
	"context"
	"strings"
	"testing"
)

// TestKeepsApart lets an unsure answer not split one group of people into two classes.
func TestKeepsApart(t *testing.T) {
	for _, c := range []struct {
		verdict string
		sure    float64
		want    bool
	}{{"broader", 0.45, false}, {"broader", 0.6, true}, {"narrower", 0.9, true}, {"different", 0.45, false},
		{"different", 0.9, true}, {"same", 0.9, false}} {
		if got := keepsApart(c.verdict, c.sure); got != c.want {
			t.Errorf("%s %.2f: %v", c.verdict, c.sure, got)
		}
	}
}

// verdicts answers every question about two concepts alike and keeps what it was shown.
type verdicts struct {
	*Heuristic
	verdict string
	sure    float64
	shown   [][2]ConceptCard
}

// SameConcept gives the fixed verdict.
func (v *verdicts) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	v.shown = append(v.shown, [2]ConceptCard{a, b})
	return v.verdict, v.sure, nil
}

// bodyDocs reads documents from memory by their id. Nothing else of the port is used here.
type bodyDocs struct {
	Docs
	body map[string]string
}

// Document is the document of an id, nil when there is none.
func (m bodyDocs) Document(_ context.Context, id string) (*Document, error) {
	body, ok := m.body[id]
	if !ok {
		return nil, nil
	}
	return &Document{ID: id, Body: body}, nil
}

// byWord answers each question by the labels it shows.
type byWord struct {
	*Heuristic
	answers map[string]string
	sure    map[string]float64
}

// SameConcept gives the answer for the two labels, whichever comes first.
func (w byWord) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	k := min(a.Label, b.Label) + "/" + max(a.Label, b.Label)
	return w.answers[k], w.sure[k], nil
}

// handlers is a grouping where "adjuster" and "claims handler" are one already and "agent" names people that only the
// two together cover.
func handlers(be Backend) *wordGroups {
	d := &Discovery{backend: be, types: map[string]*typeObs{}, surface: map[string]*counter[string]{},
		p: DefaultParams()}
	for word, people := range map[string][]string{"adjuster": {"bruno", "farah", "stefan"},
		"claims handler": {"dana", "hannah"}, "agent": {"bruno", "dana", "hannah"},
		"claim": {"c1", "c2", "c3"}} {
		t := d.typesGet(word)
		t.labels.add(word, 1)
		for _, p := range people {
			t.inst[p] = true
			d.surf(p).add(p, 1)
		}
	}
	d.types["adjuster"].definition = "A person who assesses claims."
	d.docs = bodyDocs{body: map[string]string{
		"call": "Good morning.\nBruno is the adjuster on your file.\nHannah will call."}}
	d.types["adjuster"].docs["call"], d.types["adjuster"].docs["gone"] = true, true
	d.types["agent"].docs["call"] = true
	g := &wordGroups{groups: newGroups[string](), d: d, hinted: map[[2]string]bool{}}
	for _, k := range []string{"adjuster", "agent", "claim", "claims handler"} {
		g.add(k)
	}
	g.union("adjuster", "claims handler", false)
	return g
}

// TestGroupsThatShareInstances asks about two groups for the same people, with what the sources say and the names both
// have, and joins them only on a clear yes. Groups that share nothing, or that a rule keeps apart, are not asked about.
func TestGroupsThatShareInstances(t *testing.T) {
	for _, c := range []struct {
		verdict string
		sure    float64
		want    bool
	}{{"same", 0.9, true}, {"same", 0.5, false}, {"broader", 0.4, false}, {"different", 0.9, false}} {
		be := &verdicts{Heuristic: NewHeuristic(), verdict: c.verdict, sure: c.sure}
		g := handlers(be)
		g.joinSharing(context.Background())
		if g.same("agent", "claims handler") != c.want || g.same("agent", "claim") {
			t.Errorf("%s %.1f: groups %v", c.verdict, c.sure, g.roots())
		}
		if len(be.shown) != 1 {
			t.Fatalf("%s: %d questions, want one", c.verdict, len(be.shown))
		}
		if q := be.shown[0]; q[1].Definition == "" || len(q[0].Examples) != 3 || q[0].Examples[0] != "bruno" {
			t.Errorf("the question shows %+v", q)
		} else if a, b := cardText(q[0]), cardText(q[1]); !strings.Contains(a, "documents: "+madeUp) ||
			!strings.Contains(b, "also called: claims handler") ||
			!strings.Contains(b, "documents: Bruno is the adjuster on your file.") {
			t.Errorf("the model reads\n%s\n%s", a, b)
		}
	}
	be := &verdicts{Heuristic: NewHeuristic(), verdict: "same", sure: 0.9}
	g := handlers(be)
	g.hinted[[2]string{"agent", "adjuster"}] = true
	if g.joinSharing(context.Background()); len(be.shown) != 0 || g.same("agent", "adjuster") {
		t.Errorf("a source says one is a kind of the other, and they were joined: %v", g.roots())
	}
}

// TestOneWordDoesNotJoinTwoKinds has a label that fits adjusters and people alike. It joins the surer one, and the two
// that differ stay apart.
func TestOneWordDoesNotJoinTwoKinds(t *testing.T) {
	be := byWord{NewHeuristic(), map[string]string{"adjuster/agent": "same", "agent/person": "same",
		"adjuster/person": "narrower"}, map[string]float64{"adjuster/agent": 0.7, "agent/person": 0.6,
		"adjuster/person": 0.85}}
	g := handlers(be)
	person := g.d.typesGet("person")
	person.labels.add("person", 1)
	for _, p := range []string{"bruno", "farah", "stefan", "dana", "hannah", "ana", "leo"} {
		person.inst[p] = true
	}
	g.add("person")
	g.d.types["adjuster"].inst["zoe"], g.d.types["adjuster"].inst["max"] = true, true
	person.docs["call"] = true
	if g.joinSharing(context.Background()); !g.same("agent", "adjuster") || g.same("person", "adjuster") {
		t.Errorf("groups %v", g.roots())
	}
}

// TestMadeUpLabelNeedsMore joins no label that no document uses when it covers others as well, whatever the answer.
func TestMadeUpLabelNeedsMore(t *testing.T) {
	be := &verdicts{Heuristic: NewHeuristic(), verdict: "same", sure: 0.9}
	g := handlers(be)
	g.d.types["agent"].inst["policyholder"] = true
	if g.joinSharing(context.Background()); len(be.shown) != 1 || g.same("agent", "adjuster") {
		t.Errorf("groups %v after %d questions", g.roots(), len(be.shown))
	}
}

// TestWordAt finds whole words and their plurals.
func TestWordAt(t *testing.T) {
	for text, want := range map[string]int{"my agent called": 3, "two agents": 4, "reagent": -1, "agent": 0,
		"agentless, an agent": 14, "": -1} {
		if got := wordAt(text, "agent"); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}
