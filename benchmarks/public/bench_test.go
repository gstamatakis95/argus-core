// The loaders and the scoring against the first version, on small synthetic files in the format of each
// benchmark (testdata/cache). The download hook fails, so nothing here reaches the network.

package public

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// expected is the recorded output on the fixtures (testdata/expected.json).
var expected M

// TestMain points the cache at the fixtures and forbids downloads.
func TestMain(m *testing.M) {
	CacheDir = "testdata/cache"
	Download = func(_ context.Context, url string) ([]byte, error) {
		return nil, errors.New("no network in tests: " + url)
	}
	b, err := os.ReadFile("testdata/expected.json")
	if err == nil {
		err = json.Unmarshal(b, &expected)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// plain turns a value into JSON values.
func plain(t *testing.T, v any) any {
	t.Helper()
	out, err := generic(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// empty says whether a JSON value is null or an empty list or object.
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case []any:
		return len(x) == 0
	case M:
		return len(x) == 0
	}
	return false
}

// same compares JSON values, numbers within 1e-9 and null equal to an empty list.
func same(t *testing.T, where string, got, want any) {
	t.Helper()
	if empty(got) && empty(want) {
		return
	}
	switch w := want.(type) {
	case M:
		g, _ := got.(M)
		if len(g) != len(w) {
			t.Errorf("%s: got %v, want %v", where, got, want)
			return
		}
		for k, v := range w {
			same(t, where+"."+k, g[k], v)
		}
	case []any:
		g, _ := got.([]any)
		if len(g) != len(w) {
			t.Errorf("%s: got %v, want %v", where, got, want)
			return
		}
		for i := range w {
			same(t, fmt.Sprintf("%s[%d]", where, i), g[i], w[i])
		}
	case float64:
		if g, ok := got.(float64); !ok || math.Abs(g-w) > 1e-9 {
			t.Errorf("%s = %v, want %v", where, got, want)
		}
	default:
		if got != want {
			t.Errorf("%s = %v, want %v", where, got, want)
		}
	}
}

// predsOf reads predictions from the expected file.
func predsOf(t *testing.T, key string) Preds {
	t.Helper()
	b, _ := json.Marshal(expected[key])
	var p Preds
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestStableSampleAndBootstrap checks the subsample order and the bootstrap interval.
func TestStableSampleAndBootstrap(t *testing.T) {
	var keys []string
	for i := range 20 {
		keys = append(keys, fmt.Sprintf("k%d", i))
	}
	same(t, "stable", plain(t, StableSample(keys, 7, 13, func(s string) string { return s })), expected["stable"])
	got := PRFCounts([]metrics.Counts{{1, 2, 3}, {0, 1, 1}, {4, 4, 5}, {2, 3, 2}}, 1000, 13)
	same(t, "prf_counts", plain(t, got), expected["prf_counts"])
}

// TestDialogRE checks the loader and the scoring, with and without a confidence floor.
func TestDialogRE(t *testing.T) {
	docs, gold, err := LoadDialogRE(context.Background(), "dev", -1, 13, true)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "docs", plain(t, docs), expected["dialogre_docs"])
	wantGold := expected["dialogre_gold"].(M)
	for _, g := range gold {
		same(t, "gold."+g.ID, plain(t, g.Pairs), wantGold[g.ID])
	}
	preds := predsOf(t, "dialogre_preds")
	same(t, "score", plain(t, ScoreDialogRE(preds, gold, 0)), expected["dialogre_score"])
	same(t, "score_06", plain(t, ScoreDialogRE(preds, gold, 0.6)), expected["dialogre_score_06"])
}

// TestReDocRED checks the loader, the schema file and the scoring.
func TestReDocRED(t *testing.T) {
	ctx := context.Background()
	docs, gold, err := LoadReDocRED(ctx, "dev", -1, 13, true)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "docs", plain(t, docs), expected["redocred_docs"])
	wantGold := expected["redocred_gold"].(M)
	for _, g := range gold {
		var ts []any
		for _, x := range g.Triples {
			ts = append(ts, []any{float64(x.H), x.R, float64(x.T)})
		}
		same(t, "gold."+g.ID, M{"entities": plain(t, g.Entities), "triples": ts}, wantGold[g.ID])
	}
	sch, err := ReDocREDSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "score", plain(t, ScoreReDocRED(sch, predsOf(t, "redocred_preds"), gold, 0)), expected["redocred_score"])
}

// TestReDocREDIsStrictNextToClosure scores one prediction at a time on a schema with an inverse pair and a symmetric
// relation, of which the gold labels one direction each. The strict score counts the inverse a prediction entails as
// a triple of its own. The score under closure counts both as one, and the audit agrees with it on what is wrong.
func TestReDocREDIsStrictNextToClosure(t *testing.T) {
	s := &Schema{Relations: []Relation{{ID: "A", InverseOf: "B"}, {ID: "B", InverseOf: "A"},
		{ID: "S", Symmetric: true}, {ID: "P"}}}
	gold := DocTriples{ID: "d", Entities: [][]string{{"X"}, {"Y"}, {"Z"}},
		Triples: []Triple{{0, "A", 2}, {0, "S", 1}, {0, "P", 1}}}
	for _, c := range []struct {
		s, p, o      string
		tp           float64
		strict, pred float64
	}{{"X", "A", "Y", 0, 2, 1}, {"X", "A", "Z", 1, 2, 1}, {"Z", "B", "X", 1, 2, 1}, {"Z", "A", "X", 0, 2, 1},
		{"X", "S", "Y", 1, 2, 1}, {"Y", "S", "X", 1, 2, 1}, {"X", "S", "Z", 0, 2, 1}, {"X", "P", "Y", 1, 1, 1},
		{"Y", "P", "X", 0, 1, 1}} {
		p := Pred{S: []string{c.s}, P: c.p, O: []string{c.o}, Status: "asserted", Confidence: 1}
		got := plain(t, ScoreReDocRED(s, Preds{"d": {p, p}}, []DocTriples{gold}, 0)).(M)
		closed := got["under_inverse_closure"].(M)
		if got["tp"] != c.tp || got["n_pred"] != c.strict {
			t.Errorf("strict %s(%s,%s): %v of %v", c.p, c.s, c.o, got["tp"], got["n_pred"])
		}
		if closed["tp"] != c.tp || closed["n_pred"] != c.pred || wrongTriple(s, gold, p) != (c.tp == 0) {
			t.Errorf("closure %s(%s,%s): %v of %v, wrong %v", c.p, c.s, c.o, closed["tp"], closed["n_pred"],
				wrongTriple(s, gold, p))
		}
	}
}

// TestText2KG checks the loader, the schema's relation dedup and both scorings.
func TestText2KG(t *testing.T) {
	ctx := context.Background()
	parts, err := LoadText2KG(ctx, "dev", 1, 13)
	if err != nil {
		t.Fatal(err)
	}
	wantDocs := expected["text2kg_docs"].(M)
	if len(parts) != len(wantDocs) {
		t.Fatalf("%d ontologies, want %d", len(parts), len(wantDocs))
	}
	var gold []SentTriples
	for _, p := range parts {
		same(t, "docs."+p.Ontology, plain(t, p.Docs), wantDocs[p.Ontology])
		if p.Ontology == "1_university" {
			gold = p.Gold
		}
	}
	sch, err := Text2KGSchema(ctx, "1_university")
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, r := range sch.Relations {
		rels = append(rels, r.ID)
	}
	same(t, "schema", plain(t, rels), expected["text2kg_schema"])
	preds := predsOf(t, "text2kg_preds")
	same(t, "strict", plain(t, ScoreText2KG(preds, gold, false)), expected["text2kg_strict"])
	same(t, "relaxed", plain(t, ScoreText2KG(preds, gold, true)), expected["text2kg_relaxed"])
}

// TestSGD checks the loader's dialogues and slot gold, and the induction scoring.
func TestSGD(t *testing.T) {
	services, err := LoadSGD(context.Background(), "test", 2, 13)
	if err != nil {
		t.Fatal(err)
	}
	want := expected["sgd"].(M)
	var hotels SlotGold
	for _, s := range services {
		w := want[s.Name].(M)
		same(t, s.Name+".docs", plain(t, s.Docs), w["docs"])
		same(t, s.Name+".gold", plain(t, s.Gold.By), w["gold"])
		if s.Name == "Hotels_4" {
			hotels = s.Gold
		}
	}
	slots := expected["sgd_induced"].(M)["slots"].(M)
	in := &Induced{}
	for _, name := range []string{"property: hotel / located in", "class: hotel", "class: city"} {
		b, _ := json.Marshal(slots[name])
		sl := &Slot{Name: name}
		if err := json.Unmarshal(b, sl); err != nil {
			t.Fatal(err)
		}
		in.Slots = append(in.Slots, sl)
	}
	same(t, "score", plain(t, ScoreSGD(in, hotels, 2)), expected["sgd_score"])
}

// TestLLMs4OL checks the hash split of the pairs and the scoring.
func TestLLMs4OL(t *testing.T) {
	ctx := context.Background()
	want := expected["llms4ol"].(M)
	for _, o := range LLMs4OLOntologies {
		for _, sp := range []string{"dev", "heldout"} {
			types, gold, err := LoadLLMs4OL(ctx, o[0], o[1], sp)
			if err != nil {
				t.Fatal(err)
			}
			w := want[o[0]+"/"+sp].(M)
			same(t, o[0]+"/"+sp+".types", plain(t, types), w["types"])
			same(t, o[0]+"/"+sp+".gold", plain(t, sortedPairs(gold, len(gold))), w["gold"])
		}
	}
	_, gold, err := LoadLLMs4OL(ctx, "schemaorg", "SchemaOrg", "dev")
	if err != nil {
		t.Fatal(err)
	}
	pred := map[Pair]bool{{"Thing", "Place"}: true, {"Place", "City"}: true, {"City", "Place"}: true}
	same(t, "score", plain(t, ScoreLLMs4OL(pred, gold)), expected["llms4ol_score"])
}

// repeating is a backend that names one parent twice in its first proposal and nothing in the others.
type repeating struct{ extraction.Backend }

// ProposeParents gives one proposal.
func (repeating) ProposeParents(_ context.Context, _ []string, sample int) (map[string][]string, error) {
	if sample > 0 {
		return nil, nil
	}
	return map[string][]string{"Dog": {"Plant", "Plant", "Dog"}}, nil
}

// TestAProposalVotesOnce does not take a pair that one proposal repeats for a majority.
func TestAProposalVotesOnce(t *testing.T) {
	pred, info, err := PredictParents(context.Background(), repeating{}, []string{"Dog", "Plant"}, 3)
	if err != nil || len(pred) != 0 || fmt.Sprint(info["single_sample_pairs"]) != "[1 0 0]" ||
		info["agreement"] != 0.0 {
		t.Fatalf("%v %v %v", pred, info, err)
	}
}

// TestNoNetwork checks that a file missing from the cache is a download, and that the tests refuse it.
func TestNoNetwork(t *testing.T) {
	if _, err := Fetch(context.Background(), "missing/file.json", "https://example.invalid/x", false); err == nil {
		t.Fatal("a missing file should need a download")
	}
}

// TestSCOPESettlesTypes gives an argument with an open type the one another relation of the text gives it.
func TestSCOPESettlesTypes(t *testing.T) {
	docs, err := loadSCOPE(context.Background(), "instructIE_en", "dev", -1, 13)
	if err != nil {
		t.Fatal(err)
	}
	for i := range docs {
		docs[i].settle()
		if h := docs[i].Relations[0].Head; h.Type != "architectural structure" {
			t.Errorf("%s is a %s", h.Text, h.Type)
		}
	}
	gold := scopeGold(docs)
	if len(gold) != 3 || !gold[scopeEdge{"organization", scopePred("located in"), "geographic region"}] {
		t.Fatalf("gold %v", gold)
	}
}

// TestSCOPEScoring counts a relation of the wrong type and one split over two words against precision, and words that
// are kept apart against recall.
func TestSCOPEScoring(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{
		{"op": "add_class", "id": "a", "label": "person"}, {"op": "add_class", "id": "b", "label": "individual"},
		{"op": "add_class", "id": "c", "label": "place", "aliases": []any{"location"}},
		{"op": "add_property", "id": "p", "kind": "object", "label": "live in", "domain": "a", "range": "c"},
		{"op": "add_property", "id": "q", "kind": "object", "label": "live in", "domain": "b", "range": "c"},
		{"op": "add_property", "id": "r", "kind": "object", "label": "kill", "domain": "c", "range": "a"},
	} {
		if _, err := o.Apply(op, "seed"); err != nil {
			t.Fatal(err)
		}
	}
	types := map[string]string{"person": "peop", "individual": "peop", "place": "loc", "location": "loc"}
	gold := map[scopeEdge]bool{{"peop", scopePred("Live_In"), "loc"}: true, {"peop", scopePred("Kill"), "peop"}: true}
	s := ScoreSCOPE(o, gold, types)
	rel, words := s["relations"].(M), s["words"].(M)
	if rel["p"] != 0.3333 || rel["r"] != 0.5 || words["p"] != 1.0 || words["r"] != 0.5 {
		t.Fatalf("relations %v, words %v", rel, words)
	}
}
