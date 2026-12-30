// Tests of the questions that are read before the facts, of facts that are looked at again, and of class trees that are
// built in blocks.

package extraction

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// watched is a model whose messages are kept by step.
func watched(b *Model) (*Model, *map[string][]string) {
	asks, gen := map[string][]string{}, b.gen
	var mu sync.Mutex
	return newModel(answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		mu.Lock()
		step := req.GetContext().GetStep()
		asks[step] = append(asks[step], userText(req))
		mu.Unlock()
		resp, err := gen.Generate(context.Background(), req)
		return resp.GetStructured().AsMap(), resp.GetStopReason(), err
	}), b.cfg), &asks
}

// stepGen answers each step with one answer, none for the steps that are not listed.
func stepGen(by map[string]map[string]any) answerFunc {
	return func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		return by[req.GetContext().GetStep()], "end_turn", nil
	}
}

// TestQuestionsComeBeforeTheFacts shows the answered questions to the reading of the facts, and reads as ever when the
// step is off or gives nothing.
func TestQuestionsComeBeforeTheFacts(t *testing.T) {
	asked := map[string]any{"questions": []any{map[string]any{"question": "Who works for Acme?", "answer": "Alice."},
		map[string]any{"question": "Why?", "answer": ""}}}
	none := map[string]any{"facts": []any{}, "mentions": []any{}, "hints": []any{}}
	on, text := context.Background(), "Alice works for Acme."
	off := kset.WithOverrides(on, &settingsv1.Settings{Llm: &settingsv1.LLM{
		DisabledSteps: []string{"questions"}}})
	for name, c := range map[string]struct {
		ctx    context.Context
		on     bool
		answer map[string]any
		calls  int
		want   bool
	}{"asked": {on, true, asked, 1, true}, "not wanted": {on, false, asked, 0, false},
		"step off": {off, true, asked, 0, false}, "no answer": {on, true, nil, 1, false}} {
		cfg := defaultModelConfig()
		cfg.Gleanings, cfg.Questions = 0, c.on
		b, asks := watched(newModel(stepGen(map[string]map[string]any{"questions": c.answer, "extract": none}), cfg))
		if _, err := b.Extract(c.ctx, Chunk{Text: text}, &SchemaView{}, map[string]any{}); err != nil {
			t.Fatal(err)
		}
		user := (*asks)["extract"][0]
		if len((*asks)["questions"]) != c.calls || strings.Contains(user, "- Who works for Acme? Alice.") != c.want ||
			strings.Contains(user, "Why?") {
			t.Errorf("%s: %v", name, *asks)
		}
	}
}

// TestEachReadingAsksItsOwnQuestions gives every reading other questions, as it gets other facts.
func TestEachReadingAsksItsOwnQuestions(t *testing.T) {
	b := newModel(nil, defaultModelConfig())
	first, second := b.key("questions", nil, "s", "u", 0), b.ForView(1).(*Model).key("questions", nil, "s", "u", 0)
	if first == second {
		t.Error("two readings share their questions")
	}
}

// repairing are the parameters of a population that looks at facts again.
func repairing() PopParams {
	p := DefaultPopParams()
	p.Repair = true
	return p
}

// saying is one fact of a model's answer, read from a quote.
func saying(subject, stype, predicate, object, otype, quote string) map[string]any {
	return map[string]any{"subject": subject, "subject_type": stype, "predicate": predicate, "object": object,
		"object_type": otype, "value": "", "datatype": "", "status": "asserted", "quote": quote, "speaker": "",
		"confidence": 0.95, "valid_from": "", "valid_to": "", "time_phrase": ""}
}

// readsAs is a model that reads some facts, picks an option in a repair and says yes to every check of a fact.
func readsAs(option int, facts ...any) *Model {
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.Workers = 0, 1
	return newModel(stepGen(map[string]map[string]any{
		"extract": {"mentions": []any{}, "facts": facts, "hints": []any{}}, "repair": {"index": option},
		"verify": {"supported": true, "confidence": 0.9}}), cfg)
}

// TestABackwardsRelationIsTurned turns a relation around whose ends are each other's when a model says that this is
// what the sentence states, and only when asked. Otherwise it waits as it was read.
func TestABackwardsRelationIsTurned(t *testing.T) {
	text := "Acme employs Alice."
	fact := saying("Acme", "company", "works for", "Alice", "person", text)
	for name, c := range map[string]struct {
		p       PopParams
		option  int
		subject string
		status  string
	}{"picked": {repairing(), 0, "Alice", "committed"}, "refused": {repairing(), -1, "Acme", "pending"},
		"off": {DefaultPopParams(), 0, "Acme", "pending"}} {
		w := newJobWorld(t)
		got := w.readWith(readsAs(c.option, fact), text, "2026-05-01", c.p)
		if len(got) != 1 || store.Str(got[0], "status") != c.status {
			t.Fatalf("%s: %v", name, got)
		}
		if e, err := w.k.Store().Get(w.ctx, knowledge.Entities, store.Str(got[0], "subject_id")); err != nil ||
			store.Str(e, "name") != c.subject {
			t.Errorf("%s: it goes from %v, %v", name, e, err)
		}
	}
}

// TestATurnedFactDoubtsTheMissingName keeps the doubt about the name that the document never has, whichever end it is
// at after the repair.
func TestATurnedFactDoubtsTheMissingName(t *testing.T) {
	w, text := newJobWorld(t), "They employ Alice."
	got := w.readWith(readsAs(0, saying("Zorblax", "company", "works for", "Alice", "person", text)), text,
		"2026-05-01", repairing())
	if len(got) != 1 || store.Str(got[0], "status") != "pending" {
		t.Fatalf("read %v", got)
	}
	why := strings.Join(store.Strings(store.Map(got[0], "features"), "violations"), " ")
	if !strings.Contains(why, "never names Zorblax") {
		t.Errorf("it waits because of %q", why)
	}
}

// picking is a population over the ontology of mapper whose model answers every repair with one option.
func picking(t *testing.T, option int) (*population, *map[string][]string) {
	t.Helper()
	b, asks := watched(newModel(stepGen(map[string]map[string]any{"repair": {"index": option}}),
		defaultModelConfig()))
	pp := mapper(t, b)
	pp.p.Repair = true
	return pp, asks
}

// TestAModelPicksThePropertyThatFits offers the properties that fit the two ends and takes the answer, also when it
// turns the fact around, and keeps the words that were read.
func TestAModelPicksThePropertyThatFits(t *testing.T) {
	f := &RawFact{Subject: "Mel", Object: "the parade", HasObject: true, Predicate: "was angry at", Quote: "Mel fumed."}
	pp, asks := picking(t, 0)
	m := pp.repairRelation(context.Background(), f, propRef{}, false, "artist", "event")
	if m == nil || m.ref.id != "upset" || m.how != "repaired" || f.Predicate != "was angry at" {
		t.Fatalf("repaired %+v", m)
	}
	if m.f.Subject != "the parade" || m.f.Predicate != "upset" || m.f.asRead().Predicate != "was angry at" {
		t.Errorf("the fact is now %+v", m.f)
	}
	has(t, (*asks)["repair"][0], "0. (the parade) -[upset]-> (Mel)")
	years := &RawFact{Subject: "Mel", Value: "41", HasValue: true, Predicate: "years old", Quote: "Mel is 41."}
	if m := pp.repairAttribute(context.Background(), years, "", "artist", "integer"); m == nil || m.ref.id != "age" {
		t.Errorf("attribute %+v", m)
	}
}

// TestAFactIsLeftAloneWhenNothingFits keeps a fact as it was read when the model picks no option, when there is none to
// pick from, and when the fact fits already.
func TestAFactIsLeftAloneWhenNothingFits(t *testing.T) {
	ctx, f := context.Background(), &RawFact{Subject: "a", Object: "b", HasObject: true, Predicate: "was angry at"}
	for _, option := range []int{-1, 7} {
		pp, _ := picking(t, option)
		if m := pp.repairRelation(ctx, f, propRef{}, false, "artist", "event"); m != nil {
			t.Errorf("answer %d gave %+v", option, m)
		}
	}
	pp, asks := picking(t, 0)
	if m := pp.repairRelation(ctx, f, propRef{}, false, "career", "career"); m != nil {
		t.Errorf("nothing fits, got %+v", m)
	}
	if m := pp.repairRelation(ctx, f, propRef{id: "upset"}, true, "event", "artist"); m != nil {
		t.Errorf("a relation that fits became %+v", m)
	}
	if m := pp.repairAttribute(ctx, f, "age", "artist", "integer"); m != nil {
		t.Errorf("an attribute that fits became %+v", m)
	}
	if len(*asks) > 0 {
		t.Errorf("the model was asked %v", *asks)
	}
}

// lineRx reads a line of a question about a hierarchy.
var lineRx = regexp.MustCompile(`(?m)^T(\d+) \| (.*)$`)

// arranger answers questions about a hierarchy from the right one, and notes the most classes it was shown.
func arranger(parent map[string]string, most *int) answerFunc {
	var mu sync.Mutex
	return func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		at, names := map[string]int{}, []string{}
		for i, m := range lineRx.FindAllStringSubmatch(userText(req), -1) {
			path := strings.Split(m[2], " > ")
			names = append(names, path[len(path)-1])
			at[path[len(path)-1]] = i
		}
		mu.Lock()
		*most = max(*most, len(names))
		mu.Unlock()
		var out []any
		for i, n := range names {
			if p, ok := at[parent[n]]; ok && parent[n] != "" {
				out = append(out, map[string]any{"id": i, "parents": []any{p}})
			}
		}
		return map[string]any{"types": out}, "end_turn", nil
	}
}

// TestALongListIsArrangedInBlocks finds the hierarchy of 124 classes without a question that shows more than three
// blocks.
func TestALongListIsArrangedInBlocks(t *testing.T) {
	parent, names := map[string]string{"thing": ""}, []string{"thing"}
	for _, kind := range []string{"animal", "tool", "place"} {
		parent[kind], names = "thing", append(names, kind)
		for i := range 40 {
			n := fmt.Sprintf("%c%c %s", 'a'+i%20, 'a'+i/20, kind)
			parent[n], names = kind, append(names, n)
		}
	}
	most, cfg := 0, defaultModelConfig()
	cfg.TreeBlock = 12
	got, err := newModel(arranger(parent, &most), cfg).ProposeParents(context.Background(), names, 0)
	if err != nil {
		t.Fatal(err)
	}
	right := 0
	for n, ps := range got {
		if slices.Contains(ps, parent[n]) {
			right++
		}
	}
	if right < 115 || most > 36 {
		t.Errorf("%d of 123 parents found, at most %d classes in a question", right, most)
	}
	most, cfg.TreeBlock = 0, 0
	if _, err := newModel(arranger(parent, &most), cfg).ProposeParents(context.Background(), names, 0); err != nil ||
		most != len(names) {
		t.Errorf("without blocks a question shows %d, %v", most, err)
	}
}

// TestATreeHasNoCycle leaves out the parents that would close one, also when two trees are joined.
func TestATreeHasNoCycle(t *testing.T) {
	a := newTree([]string{"a", "b", "c"}, map[string][]string{"a": {"b"}, "b": {"c", "b"}, "c": {"a"}})
	if a.path("a") != "c > b > a" || !slices.Equal(a.tops(), []string{"c"}) {
		t.Errorf("tree %v", a.parents)
	}
	both := joined(a, newTree([]string{"d"}, nil))
	both.put("c", "d")
	both.put("d", "a")
	if both.path("a") != "d > c > b > a" || len(both.parents["d"]) != 0 || len(a.parents["c"]) != 0 {
		t.Errorf("joined %v, first %v", both.parents, a.parents)
	}
}

// treeOver is a backend that proposes a hierarchy and otherwise works by rules.
type treeOver struct {
	Backend
	parents map[string][]string
}

// ProposeParents gives the hierarchy.
func (b treeOver) ProposeParents(context.Context, []string, int) (map[string][]string, error) {
	return b.parents, nil
}

// TestAProposedTreeGivesCandidates adds the parents of a proposed hierarchy to what the documents say, when asked.
func TestAProposedTreeGivesCandidates(t *testing.T) {
	for _, whole := range []bool{false, true} {
		p := DefaultParams()
		p.WholeTree = whole
		d := newDiscovery(nil, nil, nil, treeOver{NewHeuristic(), map[string][]string{"gas station": {"building"},
			"building": {"building", "nowhere"}}}, p)
		d.cl = map[string]*cluster{"g": {label: "gas station"}, "b": {label: "building"}, "x": {label: "car"}}
		got := map[string]*counter[string]{}
		d.proposedTree(context.Background(), func(k string) *counter[string] {
			if got[k] == nil {
				got[k] = newCounter[string]()
			}
			return got[k]
		})
		ks := slices.Collect(maps.Keys(got))
		if whole != slices.Equal(ks, []string{"g"}) || (whole && got["g"].get("b") == 0) {
			t.Errorf("asked %v: candidates for %v", whole, ks)
		}
	}
}

// TestTheReaderRefusesOddNumbers checks the parameters of the new parts.
func TestTheReaderRefusesOddNumbers(t *testing.T) {
	for _, p := range []readerParams{{Examples: -1}, {Relations: -1}, {TreeBlock: 2}, {TreeBlock: -1}} {
		if p.Check() == nil {
			t.Errorf("%+v was taken", p)
		}
	}
	if err := (readerParams{Examples: 6, Relations: 20, TreeBlock: 60}).Check(); err != nil {
		t.Error(err)
	}
}
