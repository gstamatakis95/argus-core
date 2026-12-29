// Tests that what people corrected reaches the extraction prompt in words, and never by an id.

package extraction

import (
	"regexp"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// taught is the schema part of the extraction prompt as the ontology and the corrections are now.
func (w *jobWorld) taught() string {
	w.t.Helper()
	o, err := w.reg.Ontology(w.ctx, "")
	if err != nil {
		w.t.Fatal(err)
	}
	v, err := SchemaViewOf(w.ctx, o, w.k.Review(), true, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return schemaText(v, false)
}

// rule keeps one more rule.
func (w *jobWorld) rule(kind string, payload map[string]any) {
	w.t.Helper()
	if _, err := w.k.Review().AddRule(w.ctx, kind, payload, "ann", "review"); err != nil {
		w.t.Fatal(err)
	}
}

// change changes the ontology.
func (w *jobWorld) change(op registry.Op) {
	w.t.Helper()
	if _, err := w.reg.Change(w.ctx, []registry.Op{op}, "human", "ann", ""); err != nil {
		w.t.Fatal(err)
	}
}

// has checks that the prompt holds each text.
func has(t *testing.T, prompt string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(prompt, s) {
			t.Errorf("the prompt lacks %s:\n%s", s, prompt)
		}
	}
}

// ids matches the ids of classes, properties and entities.
var ids = regexp.MustCompile(`\b(p_works|c_person|c_company|(ent|cls|prp)_\w+)\b`)

// TestCorrectionsReachTheModelInWords corrects a status, an object and a class, and follows a new label.
func TestCorrectionsReachTheModelInWords(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	got := w.read(answers(text, nil), text, "2026-05-01")
	if len(got) != 1 {
		t.Fatalf("read %v", got)
	}
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := w.k.EditFact(w.ctx, store.Str(got[0], "id"), knowledge.FactEdit{ObjectID: bolt}, "ann", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.EditFact(w.ctx, fixed, knowledge.FactEdit{AssertionStatus: "negated"}, "ann", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.Retype(w.ctx, bolt, "c_person", "ann"); err != nil {
		t.Fatal(err)
	}
	w.change(registry.Op{"op": "rename", "target": "p_works", "label": "is employed by"})
	p := w.taught()
	has(t, p, `"object": "Acme", "property": "is employed by", "quote": "Alice works for Acme."`,
		`"object": "Bolt", "property": "is employed by"`,
		`"status": "negated", "subject": "Alice", "verdict": "corrected"`,
		`{"class": "person", "name": "Bolt"}`)
	if id := ids.FindString(p); id != "" || strings.Contains(p, "nil") {
		t.Errorf("the prompt holds the id %q:\n%s", id, p)
	}
}

// TestOldAndOutdatedCorrections reads corrections kept with ids only, and those about a class or property that is gone.
func TestOldAndOutdatedCorrections(t *testing.T) {
	w := newJobWorld(t)
	for _, o := range []string{"ent_123", "<nil>"} {
		w.rule("fact_example", map[string]any{"property": "p_works", "object": o, "quote": "q " + o,
			"verdict": "corrected"})
	}
	w.rule("fact_example", map[string]any{"property": "prp_gone", "quote": "Lost.", "verdict": "reject"})
	w.rule("type_example", map[string]any{"class": "cls_gone", "name": "Nobody"})
	p := w.taught()
	has(t, p, `{"property": "works for", "quote": "q ent_123", "verdict": "corrected"}`)
	if strings.Contains(p, "Lost.") || strings.Contains(p, "Nobody") || strings.Contains(p, `"object"`) {
		t.Errorf("the prompt teaches what is gone:\n%s", p)
	}
}

// TestRejectedNames keeps rejected classes and properties apart, and drops a name that is in use again.
func TestRejectedNames(t *testing.T) {
	w := newJobWorld(t)
	w.rule("forbid_type", map[string]any{"label": "team"})
	w.rule("forbid_type", map[string]any{"label": "person"})
	w.rule("forbid_property", map[string]any{"label": "has thing"})
	w.rule("forbid_property", map[string]any{"label": "works for"})
	has(t, w.taught(), "never use them as a type: team\n", "never use them as a predicate: has thing")
}
