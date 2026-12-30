// Tests of which documents a pin gets, and of what a model made of a document that is purged meanwhile.

package clusters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// anyGraph is a graph that takes everything.
type anyGraph struct{ connected map[string]int }

// Classes has none.
func (anyGraph) Classes(context.Context, []string) ([]*pb.LinkClass, error) { return nil, nil }

// Add always makes the same entity.
func (anyGraph) Add(context.Context, Node) (string, error) { return "ent_1", nil }

// Known knows every entity.
func (anyGraph) Known(_ context.Context, e string) (string, string, error) { return e, "", nil }

// Connect notes how many documents an entity has.
func (g anyGraph) Connect(_ context.Context, n Node, docs []string, _ func([]string) (map[string]Place, error)) error {
	g.connected[n.Entity] = len(docs)
	return nil
}

// Touched says that nothing changed.
func (anyGraph) Touched(context.Context, string, int) ([]string, string, bool, error) {
	return nil, "1", false, nil
}

// Join does nothing.
func (anyGraph) Join(context.Context, Node, Node, Place) error { return nil }

// Part does nothing.
func (anyGraph) Part(context.Context, string, []string, *commonv1.Author) error { return nil }

// Withdraw does nothing.
func (anyGraph) Withdraw(context.Context, string, *commonv1.Author) (bool, error) { return false, nil }

// slowStore is a document store that reads texts slowly while left is set, as one with a long backlog does.
type slowStore struct {
	*documents.Memory
	left int
}

// List waits before it reads texts.
func (s *slowStore) List(ctx context.Context, sc documents.Scope, q documents.Query) ([]documents.Document, error) {
	if q.Body && s.left > 0 {
		time.Sleep(glance/4 + 100*time.Millisecond)
	}
	return s.Memory.List(ctx, sc, q)
}

// onlyPattern is the id of the only pattern, and how many documents it has.
func onlyPattern(l *lab) (string, int32) {
	l.Helper()
	c, err := l.s.All(l.Context(), l.in, &pb.View{MinSize: 1})
	if err != nil {
		l.Fatal(err)
	}
	for _, t := range c.Topics {
		for _, p := range t.Patterns {
			return p.Id, p.Documents
		}
	}
	l.Fatal("no pattern")
	return "", 0
}

// pinnedIn counts the documents that a pin has.
func pinnedIn(l *lab, pin string) int {
	l.Helper()
	ctx, st, err := l.s.Home.In(l.Context(), l.in)
	if err != nil {
		l.Fatal(err)
	}
	n, err := st.Count(ctx, members, belong(pin))
	if err != nil {
		l.Fatal(err)
	}
	return n
}

// followed runs the job that keeps pins current until nothing is left.
func followed(l *lab) {
	l.Helper()
	for range 3 {
		if _, err := l.s.Follow(l.Context(), jobs.Job{Scope: l.in}); err != nil {
			l.Fatal(err)
		}
	}
}

// TestPinWhileReading pins a pattern while the first reading of the documents still goes on. The documents that
// were stored before the pin and read after it become documents of the pin too.
func TestPinWhileReading(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	l.s.Graph = anyGraph{map[string]int{}}
	for n := range 2*stepSize + 50 {
		l.put("denied", n)
	}
	slow := &slowStore{Memory: l.docs, left: 1}
	l.s.Docs = docs.Reader{Store: slow}
	id, seen := onlyPattern(l)
	if int(seen) != stepSize {
		t.Fatalf("the look saw %d documents, the test wants it to see the first step only", seen)
	}
	pin, err := l.s.Pin(l.Context(), l.in, &pb.PinClusterRequest{Id: id, View: &pb.View{MinSize: 1}}, argus)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pinned with %d documents, %d of %d were read by then", pinnedIn(l, pin.Id), 2*stepSize, 2*stepSize+50)
	slow.left = 0
	followed(l)
	_, now := onlyPattern(l)
	t.Logf("now the pattern has %d and the pin %d", now, pinnedIn(l, pin.Id))
	if got := pinnedIn(l, pin.Id); got != int(now) {
		t.Errorf("the pattern has %d documents, its pin has %d and gets no more", now, got)
	}
}

// TestPinGetsATextChangedInPlace changes the text of a document in a store that keeps the id, so that it now follows a
// pinned pattern. It is in the pattern and in the pin.
func TestPinGetsATextChangedInPlace(t *testing.T) {
	l := newLab(t, documents.Capabilities{Offsets: true, Feed: true})
	l.s.Graph = anyGraph{map[string]int{}}
	for n := 1; n <= 5; n++ {
		l.put("denied", n)
	}
	l.write("other-1", "backup", textOf("backup", 1))
	l.write("other-2", "backup", textOf("backup", 2))
	c, err := l.s.All(l.Context(), l.in, &pb.View{MinSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, tp := range c.Topics {
		for _, p := range tp.Patterns {
			if p.Documents == 5 {
				id = p.Id
			}
		}
	}
	pin, err := l.s.Pin(l.Context(), l.in, &pb.PinClusterRequest{Id: id, View: &pb.View{MinSize: 1}}, argus)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	l.write("other-1", "denied", textOf("denied", 77))
	l.put("denied", 6)
	followed(l)
	one, err := l.s.One(l.Context(), l.in, &pb.GetClusterRequest{Id: id, View: &pb.View{MinSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if got := pinnedIn(l, pin.Id); got != int(one.Documents) {
		t.Errorf("the pattern has %d documents, its pin has %d", one.Documents, got)
	}
}

// TestLeftOutStaysOut takes a document out of a pin. A new revision of the same source stays out too.
func TestLeftOutStaysOut(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	l.s.Graph = anyGraph{map[string]int{}}
	var ids []string
	for n := 1; n <= 5; n++ {
		ids = append(ids, l.put("denied", n))
	}
	id, _ := onlyPattern(l)
	pin, err := l.s.Pin(l.Context(), l.in, &pb.PinClusterRequest{Id: id, View: &pb.View{MinSize: 1}}, argus)
	if err != nil {
		t.Fatal(err)
	}
	followed(l)
	got, err := l.s.Change(l.Context(), l.in, &pb.ChangePinRequest{PinId: pin.Id, LeaveOutIds: ids[:1]}, argus)
	if err != nil || got.Documents != 4 || got.LeftOut != 1 {
		t.Fatal(got, err)
	}
	time.Sleep(5 * time.Millisecond)
	l.write("denied-1", "denied", textOf("denied", 1)+" again")
	followed(l)
	ctx, st, _ := l.s.Home.In(l.Context(), l.in)
	rows, err := st.Rows(ctx, members, store.Query{Where: expr.Eq("pin_id", pin.Id)})
	if err != nil {
		t.Fatal(err)
	}
	out := 0
	for _, r := range rows {
		if store.Bool(r, "left_out") {
			out++
		}
	}
	if n := pinnedIn(l, pin.Id); n != 4 || out != 1 {
		t.Errorf("after a new revision of the document that was taken out, the pin has %d documents and %d taken "+
			"out. It had 4 and 1", n, out)
	}
}

// purging is a model that names topics. While it is asked, the document it was shown is purged.
type purging struct {
	l    *lab
	shot func(examples []string)
}

// Asks is how many topics and examples it takes.
func (purging) Asks() (int, int) { return 20, 3 }

// Name names every topic after its examples were purged.
func (n purging) Name(_ context.Context, all []told, from, to int) (map[int]said, error) {
	out := map[int]said{}
	for i := from; i <= to; i++ {
		n.shot(all[i-1].Examples)
		out[i] = said{Name: "Salary: " + strings.Join(strings.Fields(all[i-1].Examples[0])[8:14], " ")}
	}
	return out, nil
}

// TestNoNameFromAPurgedDocument purges a document while the model that names its topic is asked. The name that the
// model made of it is not kept.
func TestNoNameFromAPurgedDocument(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	text := "Payroll note for the Zanzibar office\nThe salary of %s is %d euros and stays secret"
	ids := map[string]string{}
	for i, who := range []string{"Quetzal", "Example", "Sample"} {
		body := fmt.Sprintf(text, who, 100000+i)
		ids[body] = l.write(fmt.Sprintf("pay-%d", i), "pay", body)
	}
	ctx, st, err := l.s.Home.In(l.Context(), l.in)
	if err != nil {
		t.Fatal(err)
	}
	shown := ""
	w := &naming{s: l.s, st: st}
	w.n = purging{l, func(examples []string) {
		for body, id := range ids {
			if strings.Contains(examples[0], body) {
				shown = id
			}
		}
		l.gone(shown, true)
		if err := l.s.Gone(l.Context(), l.in, []string{shown}); err != nil {
			t.Fatal(err)
		}
	}}
	if err := l.s.see(ctx, l.in, &pb.View{MinSize: 1, By: pb.By_BY_WORDS}, w.collect); err != nil {
		t.Fatal(err)
	}
	if err := w.ask(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Rows(ctx, names, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		t.Errorf("the document %s was purged, and a name made from it is kept: %q (docs %q)", shown,
			store.Str(r, "name"), store.Str(r, "docs"))
	}
}

// TestPinnedOnce pins a pattern twice from what was seen before the first pin, as a double click does.
func TestPinnedOnce(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	l.s.Graph = anyGraph{map[string]int{}}
	for n := range 5 {
		l.put("denied", n+1)
	}
	id, _ := onlyPattern(l)
	var wg sync.WaitGroup
	var made atomic.Int64
	for range 4 {
		wg.Go(func() {
			if _, err := l.s.Pin(l.Context(), l.in, &pb.PinClusterRequest{Id: id, View: &pb.View{MinSize: 1}},
				argus); err == nil {
				made.Add(1)
			}
		})
	}
	wg.Wait()
	if made.Load() != 1 {
		t.Errorf("one cluster has %d pins", made.Load())
	}
}

// reader may read and nothing else.
type reader struct{}

// Check allows what reading takes.
func (reader) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	return action == access.OntologyRead, "", nil
}

// TestAskingTakesTheRightToAsk looks at a cluster as somebody who may read and not ask. No call of a model comes of it.
func TestAskingTakesTheRightToAsk(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	for n := range 5 {
		l.put("denied", n+1)
	}
	id, _ := onlyPattern(l)
	ctx := access.WithAuthorizer(l.Context(), reader{})
	ask := &pb.ExplainClusterRequest{Id: id, View: &pb.View{MinSize: 1}, UseModel: true}
	if _, err := l.s.Explain(ctx, l.in, ask); !errors.Is(err, fault.ErrForbidden) {
		t.Errorf("a reader has a model asked: %v", err)
	}
	ask.UseModel = false
	if _, err := l.s.Explain(ctx, l.in, ask); err != nil {
		t.Error(err)
	}
	inside, st, err := l.s.Home.In(ctx, l.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.s.fileReading(inside, st); err != nil {
		t.Fatal(err)
	}
	if due, err := l.s.Jobs.Due(ctx, []string{ReadKind}); err != nil || due {
		t.Errorf("a reader has documents read by a model: %v, %v", due, err)
	}
}
