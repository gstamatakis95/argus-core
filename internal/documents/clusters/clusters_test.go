// Tests of how the clusters follow a document store: changes, deletions, a store without a change feed, a new process
// and a scope that starts over all end with the groups that reading everything at once gives.

package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// lab is the domain over a document store in memory.
type lab struct {
	*testing.T
	s    *Service
	docs *documents.Memory
	in   documents.Scope
	kind map[string]string // of each document
}

// newLab opens the domain over a store that can do what is said.
func newLab(t *testing.T, can documents.Capabilities) *lab {
	t.Helper()
	x, err := db.Open(t.Context(), "memory://", Schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Migrate(t.Context(), Migrations()...); err != nil {
		t.Fatal(err)
	}
	space := strings.NewReplacer("/", "-", "_", "-").Replace(strings.ToLower(t.Name()))
	sc := scope.Scope{Tenant: "clusters", Namespace: space}
	home, err := store.Open(t.Context(), x, sc, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.Open(t.Context(), "memory://")
	if err != nil {
		t.Fatal(err)
	}
	l := &lab{T: t, docs: documents.NewMemoryWith(can), in: sc, kind: map[string]string{}}
	l.s = &Service{Home: home, Jobs: queue, Docs: docs.Reader{Store: l.docs}}
	return l
}

// put adds or changes a document of a kind.
func (l *lab) put(kind string, n int) string {
	return l.write(fmt.Sprintf("%s-%d", kind, n), kind, textOf(kind, n))
}

// textOf is the text of a document of a kind.
func textOf(kind string, n int) string {
	text := map[string]string{
		"denied": "Access denied for user %d from 10.0.0.%d\nThe account is locked for a while and mail was sent",
		"backup": "Nightly backup of volume %d stopped after %d MB\nThe bucket has no space left for the snapshot",
		"scan":   "Firewall %d blocked a scan of %d ports\nThe source stays on the deny list until tomorrow morning",
	}[kind]
	return fmt.Sprintf(text, n, n*7)
}

// write puts a text of a kind under a reference.
func (l *lab) write(ref, kind, body string) string {
	id := l.docs.Put(l.in, documents.Input{SourceRef: ref, Title: ref, Body: body})
	l.kind[id] = kind
	return id
}

// gone deletes a document.
func (l *lab) gone(id string, purge bool) {
	l.Helper()
	if err := l.docs.Delete(l.in, id, purge); err != nil {
		l.Fatal(err)
	}
}

// look tells how the documents are grouped now: the size of every pattern, the largest first.
func (l *lab) look() string {
	l.Helper()
	c, err := l.s.All(l.Context(), l.in, &pb.View{MinSize: 1})
	if err != nil {
		l.Fatal(err)
	}
	var out []string
	for _, t := range c.Topics {
		for _, p := range t.Patterns {
			out = append(out, fmt.Sprintf("%s %d", l.kind[strings.TrimPrefix(p.Id, patternID)], p.Documents))
		}
	}
	slices.Sort(out)
	return fmt.Sprintf("%d: %s", c.Documents, strings.Join(out, ", "))
}

// want compares how the documents are grouped, here and in a process that has just started.
func (l *lab) want(groups string) {
	l.Helper()
	if got := l.look(); got != groups {
		l.Errorf("grouped as %s, not %s", got, groups)
	}
	here := l.s
	defer func() { l.s = here }()
	l.s = &Service{Home: here.Home, Jobs: here.Jobs, Docs: here.Docs}
	if got := l.look(); got != groups {
		l.Errorf("a new process groups as %s, not %s", got, groups)
	}
}

// TestFollowingDocuments adds, changes and deletes documents in a store with a feed and in one without.
func TestFollowingDocuments(t *testing.T) {
	for name, can := range map[string]documents.Capabilities{
		"feed": {Revisions: true, Offsets: true, Feed: true}, "no feed": {Offsets: true}} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, can)
			l.want("0: ")
			var ids []string
			for n := 1; n <= 5; n++ {
				ids = append(ids, l.put("denied", n))
				l.put("backup", n)
			}
			l.want("10: backup 5, denied 5")
			l.put("scan", 1)
			l.want("11: backup 5, denied 5, scan 1")
			ids[0] = l.write("denied-1", "scan",
				"Firewall 9 blocked a scan of 90 ports\nThe source stays on the deny list until tomorrow morning")
			l.want("11: backup 5, denied 4, scan 2")
			l.gone(ids[1], false)
			l.gone(ids[2], true)
			l.want("9: backup 5, denied 2, scan 2")
		})
	}
}

// Tests of looking at very few documents, and at those of which no two share a word.

// Tests of the groups that documents are in already: the values of a field, the subjects of a tree, looking inside one
// of them, and what becomes of the groups when labels change.

// shelfTree is a tree of subjects that a test files documents under.
type shelfTree struct {
	tree  Tree
	filed []Labelled
}

// By is the subject.
func (*shelfTree) By() pb.By { return pb.By_BY_SUBJECT }

// Choices is the one tree.
func (s *shelfTree) Choices(context.Context) ([]*pb.Choice, error) {
	return []*pb.Choice{{Of: "t", Name: s.tree.Name}}, nil
}

// Tree is the tree.
func (s *shelfTree) Tree(_ context.Context, of string) (*Tree, error) {
	if of != "t" {
		return nil, fault.NotFound("there is no tree %s", of)
	}
	return &s.tree, nil
}

// Changed goes through what was filed, a few at a time.
func (s *shelfTree) Changed(_ context.Context, _, after string, _ int) ([]Labelled, string, bool, error) {
	at, _ := strconv.Atoi(after)
	to := min(at+3, len(s.filed))
	return s.filed[at:to], strconv.Itoa(to), to > at, nil
}

// labelled opens a lab whose documents have fields and subjects.
func labelledLab(t *testing.T, can documents.Capabilities) (*lab, *shelfTree) {
	t.Helper()
	l := newLab(t, can)
	tree := &shelfTree{tree: Tree{Name: "Desk", Version: "1", Groups: []Label{{ID: "safety", Name: "Safety"},
		{ID: "doors", Parent: "safety", Name: "Doors"}, {ID: "walls", Parent: "safety", Name: "Walls"},
		{ID: "copies", Name: "Copies", About: "Backups"}}}}
	l.s.Labels = []Labels{tree, ByField{Docs: l.s.Docs}}
	for n := 1; n <= 6; n++ {
		team := map[bool]string{true: "north", false: "south"}[n%2 == 0]
		tree.filed = append(tree.filed, Labelled{l.tagged("denied", n, team), "doors"},
			Labelled{l.tagged("scan", n, team), "walls"}, Labelled{l.tagged("backup", n, team), "copies"})
	}
	tree.filed = append(tree.filed, Labelled{l.tagged("denied", 7, ""), ""},
		Labelled{l.tagged("scan", 7, ""), "safety"})
	return l, tree
}

// tagged writes a document with a team in its metadata.
func (l *lab) tagged(kind string, n int, team string) string {
	meta := map[string]any{"number": fmt.Sprint(kind, n)}
	if team != "" {
		meta["team"] = team
	}
	ref := fmt.Sprintf("%s-%d", kind, n)
	id := l.docs.Put(l.in, documents.Input{SourceRef: ref, Title: ref, Body: textOf(kind, n), Meta: meta})
	l.kind[id] = kind
	return id
}

// TestPicturesOfGroups draws groups that are there already.
func TestPicturesOfGroups(t *testing.T) {
	l, _ := labelledLab(t, documents.Capabilities{Feed: true})
	v := &pb.View{By: pb.By_BY_SUBJECT, Of: "t"}
	m, err := l.s.Map(t.Context(), l.in, &pb.GetClusterMapRequest{View: v})
	if err != nil || len(m.Spots) != 3 || m.Spots[0].Name != "Safety" || len(m.Spots[0].Patterns) != 2 {
		t.Errorf("map %v (%v)", m, err)
	}
	g, err := l.s.Growth(t.Context(), l.in, &pb.GetClusterGrowthRequest{View: v})
	if err != nil || len(g.Growth) != 3 || g.Growth[1].Name != "Copies" || g.Growth[1].Documents != 6 {
		t.Errorf("growth %v (%v)", g, err)
	}
	if _, err := l.s.Pin(t.Context(), l.in, &pb.PinClusterRequest{View: v, Id: m.Spots[0].Id}, argus); err == nil ||
		!strings.HasPrefix(err.Error(), "only topics that were found") {
		t.Errorf("a subject was pinned: %v", err)
	}
}

// TestLevelsOfGroups goes down the levels of a tree, and asks for the help with groups that are there already.
func TestLevelsOfGroups(t *testing.T) {
	l, _ := labelledLab(t, documents.Capabilities{Feed: true})
	v := &pb.View{By: pb.By_BY_SUBJECT, Of: "t"}
	x, err := l.s.Levels(t.Context(), l.in, &pb.GetClusterLevelsRequest{View: v})
	if err != nil || len(x.Levels) != 2 || x.Levels[1].Topics != 5 || len(x.Trials) != 0 {
		t.Fatalf("levels %v (%v)", x, err)
	}
	n := 0
	for _, f := range x.Flows {
		n += int(f.Documents)
	}
	if n != 20 {
		t.Errorf("%d documents go from one level to the next", n)
	}
	if _, err := l.s.Check(t.Context(), l.in, &pb.CheckClustersRequest{View: v}); err != nil {
		t.Error(err)
	}
	if _, err := l.s.News(t.Context(), l.in, &pb.GetClusterNewsRequest{View: v}); err != nil {
		t.Error(err)
	}
}

// TestATreeOfWordings sets the wordings of a pattern beside those near it, and joins the ones that are alike first.
func TestATreeOfWordings(t *testing.T) {
	l := newLab(t, documents.Capabilities{Feed: true})
	for n := range 3 {
		l.put("denied", n)
		l.write(fmt.Sprint("late-", n), "denied", textOf("denied", n)+" to the owner of it")
		l.put("backup", n)
	}
	v := &pb.View{Distance: 0.9}
	all, err := l.s.All(t.Context(), l.in, v)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range slices.Concat(all.Topics[0].Patterns, all.Topics[len(all.Topics)-1].Patterns) {
		if p.Documents != 6 {
			continue
		}
		c, err := l.s.One(t.Context(), l.in, &pb.GetClusterRequest{View: v, Id: p.Id})
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Wordings) < 2 || len(c.Joins) != len(c.Wordings)-1 || !c.Wordings[0].Inside || !c.Wordings[1].Inside {
			t.Fatalf("wordings %v, joins %v", c.Wordings, c.Joins)
		}
		if j := c.Joins[0]; j.A+j.B != 1 || j.Distance <= 0 || j.Distance > 0.9 {
			t.Errorf("the two wordings of the pattern join at %v", j)
		}
		return
	}
	t.Errorf("no pattern of two wordings: %v", all.Topics)
}

// TestManyValues puts the smallest groups together when there are more than a view shows.
func TestManyValues(t *testing.T) {
	l, _ := labelledLab(t, documents.Capabilities{Feed: true})
	for n := 10; n < 130; n++ {
		l.tagged("backup", n, fmt.Sprintf("team %d", n))
	}
	c, err := l.s.All(t.Context(), l.in, &pb.View{By: pb.By_BY_FIELD, Of: "meta:team"})
	if err != nil {
		t.Fatal(err)
	}
	n := len(c.Topics)
	if n != 100 || c.Topics[n-1].Rest != pb.Rest_REST_NONE || c.Topics[n-2].Rest != pb.Rest_REST_OTHERS ||
		c.Topics[n-2].Documents != 24 {
		t.Errorf("%d groups, the last are %v and %v", n, c.Topics[n-2], c.Topics[n-1])
	}
}

// Tests of which documents a pin gets, and of what a model made of a document that is purged meanwhile.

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

// Tests of what the steps keep up to date: how many texts a labelling has yet to read, and what a job looks at for a
// pinned cluster.

// TestLabelsTakeRoomInMemory forgets the labels that were not looked at for the longest time when they take more room
// than a process has for documents.
func TestLabelsTakeRoomInMemory(t *testing.T) {
	c := &corpus{docs: make([]entry, 10), labels: map[string]*labelled{}}
	now := time.Now()
	for n, key := range []string{"old", "new", "newest"} {
		l := &labelled{in: map[string]int32{}, used: now.Add(time.Duration(n) * time.Minute)}
		for d := range 10 {
			l.in[fmt.Sprint(d)] = 0
		}
		c.keepLabels(key, l, 20)
	}
	if c.labels["old"] != nil || c.labels["new"] == nil || c.labels["newest"] == nil || c.size() != 20 {
		t.Errorf("%d labels are held, they take the room of %d documents", len(c.labels), c.size())
	}
	c.keepLabels("large", &labelled{used: now.Add(time.Hour)}, 1)
	if len(c.labels) != 1 || c.labels["large"] == nil {
		t.Errorf("what somebody looks at now is not held: %d labels", len(c.labels))
	}
}

// Tests of the grouping: which texts go together, what is said about the groups, and that the same texts always give
// the same groups.

// standard is the standard algorithm for patterns.
func standard(t *testing.T) Patterner {
	t.Helper()
	p, err := Patterns.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// grown is texts taken in one after the other.
func grown(p Patterner, texts []string) *Forest {
	c := p.Open()
	for i, s := range texts {
		c.Weigh(c.Add(p.Wording(s)), 1)
		if i%50 == 7 {
			c.Forest()
		}
	}
	return c.Forest()
}

// groupingLines are texts of two patterns, 8 and 6 of them, and two that are like no other.
func groupingLines() []string {
	var out []string
	names := strings.Fields("alice bob carol dimitra erik fatima hana ivan")
	for i, n := range names {
		out = append(out, fmt.Sprintf("Access denied for user %s from 10.0.0.%d because the session expired", n,
			i))
	}
	for i := range 6 {
		out = append(out, fmt.Sprintf("Backup job %x finished after %d seconds and wrote %d files to the archive",
			0xab12c+i*7919, i*31, i*977))
	}
	return append(out, "The quarterly planning meeting moves to the large room",
		"Καλημέρα από την Αθήνα, όλα πάνε καλά")
}

// TestCutNests checks that a larger distance only joins groups.
func TestCutNests(t *testing.T) {
	var texts []string
	for i := range 120 {
		words := strings.Fields("the service on host web failed to read the table orders in time and gave up at once")
		words[i%7+3], words[i%5+9] = "x"+string(rune('a'+i%11)), "y"+string(rune('a'+i%4))
		texts = append(texts, strings.Join(words, " "))
	}
	f := grown(standard(t), texts)
	before := f.Cut(0)
	for _, d := range []float64{0.1, 0.3, 0.5, 0.7, 0.9, 1} {
		now := f.Cut(d)
		in := map[int]int{}
		for g := range now {
			for _, l := range now[g].Leaves {
				in[l] = g
			}
		}
		for _, g := range before {
			for _, l := range g.Leaves {
				if in[l] != in[g.Leaves[0]] {
					t.Fatalf("a group of the distance before is split at %v", d)
				}
			}
		}
		if len(now) > len(before) {
			t.Fatalf("%d groups at %v, more than %d", len(now), d, len(before))
		}
		before = now
	}
}

// TestManyWordings keeps every text when a neighbourhood has more wordings than are compared.
func TestManyWordings(t *testing.T) {
	var texts []string
	for i := range 60 {
		code := strings.Repeat(string(rune('a'+i%26)), i/26+1)
		texts = append(texts, "the nightly import of the orders table failed with code "+code+" and stopped")
	}
	f := grown(SharedWords{Run: 3, Varied: 1000, Words: 100, Compared: 5, Alike: 0.35}, texts)
	if n := len(f.Leaves); n > 5 {
		t.Errorf("%d wordings are compared", n)
	}
	n := 0
	for _, g := range f.Cut(0.9) {
		n += g.Texts
	}
	if n != len(texts) {
		t.Errorf("%d texts in groups, want %d", n, len(texts))
	}
}

// TestForget takes texts out again and leaves the groups as if they had never been there.
func TestForget(t *testing.T) {
	texts := groupingLines()
	c := standard(t).Open()
	for _, s := range texts {
		c.Weigh(c.Add(standard(t).Wording(s)), 1)
	}
	c.Forest()
	for i := range texts[:8] {
		c.Weigh(i, 0)
	}
	f := c.Forest()
	gs := f.Cut(0.4)
	if len(gs) != 3 || gs[0].Texts != 6 || f.Texts != len(texts)-8 || f.Of[0] != -1 {
		t.Errorf("groups %+v", gs)
	}
}

// Tests of the places on the plane.

// TestGroupTexts groups texts by their words without vectors, by their vectors when all have one, and copes with one
// text and with none.
func TestGroupTexts(t *testing.T) {
	texts := []string{"the heat shield lost pieces of char", "a new launch pad crane was built",
		"char came off the heat shield", "the crane at the launch pad is late", "pieces of the heat shield cracked",
		"the launch pad needs a second crane"}
	by := KMeans{Restarts: 2, Rounds: 25, Sample: 4000, Small: 4}
	of, words := GroupTexts(by, texts, nil, 2, 3)
	if want := []int{0, 1, 0, 1, 0, 1}; !slices.Equal(of, want) {
		t.Fatalf("by words the groups are %v, want %v", of, want)
	}
	if !slices.Contains(words[0], "shield") || !slices.Contains(words[1], "crane") {
		t.Errorf("the words that tell the groups apart are %v", words)
	}
	vectors := [][]float32{{1, 0}, {1, 0.1}, {0, 1}, {0.1, 1}, {1, 0}, {0, 1}}
	if of, _ = GroupTexts(by, texts, vectors, 2, 3); !slices.Equal(of, []int{0, 0, 1, 1, 0, 1}) {
		t.Errorf("by vectors the groups are %v", of)
	}
	if of, _ = GroupTexts(by, texts[:1], nil, 5, 3); !slices.Equal(of, []int{0}) {
		t.Errorf("one text is in group %v", of)
	}
	if of, _ = GroupTexts(by, nil, nil, 5, 3); len(of) != 0 {
		t.Errorf("no texts are in groups %v", of)
	}
}
