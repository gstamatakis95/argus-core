// Tests of what the class of a thing rests on: the text itself before the label of a speaker, and more documents
// before fewer.

package extraction

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// callers is a population with the unrelated classes "call participant" and "adjuster" and one above "adjuster".
func callers() *population {
	person := "person"
	return &population{o: &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"caller":   {ID: "caller", Label: "call participant", Status: "active"},
		"person":   {ID: "person", Label: "person", Status: "active"},
		"adjuster": {ID: "adjuster", Label: "adjuster", Status: "active", Parent: &person}}},
		clsIx: map[string]string{"call participant": "caller", "adjuster": "adjuster", "person": "person"},
		stats: map[string]int{}, ents: map[string]*pent{}, entIx: map[string][]*pent{}, refIx: map[string][]*pent{}}
}

// TestSaidBeforeLabel takes the class a text gives before the one of a speaker's label, unless they are on one branch.
func TestSaidBeforeLabel(t *testing.T) {
	label := func(name, cls string) Mention { return Mention{Text: name, TypeLabel: cls, Speaker: true} }
	for _, c := range []struct {
		why   string
		in    DocExtraction
		class string
		said  bool
	}{
		{"labels alone", DocExtraction{Mentions: []Mention{label("Ann", "call participant")}}, "caller", false},
		{"a fact says more", DocExtraction{Mentions: []Mention{label("Ann", "call participant"),
			label("Ann", "call participant")}, Facts: []*RawFact{{Subject: "Ann", SubjectType: "adjuster"}}},
			"adjuster", true},
		{"a mention says more", DocExtraction{Mentions: []Mention{label("Ann", "call participant"),
			{Text: "Ann", TypeLabel: "adjuster"}}}, "adjuster", true},
		{"a label is more specific", DocExtraction{Mentions: []Mention{label("Ann", "adjuster"),
			{Text: "Ann", TypeLabel: "person"}}}, "adjuster", true},
	} {
		pp := callers()
		s := &docState{pp: pp, types: map[string]map[string]int{}, surface: map[string]string{},
			said: map[string]bool{}}
		pp.typesOf(&c.in, s)
		if k := textutil.EntityKey("Ann"); s.docType(k) != c.class || s.said[k] != c.said {
			t.Errorf("%s: %s, said %v", c.why, s.docType(k), s.said[k])
		}
	}
}

// TestMoreDocumentsDecide lets the class that more documents state win over the first one, never on a label alone and
// never against a person.
func TestMoreDocumentsDecide(t *testing.T) {
	type read struct {
		cls  string
		said bool
	}
	for _, c := range []struct {
		why    string
		reads  []read
		locked bool
		want   string
	}{
		{"labels first", []read{{"caller", false}, {"caller", false}, {"adjuster", true}}, false, "adjuster"},
		{"one against one", []read{{"caller", true}, {"adjuster", true}}, false, "caller"},
		{"two against one", []read{{"caller", true}, {"adjuster", true}, {"adjuster", true}}, false, "adjuster"},
		{"labels last", []read{{"adjuster", true}, {"caller", false}, {"caller", false}}, false, "adjuster"},
		{"a person decided", []read{{"caller", false}, {"adjuster", true}}, true, "caller"},
	} {
		pp, id := callers(), ""
		for _, r := range c.reads {
			got, _, err := pp.resolve(context.Background(), "Ann Lee", r.cls, r.said)
			if err != nil || (id != "" && got != id) {
				t.Fatalf("%s: %q after %q, %v", c.why, got, id, err)
			}
			id = got
			pp.ents[id].locked = c.locked
		}
		if got := pp.ents[id].class; got != c.want {
			t.Errorf("%s: %s, want %s", c.why, got, c.want)
		}
	}
}

// TestInLabel tells the name in front of a turn from the same name inside one and from a table cell.
func TestInLabel(t *testing.T) {
	body := "Ann Lee: Hi, this is Ann Lee: your adjuster.\n| Ann Lee: x |\nNo turn here"
	for at, want := range map[int]bool{0: true, 21: false, 47: false, 58: false} {
		if got := inLabel(&Document{SourceType: "transcript", Body: body}, at, at+7); got != want {
			t.Errorf("%d: %v", at, got)
		}
	}
}

// TestEntityTypeFromText takes the ends of a relation from what the text says of a person, not from the label in front
// of the turns, however often it stands there.
func TestEntityTypeFromText(t *testing.T) {
	d := &Discovery{t2c: map[string]string{"call participant": "caller", "adjuster": "adjuster"},
		cl: map[string]*cluster{"caller": {}, "adjuster": {}}}
	dx := &DocExtraction{DocID: "call"}
	for range 9 {
		dx.Mentions = append(dx.Mentions, Mention{Text: "Ann", TypeLabel: "call participant", Speaker: true},
			Mention{Text: "Leo", TypeLabel: "call participant", Speaker: true})
	}
	dx.Facts = []*RawFact{{Subject: "Claim 1", Predicate: "handled by", Object: "Ann", HasObject: true,
		ObjectType: "adjuster"}}
	dx.Mentions = append(dx.Mentions, Mention{Text: "Ann", TypeLabel: "adjuster"})
	d.observe([]*DocExtraction{dx})
	ann, leo := d.etype(textutil.EntityKey("Ann")), d.etype(textutil.EntityKey("Leo"))
	if ann != "adjuster" || leo != "caller" {
		t.Errorf("Ann is a %s and Leo a %s", ann, leo)
	}
}
