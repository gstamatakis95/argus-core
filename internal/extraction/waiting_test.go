// Steps that ask a model do not wait for each other, and decide the same as one after the other.

package extraction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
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

// paid counts the chunks that were read.
type paid struct {
	slow
	n *atomic.Int64
}

// Extract reads a chunk, slowly enough to be stopped.
func (p paid) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	p.n.Add(1)
	time.Sleep(time.Millisecond)
	return p.Heuristic.Extract(ctx, ch, v, dc)
}

// away are documents whose store cannot be written to.
type away struct{ Docs }

// Hold fails.
func (away) Hold(context.Context, string, string, func(context.Context) error) (bool, error) {
	return false, errors.New("the database is away")
}

// TestAFailedRunStopsAsking fails at the first write and expects next to nothing to be read of the batch after it.
func TestAFailedRunStopsAsking(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		var ids []string
		for i := range 2 * together {
			in := l.input(l.fx.Train[0])
			in.SourceRef = fmt.Sprint("copy-", i)
			ids = append(ids, l.mem.Put(scope.Default, in))
		}
		b, err := l.s.bind(l.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		be := paid{slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4}, &atomic.Int64{}}
		ctx := withCancel(l.ctx, func(context.Context) error { return nil })
		if _, err = newPopulation(away{b.docs}, b.reg, b.k, be, DefaultPopParams()).Run(ctx, ids, ""); err == nil {
			t.Fatal("the run did not fail")
		}
		chunks, err := b.docs.Chunks(l.ctx, ids[0])
		if most := int64((together + together/4) * len(chunks)); err != nil || be.n.Load() > most {
			t.Errorf("%d chunks were read, want at most %d (%v)", be.n.Load(), most, err)
		}
	})
}

// alike gives the verdicts of a test and counts the questions.
type alike struct {
	slow
	same  func(a, b string) bool
	asked *sync.Map
	n     *atomic.Int64
}

// SameConcept answers and notes a question. Like a model backend it answers the same question for free.
func (s alike) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	if _, again := s.asked.LoadOrStore([2]string{a.Label, b.Label}, true); !again {
		s.n.Add(1)
	}
	if s.same(a.Label, b.Label) {
		return "same", 1, nil
	}
	return "different", 1, nil
}

// TestAskingAheadCostsNothing checks that questions asked side by side are no more than one after the other, and that
// the groups are the same.
func TestAskingAheadCostsNothing(t *testing.T) {
	words := []string{"a1", "b1", "a2", "c1", "b2", "a3", "c2", "d1", "a4", "b3", "a5", "e1"}
	for name, same := range map[string]func(a, b string) bool{
		"one thing":    func(string, string) bool { return true },
		"some things":  func(a, b string) bool { return a[0] == b[0] },
		"many things":  func(string, string) bool { return false },
		"contrary":     func(a, b string) bool { return (a[0]+b[1])%3 == 0 },
		"one and rest": func(a, b string) bool { return a[0] == 'a' && b[0] == 'a' },
	} {
		run := func(at int, step func(d *Discovery) string) (string, int64) {
			be := alike{slow{NewHeuristic(), nil, at}, same, &sync.Map{}, &atomic.Int64{}}
			d := newDiscovery(nil, nil, nil, be, DefaultParams())
			d.p.EmbedNeighbours = -1
			d.types, d.surface = map[string]*typeObs{}, map[string]*counter[string]{}
			return step(d), be.n.Load()
		}
		for what, step := range map[string]func(d *Discovery) string{
			"words": func(d *Discovery) string {
				cand, g := strset{}, newGroups[string]()
				for _, w := range words {
					d.typesGet(w)
					cand[w] = true
					g.add(w)
				}
				d.neighbours(context.Background(), cand, g)
				return fmt.Sprint(g.root)
			},
			"properties": func(d *Discovery) string {
				var all []*prop
				for i, w := range words {
					p := &prop{kind: "data", label: w, members: []string{w}, flip: map[string]bool{},
						labels: map[string]string{}, forms: map[string]*counter[string]{}, pairs: map[pair]strset{},
						bySD: map[pair]strset{}, docs: strset{}, dtypes: newCounter[string]()}
					if i%5 == 1 {
						p.bound = w
					}
					all = append(all, p)
				}
				var left []string
				for _, p := range d.mergeSame(context.Background(), all) {
					left = append(left, fmt.Sprint(p.members))
				}
				return fmt.Sprint(left)
			},
		} {
			one, before := run(1, step)
			six, ahead := run(6, step)
			if one != six || before != ahead {
				t.Errorf("%s, %s: %d questions give %s, and %d side by side %s", what, name, before, one, ahead, six)
			}
		}
	}
}

// slowGen counts the requests that are under way.
type slowGen struct {
	fakeGen
	seen *peaks
}

// Generate takes a moment to answer.
func (g *slowGen) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	defer g.seen.open("request")()
	return g.fakeGen.Generate(ctx, r)
}

// TestWorkersIsTheMostRequestsAtOnce reads facts and discovers with a model that takes four requests at once.
func TestWorkersIsTheMostRequestsAtOnce(t *testing.T) {
	fx, docs := loadFixture(t)
	cfg := defaultModelConfig()
	cfg.Workers = 4
	for name, work := range map[string]func(be Backend) error{
		"reading": func(be Backend) error {
			prefetch(context.Background(), docs, be, fx.Train, &SchemaView{}, true)
			return nil
		},
		"discovery": func(be Backend) error {
			_, err := newDiscovery(docs, openRegistry(t), nil, be, DefaultParams()).Run(context.Background(), fx.Train,
				"", "")
			return err
		},
	} {
		g := &slowGen{fakeGen{answers: modelAnswers()}, &peaks{now: map[string]int{}, most: map[string]int{}}}
		if err := work(newModel(g, cfg)); err != nil {
			t.Fatal(err)
		}
		if most := g.seen.most["request"]; most != 4 {
			t.Errorf("%s: %d requests at once, want 4", name, most)
		}
	}
}

// oneFails is a backend whose second reading fails while the others wait to be ended.
type oneFails struct {
	slow
	view int
}

// ForView is one reading.
func (s oneFails) ForView(i int) Backend { return oneFails{s.slow, i} }

// Extract fails in the second reading and waits in the others.
func (s oneFails) Extract(ctx context.Context, _ Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	if s.view == 1 {
		return nil, errors.New("the model is away")
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(10 * time.Second):
		return &Extraction{}, nil
	}
}

// TestTheFirstFailedReadingEndsTheOthers checks that discovery does not wait for readings that nobody will use.
func TestTheFirstFailedReadingEndsTheOthers(t *testing.T) {
	fx, docs := loadFixture(t)
	be := oneFails{slow: slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4}}
	start := time.Now()
	_, err := newDiscovery(docs, openRegistry(t), nil, be, DefaultParams()).Run(context.Background(), fx.Train, "", "")
	if err == nil || !strings.Contains(err.Error(), "the model is away") || time.Since(start) > 9*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}
