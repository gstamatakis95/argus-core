// Tests of the polarity of a wording: a denied or ended sentence never becomes a fact that holds now, whoever reads it
// and whatever a person taught about the plain wording.

package extraction

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// answerFunc is a generator that answers with a function.
type answerFunc func(req *gatewayv1.GenerateRequest) (answer map[string]any, stop string, err error)

// Generate answers a request.
func (f answerFunc) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out, stop, err := f(req)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return &gatewayv1.GenerateResponse{StopReason: stop}, nil
	}
	st, err := structpb.NewStruct(out)
	return &gatewayv1.GenerateResponse{Structured: st, StopReason: stop}, err
}

// jobWorld is a knowledge base of people and the companies they work for.
type jobWorld struct {
	t   *testing.T
	ctx context.Context
	reg *registry.Store
	k   *knowledge.Knowledge
	n   int
}

// newJobWorld makes one with an ontology and no facts.
func newJobWorld(t *testing.T) *jobWorld {
	t.Helper()
	w := &jobWorld{t: t, ctx: context.Background(), reg: openRegistry(t)}
	if _, err := w.reg.Change(w.ctx, []registry.Op{{"op": "add_class", "id": "c_person", "label": "person"},
		{"op": "add_class", "id": "c_company", "label": "company"},
		{"op": "add_property", "id": "p_works", "label": "works for", "kind": "object", "domain": "c_person",
			"range": "c_company"}}, "human", "test", ""); err != nil {
		t.Fatal(err)
	}
	w.k = openKnowledge(t, w.reg, knowledge.NewMemReview())
	return w
}

// read populates from one text of a day and returns the facts it holds, newest reading only.
func (w *jobWorld) read(be Backend, text, day string) []store.Row {
	w.t.Helper()
	return w.readWith(be, text, day, DefaultPopParams())
}

// readWith is read with other parameters.
func (w *jobWorld) readWith(be Backend, text, day string, p PopParams) []store.Row {
	w.t.Helper()
	w.n++
	id := fmt.Sprintf("d%d", w.n)
	docs := newMemDocs()
	docs.Put(&Document{ID: id, SourceType: "page", Body: text, Date: day, Revision: 1}, []Chunk{{ID: id + "-0",
		DocID: id, End: utf8.RuneCountInString(text), Text: text, SourceType: "page",
		DocMeta:  map[string]any{"date": day},
		Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}})
	if _, err := newPopulation(docs, w.reg, w.k, be, p).Run(w.ctx, []string{id}, ""); err != nil {
		w.t.Fatal(err)
	}
	evs, err := w.k.Store().Rows(w.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []store.Row
	for _, ev := range evs {
		a, err := w.k.Store().Get(w.ctx, knowledge.Assertions, store.Str(ev, "target_id"))
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// current tells whether any of the facts is asserted and has no end.
func current(facts []store.Row) bool {
	return slices.ContainsFunc(facts, func(a store.Row) bool {
		return store.Str(a, "assertion_status") == "asserted" && store.Str(a, "valid_to") == ""
	})
}

// answers is a model that reads one fact between a person and a company out of any text.
func answers(quote string, kw map[string]any) *Model {
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.Workers = 0, 1
	f := map[string]any{"subject": "Alice", "subject_type": "person", "predicate": "works for", "object": "Acme",
		"object_type": "company", "value": "", "datatype": "", "status": "asserted", "quote": quote, "speaker": "",
		"confidence": 0.95, "valid_from": "", "valid_to": "", "time_phrase": ""}
	maps.Copy(f, kw)
	return newModel(answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		if req.GetContext().GetStep() == "extract" {
			return map[string]any{"mentions": []any{}, "facts": []any{f}, "hints": []any{}}, "end_turn", nil
		}
		return map[string]any{"supported": true, "confidence": 0.9}, "end_turn", nil
	}), cfg)
}

// TestTheRulesReadEveryDenial reads each way to deny a relation, with plain and curly apostrophes.
func TestTheRulesReadEveryDenial(t *testing.T) {
	for _, c := range []struct{ text, status, key string }{
		{"Alice works for Acme.", "asserted", "work for"},
		{"Alice no longer works for Acme.", "negated", "work for"},
		{"Alice doesn't work for Acme.", "negated", "work for"},
		{"Alice doesn’t work for Acme.", "negated", "work for"},
		{"Alice isn't working for Acme.", "negated", "work for"},
		{"Alice isn’t working for Acme.", "negated", "work for"},
		{"Alice cannot work for Acme.", "negated", "work for"},
		{"Alice can't work for Acme.", "negated", "work for"},
		{"Alice won’t work for Acme.", "negated", "work for"},
		{"Alice does not work for Acme.", "negated", "work for"},
		{"Alice works for neither Acme.", "negated", "work for"},
		{"Alice doesn't work for Acme?", "hypothetical", "work for"},
	} {
		ch := Chunk{Text: c.text, SourceType: "page",
			Segments: []Segment{{End: utf8.RuneCountInString(c.text), Kind: "section"}}}
		ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{}, map[string]any{})
		if err != nil || len(ex.Facts) != 1 {
			t.Fatalf("%q: %v %v", c.text, ex, err)
		}
		if f := ex.Facts[0]; f.Status != c.status || knowledge.PredKey(f.Predicate) != c.key || f.Quote != c.text {
			t.Errorf("%q reads as %s %q, quoted %q", c.text, f.Status, knowledge.PredKey(f.Predicate), f.Quote)
		}
	}
}

// TestNoEndedOrDeniedSentenceIsCurrent populates from such sentences with the rules, and with a model that gives no
// dates, leaves the denial in the predicate or calls the end a start.
func TestNoEndedOrDeniedSentenceIsCurrent(t *testing.T) {
	none := map[string]any{}
	for _, c := range []struct {
		text string
		kw   map[string]any
	}{
		{"Alice no longer works for Acme.", none},
		{"As of today, Alice no longer works for Acme.", none},
		{"Alice used to work for Acme.", none},
		{"Alice stopped working for Acme.", none},
		{"Alice doesn't work for Acme.", none},
		{"Alice doesn’t work for Acme.", none},
		{"Alice isn't working for Acme.", none},
		{"Alice cannot work for Acme.", none},
		{"Alice doesn't work for Acme.", map[string]any{"predicate": "doesn't work for"}},
		{"Alice doesn't work for Acme.", map[string]any{"status": " Negated"}},
		{"Alice no longer works for Acme.", map[string]any{"valid_from": "2026-05-01", "time_phrase": "no longer"}},
		{"Alice stopped working for Acme in April.", map[string]any{"valid_from": "2026-04-01",
			"time_phrase": "in April"}},
	} {
		for _, day := range []string{"2026-05-01", ""} {
			w := newJobWorld(t)
			facts := w.read(NewHeuristic(), c.text, day)
			if current(facts) {
				t.Errorf("rules, day %q: %q is current: %v", day, c.text, facts)
			}
			w = newJobWorld(t)
			if facts = w.read(answers(c.text, c.kw), c.text, day); len(facts) != 1 || current(facts) {
				t.Errorf("model %v, day %q: %q gives %v", c.kw, day, c.text, facts)
			}
		}
	}
}

// TestWhatTheCueIsNotAboutHolds keeps what a model read as asserted when the words for an end or a denial are about
// something else or in a question, whoever reads the time: the model that found none, the rules because the model did
// not say, or the rules because the settings say so.
func TestWhatTheCueIsNotAboutHolds(t *testing.T) {
	wrong := `Bob said "Alice no longer works for Acme", which is wrong: Alice works for Acme.`
	for _, text := range []string{"Alice works for Acme.", "Alice no longer works for Globex but works for Acme.",
		"Alice stopped working for Globex and now works for Acme.", "Alice moved away from Globex to Acme.",
		"Alice, formerly of Globex, works for Acme.", "Globex cancelled the offer and Alice works for Acme.",
		"Alice previously said she works for Acme.", "Alice was at the summit and works for Acme.",
		"Alice was with Bob when she said she works for Acme.", "Does Alice work for Acme anymore?", wrong,
		"Alice stopped by the office because she works for Acme.",
		"Alice no longer works for Globex and works for Acme.",
		"Alice no longer works for Globex, she works for Acme.", "Alice doesn't just work for Acme, she owns it.",
		"Alice can't wait to tell you she works for Acme.", "Alice works for Acme and never complains.",
		"Globex cancelled Alice's contract and Acme bought Globex, so Alice works for Acme."} {
		for name, time := range map[string]struct {
			kw     map[string]any
			source string
		}{"none": {nil, "backend"}, "unsaid": {map[string]any{"valid_from": "some day"}, "backend"},
			"rules": {nil, "rules"}, "both": {nil, "both"}} {
			p := DefaultPopParams()
			p.TimeSource = time.source
			if facts := newJobWorld(t).readWith(answers(text, time.kw), text, "2026-05-01", p); !current(facts) {
				t.Errorf("time %s: %q gives %v", name, text, facts)
			}
		}
	}
}

// TestTheKeyOfAWording keeps what is taught about a plain wording apart from a denial and an end, and only from those.
func TestTheKeyOfAWording(t *testing.T) {
	for text, want := range map[string]string{
		"Alice works for Acme.":                            "work for",
		"Alice can't wait to tell you she works for Acme.": "work for",
		"Alice works for Acme and never complains.":        "work for",
		"Alice, formerly of Globex, works for Acme.":       "work for",
		"Alice doesn't work for Acme.":                     "not work for",
		"Alice no longer works for Acme.":                  "no longer work for",
	} {
		f := &RawFact{Subject: "Alice", Predicate: "works for", Object: "Acme", HasObject: true, Quote: text}
		if got := wordingOf(f); got != want {
			t.Errorf("%q has the key %q, want %q", text, got, want)
		}
	}
}

// TestTheLearnerSeesOneWording reads one relation in three polarities, which are one group of facts for the review
// learner and three wordings for what a person teaches.
func TestTheLearnerSeesOneWording(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range [][2]string{{"works for", "Alice works for Acme."}, {"works for", "Alice doesn't work for Acme."},
		{"doesn't work for", "Alice doesn't work for Acme."}, {"works for", "Alice no longer works for Acme."},
		{"no longer works for", "Alice no longer works for Acme."}} {
		f := &RawFact{Subject: "Alice", Predicate: c[0], Object: "Acme", HasObject: true, Quote: c[1]}
		if got := wordsOf(f); got != "work for" {
			t.Errorf("%q in %q is grouped under %q", c[0], c[1], got)
		}
		if c[0] == "works for" {
			seen[wordingOf(f)] = true
		}
	}
	if len(seen) != 3 {
		t.Errorf("the wordings are %v", seen)
	}
}

// TestAStatusThatDoesNotExistIsDropped counts it as an answer that could not be used.
func TestAStatusThatDoesNotExistIsDropped(t *testing.T) {
	text := "Alice works for Acme."
	b := answers(text, map[string]any{"status": "maybe"})
	if facts := newJobWorld(t).read(b, text, "2026-05-01"); len(facts) != 0 {
		t.Errorf("stored %v", facts)
	}
	stats := map[string]any{}
	if b.tell(stats); loose.Number(stats["model_failures"].(map[string]any), "extract: unknown_status", 0) == 0 {
		t.Errorf("stats %v", stats)
	}
}

// TestACorrectedWordingKeepsItsPolarity corrects the reading of one wording and reads the opposite one.
func TestACorrectedWordingKeepsItsPolarity(t *testing.T) {
	day := "2026-05-01"
	plain, denied, ended := "Alice works for Acme.", "Alice doesn't work for Acme.", "Alice no longer works for Acme."
	for _, c := range []struct {
		name, learned, read, status, next, want string
	}{
		{"plain, taught as asserted", plain, "negated", "asserted", denied, "negated"},
		{"plain, taught as asserted, then ended", plain, "negated", "asserted", ended, "negated"},
		{"plain, taught as asserted, then plain", plain, "negated", "asserted", plain, "asserted"},
		{"denied, taught as negated", denied, "hypothetical", "negated", plain, "asserted"},
		{"denied, taught as asserted, then ended", denied, "negated", "asserted", ended, "negated"},
	} {
		w := newJobWorld(t)
		got := w.read(answers(c.learned, map[string]any{"status": c.read}), c.learned, day)
		if len(got) != 1 {
			t.Fatalf("%s: %v", c.name, got)
		}
		if _, err := w.k.EditFact(w.ctx, store.Str(got[0], "id"), knowledge.FactEdit{AssertionStatus: c.status}, "ann",
			""); err != nil {
			t.Fatal(err)
		}
		status := "asserted"
		if c.next != plain || c.want == "asserted" && c.learned == plain {
			status = "negated"
		}
		next := w.read(answers(c.next, map[string]any{"status": status, "subject": "Bob", "object": "Acme",
			"quote": "Bob" + c.next[len("Alice"):]}), "Bob"+c.next[len("Alice"):], day)
		if len(next) != 1 || store.Str(next[0], "assertion_status") != c.want {
			t.Errorf("%s: %v, want %s", c.name, next, c.want)
		}
	}
}

// TestAnEndTaughtAsAssertedStillEnds teaches that "no longer works for" states a fact, and reads a denial with a start.
func TestAnEndTaughtAsAssertedStillEnds(t *testing.T) {
	f := &RawFact{Predicate: "works for", Object: "Acme", HasObject: true, Status: "negated", ValidFrom: "2026-04-01",
		TimeRead: "read", TimePhrase: "since April", Quote: "Alice no longer works for Acme since April."}
	if got := relearned(f, "asserted"); got.ValidFrom != "" || got.ValidTo != "2026-04-01" || f.ValidTo != "" {
		t.Errorf("%+v", got)
	}
}

// TestCountedFrom dates "last week" by rules, whatever day the model gave, and leaves other wordings to the model.
func TestCountedFrom(t *testing.T) {
	for _, c := range []struct{ from, to, phrase, wantFrom, wantTo string }{
		{"2023-05-01", "", "last week", "2023-04-24", ""},
		{"", "2023-05-01", "last week", "", "2023-04-24"},
		{"2023-04-01", "2023-05-01", "last week", "2023-04-01", "2023-05-01"},
		{"2023-04-12", "", "around Easter", "2023-04-12", ""},
		{"", "", "last week", "", ""},
	} {
		got := countedFrom(&RawFact{ValidFrom: c.from, ValidTo: c.to, TimePhrase: c.phrase}, "2023-05-03")
		if got.ValidFrom != c.wantFrom || got.ValidTo != c.wantTo {
			t.Errorf("%+v: %s to %s", c, got.ValidFrom, got.ValidTo)
		}
	}
}

// TestAWaiterAsksAgainWhenTheFirstRequestFailed asks one prompt twice at once, and fails the first request.
func TestAWaiterAsksAgainWhenTheFirstRequestFailed(t *testing.T) {
	var mu sync.Mutex
	calls, asked, fail := 0, make(chan struct{}), make(chan struct{})
	b := newModel(answerFunc(func(*gatewayv1.GenerateRequest) (map[string]any, string, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(asked)
			<-fail
			return nil, "", context.DeadlineExceeded
		}
		return map[string]any{"verdict": "same", "confidence": 1.0}, "end_turn", nil
	}), defaultModelConfig())
	ask := func() (string, error) {
		v, _, err := b.SameConcept(context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"})
		return v, err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := ask(); err == nil {
			t.Error("the failed request gave no error")
		}
	})
	<-asked
	wg.Go(func() {
		if v, err := ask(); v != "same" || err != nil {
			t.Errorf("the waiter got %q %v", v, err)
		}
	})
	close(fail)
	wg.Wait()
}

// TestSamplesMayFailSideBySide lets several samples fail at once, for the race detector.
func TestSamplesMayFailSideBySide(t *testing.T) {
	d := &Discovery{}
	samplesOf([]int{0, 1, 2, 3}, func(int) error {
		d.fail(context.Canceled)
		return nil
	})
	if d.err == nil {
		t.Error("the error was lost")
	}
}

// TestDaysInTheExtractionPrompt tells the model the days of "last week", and nothing when no time is counted.
func TestDaysInTheExtractionPrompt(t *testing.T) {
	b := newModel(nil, defaultModelConfig())
	ask := func(text string) string {
		_, user := b.extractPrompts(context.Background(), Chunk{Text: text}, &SchemaView{},
			map[string]any{"date": "2023-06-09"})
		return user
	}
	if got := ask("I spoke last week."); !strings.Contains(got, `"last week" is 2023-05-29 to 2023-06-04`) {
		t.Errorf("%q", got)
	}
	if got := ask("I spoke."); !strings.HasSuffix(got, ">>>") {
		t.Errorf("%q", got)
	}
}
