// Tests of what a prompt shows for one text: the confirmed sentences and the properties that are closest to it.

package extraction

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// flaky is an embedding model that knows two directions, and fails when down.
type flaky struct {
	down bool
	n    int
}

// Name names it.
func (f *flaky) Name() string { return "flaky" }

// Dims is the length of its vectors.
func (f *flaky) Dims() int { return 2 }

// Embed puts texts about water in one direction and all others in the other, in vectors of any length.
func (f *flaky) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.n++
	if f.down {
		return nil, errors.New("down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{1, 9}
		if strings.Contains(t, "river") || strings.Contains(t, "lake") {
			out[i] = []float32{70, 3}
		}
	}
	return out, nil
}

// TestTheNearestTextsComeFirst ranks by words and by meaning, and keeps an order once it was given.
func TestTheNearestTextsComeFirst(t *testing.T) {
	texts, ctx := []string{"the bridge is located in Rome", "the river is long", "the bridge was built"},
		context.Background()
	if got := NewNearest(ctx, nil, texts).Order(ctx, "location of the bridge"); !slices.Equal(got, []int{0, 2, 1}) {
		t.Errorf("by words %v", got)
	}
	if got := NewNearest(ctx, nil, texts).Order(ctx, "Καλημέρα"); len(got) != 0 {
		t.Errorf("nothing in common gave %v", got)
	}
	m := &flaky{}
	near := NewNearest(ctx, m, texts)
	if got := near.Order(ctx, "a lake"); len(got) != 3 || got[0] != 1 {
		t.Errorf("by meaning %v", got)
	}
	m.down = true
	if got := near.Order(ctx, "a lake"); got[0] != 1 || m.n != 2 {
		t.Errorf("the order changed to %v after %d calls", got, m.n)
	}
	if got := near.Order(ctx, "who built it"); !slices.Equal(got, []int{2}) {
		t.Errorf("without the model %v", got)
	}
	if got := NewNearest(ctx, nil, nil).Order(ctx, "x"); len(got) != 0 {
		t.Errorf("no texts gave %v", got)
	}
}

// examples are the solved examples of the world as they are now.
func (w *jobWorld) examples() []Solved {
	w.t.Helper()
	o, err := w.reg.Ontology(w.ctx, "")
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := approvedExamples(w.ctx, w.k, o)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// TestConfirmedSentencesBecomeExamples takes a sentence once a person confirmed every fact of it, in the words that the
// ontology has now, and drops it when a fact of it is open or its property is gone.
func TestConfirmedSentencesBecomeExamples(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	if got := w.examples(); len(got) != 0 {
		t.Fatalf("nobody confirmed %+v", got)
	}
	if err := w.k.AcceptFact(w.ctx, store.Str(fact, "id"), "ann", ""); err != nil {
		t.Fatal(err)
	}
	w.change(registry.Op{"op": "rename", "target": "p_works", "label": "is employed by"})
	got := w.examples()
	want := SolvedFact{Subject: "Alice", SubjectType: "person", Predicate: "is employed by", Object: "Acme",
		ObjectType: "company", Status: "asserted"}
	if len(got) != 1 || got[0].Text != text || got[0].Doc != "d1" || len(got[0].Facts) != 1 || got[0].Facts[0] != want {
		t.Fatalf("examples %+v", got)
	}
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	in := knowledge.FactIn{SubjectID: store.Str(fact, "subject_id"), PropertyID: "p_works", ObjectID: bolt,
		AssertionStatus: "asserted", Confidence: 0.9, Origin: "agent",
		Evidence: []knowledge.Span{{DocID: "d1", Revision: 1, Start: 0, End: utf8.RuneCountInString(text),
			Quote: text}}}
	open, err := w.k.WriteFact(w.ctx, in, knowledge.WriteStats{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 0 {
		t.Errorf("a sentence with an open fact teaches %+v", got)
	}
	if err := w.k.RejectFact(w.ctx, open, "ann", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 1 {
		t.Errorf("after the rejection %+v", got)
	}
	w.change(registry.Op{"op": "deprecate", "target": "p_works"})
	if got := w.examples(); len(got) != 0 {
		t.Errorf("a property that is gone teaches %+v", got)
	}
}

// TestACorrectedFactTeachesTheCorrection shows what a person made of a fact, not what was read.
func TestACorrectedFactTeachesTheCorrection(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.EditFact(w.ctx, store.Str(fact, "id"), knowledge.FactEdit{ObjectID: bolt}, "ann", ""); err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 1 || len(got[0].Facts) != 1 || got[0].Facts[0].Object != "Bolt" {
		t.Errorf("examples %+v", got)
	}
}

// TestSimilarExamplesReachThePrompt shows the closest examples of other documents before the text, the closest last,
// and nothing when the reader shows none.
func TestSimilarExamplesReachThePrompt(t *testing.T) {
	fact := []SolvedFact{{Subject: "x", Predicate: "p", Value: "1", Status: "asserted"}}
	v := &SchemaView{Solved: []Solved{{Doc: "a", Text: "The bridge is in Rome.", Facts: fact},
		{Doc: "b", Text: "The bridge in Paris opened.", Facts: fact}, {Doc: "c", Text: "Sheep eat grass.", Facts: fact},
		{Doc: "mine", Text: "The bridge in Paris is old.", Facts: fact}}}
	cfg := defaultModelConfig()
	b, ch := newModel(nil, cfg), Chunk{DocID: "mine", Text: "A bridge in Paris."}
	_, plain := b.extractPrompts(context.Background(), ch, v, map[string]any{})
	if strings.Contains(plain, "Solved examples") {
		t.Error("examples are shown without being asked for")
	}
	cfg.Examples = 5
	cfg.RunID, cfg.BudgetUSD = "run_1", 2.5
	cfg.Meaning = func(_ context.Context, run string, most float64) (index.Embedder, error) {
		if run != "run_1" || most != 2.5 {
			t.Errorf("the run %q pays up to %v", run, most)
		}
		return nil, errors.New("no model")
	}
	be, stats := newModel(nil, cfg), map[string]any{}
	_, user := be.extractPrompts(context.Background(), ch, v, map[string]any{})
	rome, paris := strings.Index(user, "in Rome."), strings.Index(user, "Paris opened.")
	if rome < 0 || paris < rome || !strings.HasSuffix(user, plain) || strings.Contains(user, "Sheep") ||
		strings.Contains(user, "is old") {
		t.Errorf("the message is %s", user)
	}
	if be.tell(stats); stats["ranked_by_words"] != 1 {
		t.Errorf("the run does not say that words stood in for the model: %v", stats)
	}
}

// TestExamplesFromTheReviewAreShown reads a second document with the first one's confirmed sentence in the prompt.
func TestExamplesFromTheReviewAreShown(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	if err := w.k.AcceptFact(w.ctx, store.Str(fact, "id"), "ann", ""); err != nil {
		t.Fatal(err)
	}
	next := "Bob works for Bolt."
	be, asks := watched(answers(next, map[string]any{"subject": "Bob", "object": "Bolt"}))
	be.cfg.Examples = 3
	w.read(be, next, "2026-05-02")
	has(t, (*asks)["extract"][0], text, `"predicate":"works for"`)
}

// TestTheShortlistNamesEveryProperty describes the closest properties in full with the text, and names all of them.
func TestTheShortlistNamesEveryProperty(t *testing.T) {
	v := &SchemaView{Closed: true, Properties: []SchemaProperty{
		{Label: "located in", Domain: "bridge", Range: "city", Definition: "Where it stands."},
		{Label: "eats", Domain: "animal", Range: "plant", Definition: "What it feeds on."}}}
	cfg := defaultModelConfig()
	ctx, ch := context.Background(), Chunk{Text: "The bridge is in the city of Rome."}
	cfg.Relations = 2
	if s, u := newModel(nil, cfg).extractPrompts(ctx, ch, v, nil); strings.Contains(u, "Where it stands.") ||
		!strings.Contains(s, "What it feeds on.") {
		t.Error("a short ontology was cut")
	}
	cfg.Relations = 1
	system, user := newModel(nil, cfg).extractPrompts(ctx, ch, v, nil)
	has(t, system, "- located in (bridge -> city)\n- eats (animal -> plant)")
	has(t, user, "- located in (bridge -> city): Where it stands.")
	if strings.Contains(system+user, "What it feeds on.") {
		t.Errorf("a far property is described: %s", user)
	}
}

// TestAnExampleWaitsForEveryFactOfItsSentence reads two facts whose quotes take more and less of one sentence. It is no
// example while a person confirmed only one of them, and shows both once the other one is confirmed.
func TestAnExampleWaitsForEveryFactOfItsSentence(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme and for Bolt."
	got := w.read(readsAs(0, saying("Alice", "person", "works for", "Acme", "company", "Alice works for Acme"),
		saying("Alice", "person", "works for", "Bolt", "company", text)), text, "2026-05-01")
	if len(got) != 2 {
		t.Fatalf("read %d facts", len(got))
	}
	accept := func(quote string) {
		for _, f := range got {
			evs, err := w.k.Store().Rows(w.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_id", f["id"])})
			if err != nil {
				t.Fatal(err)
			}
			if store.Str(evs[0], "quote") != quote {
				continue
			}
			if err := w.k.AcceptFact(w.ctx, store.Str(f, "id"), "ann", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	accept(text)
	if all := w.examples(); len(all) != 0 {
		t.Errorf("an open fact is left out of %+v", all)
	}
	accept("Alice works for Acme")
	for _, ex := range w.examples() {
		if want := map[bool]int{true: 2, false: 1}[ex.Text == text]; len(ex.Facts) != want {
			t.Errorf("%q shows %d facts, want %d", ex.Text, len(ex.Facts), want)
		}
	}
}
