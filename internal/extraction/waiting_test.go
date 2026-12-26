// Steps that ask a model do not wait for each other, and decide the same as one after the other.

package extraction

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// slow answers like the rules, takes a moment for it, and counts how many questions of a step are open at once.
type slow struct {
	*Heuristic
	seen *peaks
	at   int // questions at once, 0 for one after the other
}

// peaks is the most questions of a step that were open at the same time.
type peaks struct {
	mu        sync.Mutex
	now, most map[string]int
}

// open counts a question in, and out again when the function it returns is called.
func (p *peaks) open(step string) func() {
	p.mu.Lock()
	p.now[step]++
	p.most[step] = max(p.most[step], p.now[step])
	p.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	return func() {
		p.mu.Lock()
		p.now[step]--
		p.mu.Unlock()
	}
}

// Workers is how many questions may be open at once.
func (s slow) Workers() int { return s.at }

// DiscoveryViews is how many readings discovery compares.
func (s slow) DiscoveryViews() int { return 3 }

// ForView is the same for every reading.
func (s slow) ForView(int) Backend { return s }

// Extract reads a chunk.
func (s slow) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	defer s.seen.open("extract")()
	return s.Heuristic.Extract(ctx, ch, v, dc)
}

// Define writes a definition that does not begin with what the class is, so that its parent has to be asked for.
func (s slow) Define(ctx context.Context, c ConceptCard, usages []string) (string, error) {
	defer s.seen.open("define")()
	text, err := s.Heuristic.Define(ctx, c, usages)
	return "In these texts: " + text, err
}

// ChooseParent picks a parent. There are few to ask about, so each takes long enough to meet the next one.
func (s slow) ChooseParent(ctx context.Context, c ConceptCard, among []ConceptCard) (int, float64, error) {
	defer s.seen.open("parent")()
	time.Sleep(100 * time.Millisecond)
	return s.Heuristic.ChooseParent(ctx, c, among)
}

// Verify checks a fact.
func (s slow) Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error) {
	defer s.seen.open("verify")()
	return s.Heuristic.Verify(ctx, f, span)
}

// TestQuestionsDoNotWaitForEachOther runs discovery with one question at a time and with six.
func TestQuestionsDoNotWaitForEachOther(t *testing.T) {
	fx, docs := loadFixture(t)
	propose := func(at int) ([]string, *peaks) {
		reg, ctx := openRegistry(t), context.Background()
		be := slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, at}
		res, err := newDiscovery(docs, reg, nil, be, DefaultParams()).Run(ctx, fx.Train, "", "")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{
			Where: expr.Eq("changeset_id", res.ChangesetID), Order: []expr.Order{expr.Asc("idx")}})
		if err != nil {
			t.Fatal(err)
		}
		var ops []map[string]any
		for _, r := range rows {
			ops = append(ops, store.Map(r, "op"))
		}
		return labelled(ops), be.seen
	}
	one, _ := propose(0)
	six, seen := propose(6)
	if len(one) < 30 {
		t.Fatalf("only %d ops", len(one))
	}
	diff(t, "ops", one, six)
	for step, least := range map[string]int{"extract": 7, "define": 4, "parent": 2} {
		if seen.most[step] < least {
			t.Errorf("%s: at most %d at once, want at least %d", step, seen.most[step], least)
		}
	}
}

// stuck reads every chunk but the first at once, and the first only when a fact of another one was checked.
type stuck struct {
	slow
	first   string
	checked chan struct{}
	once    *sync.Once
}

// Extract holds the first chunk back.
func (s stuck) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	if ch.Text == s.first {
		select {
		case <-s.checked:
		case <-time.After(10 * time.Second):
			return nil, context.DeadlineExceeded
		}
	}
	return s.Heuristic.Extract(ctx, ch, v, dc)
}

// Verify tells that a fact was checked.
func (s stuck) Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error) {
	s.once.Do(func() { close(s.checked) })
	return s.Heuristic.Verify(ctx, f, span)
}

// TestFactsAreCheckedWhileOthersAreRead has a chunk that is not read before a fact of another one was checked.
func TestFactsAreCheckedWhileOthersAreRead(t *testing.T) {
	fx, docs := loadFixture(t)
	ctx := context.Background()
	chunks, err := docs.Chunks(ctx, fx.Train[0])
	if err != nil {
		t.Fatal(err)
	}
	be := stuck{slow: slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4},
		first: chunks[0].Text, checked: make(chan struct{}), once: &sync.Once{}}
	start := time.Now()
	prefetch(ctx, docs, be, fx.Train, &SchemaView{}, true)
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("facts wait until everything is read: %v", took)
	}
}
