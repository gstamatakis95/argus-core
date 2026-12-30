// Tests of how the clusters follow a document store: changes, deletions, a store without a change feed, a new process
// and a scope that starts over all end with the groups that reading everything at once gives.

package clusters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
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

// TestNothingIsLeft deletes every document and finds no word of them in the tables.
func TestNothingIsLeft(t *testing.T) {
	l := newLab(t, documents.Capabilities{Feed: true})
	ids := []string{l.put("denied", 1), l.put("denied", 2), l.put("scan", 1)}
	l.want("3: denied 2, scan 1")
	for _, id := range ids {
		l.gone(id, true)
	}
	if err := l.s.Gone(l.Context(), l.in, ids); err != nil {
		t.Fatal(err)
	}
	if n, err := l.s.Home.Count(l.Context(), wordings, nil); err != nil || n != 0 {
		t.Errorf("%d wordings are left (%v)", n, err)
	}
	l.want("0: ")
}

// TestStartingOver gives the scope the state of another one, as a copied namespace has it, and it reads everything
// again.
func TestStartingOver(t *testing.T) {
	l := newLab(t, documents.Capabilities{Feed: true})
	l.put("denied", 1)
	l.put("denied", 2)
	l.want("2: denied 2")
	ctx := l.Context()
	x, err := stateOf(ctx, l.s.Home)
	if err != nil || x == nil {
		t.Fatal(x, err)
	}
	x.shape = "somebody else's"
	if err := x.save(ctx, l.s.Home); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Home.Delete(ctx, places, expr.In("wording", "")); err != nil {
		t.Fatal(err)
	}
	l.put("scan", 1)
	l.want("3: denied 2, scan 1")
}

// TestStoppingHalfway takes documents in with no time to do it, a step at a look, and says how many are left.
func TestStoppingHalfway(t *testing.T) {
	l := newLab(t, documents.Capabilities{Feed: true})
	for n := range stepSize + 10 {
		l.put("denied", n)
	}
	ctx, st, err := l.s.Home.In(l.Context(), l.in)
	if err != nil {
		t.Fatal(err)
	}
	if left, err := l.s.take(ctx, st, time.Now().Add(-time.Second)); err != nil || !left {
		t.Fatalf("nothing is left after one step (%v)", err)
	}
	if n, err := st.Count(ctx, places, nil); err != nil || n != stepSize {
		t.Fatalf("%d documents after one step (%v)", n, err)
	}
	l.want(fmt.Sprintf("%d: denied %d", stepSize+10, stepSize+10))
}

// TestMarks keeps a centre as text and knows it again, and tells another one apart.
func TestMarks(t *testing.T) {
	a, b := make([]float32, 2000), make([]float32, 2000)
	for i := range a {
		a[i], b[i] = float32(i%7), float32((i+3)%7)
	}
	m := readMark(markOf(a).text())
	if same := m.alike(markOf(a).spread(2000)); same < 0.999 {
		t.Errorf("the same centre is %.3f alike", same)
	}
	if other := m.alike(markOf(b).spread(2000)); other >= sameTopic {
		t.Errorf("another centre is %.3f alike", other)
	}
	if len(readMark("%").at) != 0 {
		t.Error("a broken mark was read")
	}
}

// Tests of looking at very few documents, and at those of which no two share a word.

// TestFewDocuments looks at namespaces with very few or odd documents.
func TestFewDocuments(t *testing.T) {
	cases := map[string][]string{
		"one":         {"Zanzibar Quetzal salary of Ms Example is 123456 euros\nNothing else"},
		"one short":   {"hello"},
		"empty":       {""},
		"two same":    {"the quick brown fox jumps", "the quick brown fox jumps over"},
		"two apart":   {"alpha beta gamma delta", "one two three four five"},
		"numbers":     {"12345 67890", "555 666 777"},
		"three apart": {"alpha beta gamma delta", "one two three four five", "red green blue yellow"},
		"marks":       {"!!! ??? ...", "--- ___ ***"},
	}
	for name, texts := range cases {
		for _, v := range []*pb.View{{MinSize: 1}, {MinSize: 1, By: pb.By_BY_WORDS}, {Topics: 5}} {
			t.Run(fmt.Sprintf("%s %v", name, v), func(t *testing.T) {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("panic: %v", r)
					}
				}()
				l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
				for i, x := range texts {
					l.write(fmt.Sprintf("d-%d", i), "x", x)
				}
				c, err := l.s.All(l.Context(), l.in, v)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%d documents, %d topics", c.Documents, len(c.Topics))
			})
		}
	}
}

// TestInsideASmallGroup looks inside a value that one document has, in a namespace with many documents.
func TestInsideASmallGroup(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	l.s.Labels = []Labels{ByField{Docs: l.s.Docs}}
	for n := 1; n <= 20; n++ {
		l.docs.Put(l.in, documents.Input{SourceRef: fmt.Sprintf("d-%d", n), Body: textOf("denied", n),
			Meta: map[string]any{"severity": "low"}})
	}
	l.docs.Put(l.in, documents.Input{SourceRef: "one", Body: textOf("backup", 1),
		Meta: map[string]any{"severity": "high"}})
	src, err := l.s.Sources(l.Context(), l.in)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range src.Sources {
		for _, c := range s.Choices {
			t.Logf("offered: %v %s, %d groups", s.By, c.Of, c.Groups)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("looking inside severity high, which one document has: panic: %v", r)
		}
	}()
	c, err := l.s.All(l.Context(), l.in, &pb.View{Inside: &pb.Inside{By: pb.By_BY_FIELD, Of: "meta:severity",
		Label: "high"}})
	t.Log(c.GetDocuments(), err)
}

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

// told writes the groups of a view: their names, their documents and the sizes of their patterns.
func (l *lab) told(v *pb.View) string {
	l.Helper()
	c, err := l.s.All(l.Context(), l.in, v)
	if err != nil {
		return err.Error()
	}
	out := make([]string, len(c.Topics))
	for i, t := range c.Topics {
		sizes := make([]string, len(t.Patterns))
		for k, p := range t.Patterns {
			sizes[k] = fmt.Sprintf("%s %d", l.kind[strings.TrimPrefix(p.Id, patternID)], p.Documents)
		}
		slices.Sort(sizes)
		out[i] = fmt.Sprintf("%s %d (%s)", t.Name, t.Documents, strings.Join(sizes, ", "))
	}
	return strings.Join(out, "; ")
}

// TestGroupsThatAreThere groups by a field and by subjects, at both levels and inside a group.
func TestGroupsThatAreThere(t *testing.T) {
	field := func(v *pb.View) *pb.View {
		v.By, v.Of = pb.By_BY_FIELD, "meta:team"
		return v
	}
	subject := func(v *pb.View) *pb.View {
		v.By, v.Of = pb.By_BY_SUBJECT, "t"
		return v
	}
	safety := &pb.Inside{By: pb.By_BY_SUBJECT, Of: "t", Label: "safety"}
	for name, can := range map[string]documents.Capabilities{
		"feed": {Revisions: true, Offsets: true, Feed: true}, "no feed": {Offsets: true}} {
		t.Run(name, func(t *testing.T) {
			l, tree := labelledLab(t, can)
			for _, c := range []struct {
				view *pb.View
				want string
			}{
				{field(&pb.View{}), "north 9 (backup 3, denied 3, scan 3); south 9 (backup 3, denied 3, scan 3); " +
					"No value 2 ()"},
				{subject(&pb.View{}), "Safety 13 (denied 6, scan 7); Copies 6 (backup 6); In no subject 1 ()"},
				{subject(&pb.View{Level: 2}), "Copies 6 (backup 6); Doors 6 (denied 6); Walls 6 (scan 6); " +
					"Safety 1 (); In no subject 1 ()"},
				{subject(&pb.View{Inside: safety}), "Doors 6 (denied 6); Walls 6 (scan 6); Safety 1 ()"},
				{field(&pb.View{Inside: safety}),
					"north 6 (denied 3, scan 3); south 6 (denied 3, scan 3); No value 1 ()"},
				{subject(&pb.View{Inside: &pb.Inside{By: pb.By_BY_FIELD, Of: "meta:team"}}),
					"Safety 1 (); In no subject 1 ()"},
				{&pb.View{By: pb.By_BY_FIELD}, "of must say which field or taxonomy to group by. ListClusterSources " +
					"names them"},
				{&pb.View{By: pb.By_BY_FIELD, Of: "team"}, "there is no field \"team\". ListClusterSources names the " +
					"fields"},
				{subject(&pb.View{Inside: &pb.Inside{By: pb.By_BY_SUBJECT, Of: "t", Label: "gone"}}),
					"there is no group gone any more"},
				{&pb.View{Inside: &pb.Inside{By: pb.By_BY_WORDS, Of: "t"}}, "inside must name a value of a field, or " +
					"a subject of a taxonomy"},
			} {
				if got := l.told(c.view); got != c.want {
					t.Errorf("%v is\n%s, not\n%s", c.view, got, c.want)
				}
			}
			tree.filed = append(tree.filed, Labelled{tree.filed[0].Doc, "copies"})
			if got := l.told(subject(&pb.View{})); !strings.HasPrefix(got, "Safety 12 (denied 5, scan 7); Copies 7") {
				t.Errorf("after filing again: %s", got)
			}
			l.docs.Put(l.in, documents.Input{SourceRef: "backup-1", Body: textOf("backup", 91),
				Meta: map[string]any{"team": "west"}})
			if got := l.told(field(&pb.View{})); !strings.Contains(got, "west 1") {
				t.Errorf("after another value: %s", got)
			}
			tree.tree.Groups[1].Name, tree.tree.Version = "Gates", "2"
			if got := l.told(subject(&pb.View{Level: 2})); !strings.Contains(got, "Gates 5") {
				t.Errorf("after another name: %s", got)
			}
		})
	}
}

// TestFoundInsideAGroup finds topics among the documents of one subject only.
func TestFoundInsideAGroup(t *testing.T) {
	l, _ := labelledLab(t, documents.Capabilities{Feed: true})
	v := &pb.View{By: pb.By_BY_WORDS, Topics: 2, Inside: &pb.Inside{By: pb.By_BY_SUBJECT, Of: "t", Label: "safety"}}
	c, err := l.s.All(t.Context(), l.in, v)
	if err != nil {
		t.Fatal(err)
	}
	if c.Documents != 13 || c.AllDocuments != 20 || len(c.Topics) != 2 || c.InsideName != "Safety" ||
		c.View.Inside.GetLabel() != "safety" {
		t.Errorf("inside the subject: %v", c)
	}
	one, err := l.s.One(t.Context(), l.in, &pb.GetClusterRequest{View: v, Id: c.Topics[0].Id})
	if err != nil || one.Documents != c.Topics[0].Documents || len(one.Listed) != int(one.Documents) {
		t.Errorf("one topic: %v (%v)", one, err)
	}
	all, err := l.s.All(t.Context(), l.in, &pb.View{By: pb.By_BY_WORDS})
	if err != nil || all.Documents != 20 {
		t.Errorf("all documents again: %v (%v)", all.GetDocuments(), err)
	}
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

// TestSources lists what the documents can be grouped by, and proposes a field with few values only.
func TestSources(t *testing.T) {
	l, _ := labelledLab(t, documents.Capabilities{Feed: true})
	got, err := l.s.Sources(t.Context(), l.in)
	if err != nil {
		t.Fatal(err)
	}
	var by []pb.By
	for _, s := range got.Sources {
		by = append(by, s.By)
	}
	if !slices.Equal(by, []pb.By{pb.By_BY_SUBJECT, pb.By_BY_MEANING, pb.By_BY_WORDS, pb.By_BY_FIELD}) ||
		got.Sources[1].Missing == "" || got.Sources[2].Missing != "" {
		t.Errorf("sources %v", got.Sources)
	}
	fields := got.Sources[3].Choices
	if len(fields) != 1 || fields[0].Of != "meta:team" || fields[0].Groups != 2 ||
		math.Abs(fields[0].Share-0.9) > 1e-9 {
		t.Errorf("fields %v", fields)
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

// Tests of what the steps keep up to date: how many texts a labelling has yet to read, and what a job looks at for a
// pinned cluster.

// labelledFirst adds a labelling that is done and has read some documents, or their wordings.
func (l *lab) labelledFirst(name string, each bool, docs []string) {
	l.Helper()
	ctx, st, err := l.s.Home.In(l.Context(), l.in)
	if err != nil {
		l.Fatal(err)
	}
	x, err := stateOf(ctx, st)
	if err != nil || x == nil {
		l.Fatal(x, err)
	}
	texts := docs
	if !each {
		of, err := st.Distinct(ctx, places, expr.In("id", docs...), "wording")
		if err != nil {
			l.Fatal(err)
		}
		texts = nil
		for w := range of {
			texts = append(texts, w.(string))
		}
	}
	row := store.Row{"id": name, "criterion": "", "many": int64(0), "each": each, "max_calls": int64(1),
		"calls": int64(1), "texts": int64(len(texts)), "left_over": int64(0), "step": x.step, "state": done, "note": "",
		"drafted": true, "grown": false, "seq": int64(1), "author_kind": "user", "author": "dana", "at": nil}
	if _, err := st.Insert(ctx, labellings, row); err != nil {
		l.Fatal(err)
	}
	for _, s := range texts {
		if _, err := st.Insert(ctx, tagged, store.Row{"id": taggedID(name, s), "labelling": name, "text": s,
			"label": "", "seq": int64(1)}); err != nil {
			l.Fatal(err)
		}
	}
	if err := recount(ctx, st, row, x.step); err != nil {
		l.Fatal(err)
	}
}

// unreadNow takes in what changed, and compares the count that the steps kept with one of all texts.
func (l *lab) unreadNow(what string) {
	l.Helper()
	l.look()
	ctx, st, err := l.s.Home.In(l.Context(), l.in)
	if err != nil {
		l.Fatal(err)
	}
	x, err := stateOf(ctx, st)
	if err != nil {
		l.Fatal(err)
	}
	rows, err := st.Rows(ctx, labellings, store.Query{})
	if err != nil {
		l.Fatal(err)
	}
	for _, r := range rows {
		left, err := unlabelled(ctx, st, store.Str(r, "id"), store.Bool(r, "each"))
		if err != nil {
			l.Fatal(err)
		}
		if store.Int(r, "step") != x.step || store.Int(r, "left_over") != int64(len(left)) {
			l.Errorf("after %s the labelling %s is at step %d of %d with %d texts left, there are %d", what,
				store.Str(r, "id"), store.Int(r, "step"), x.step, store.Int(r, "left_over"), len(left))
		}
	}
}

// TestUnreadTextsAreCountedAsTheyCome adds, changes and deletes documents. The count of what a labelling has not read
// follows without a look at all texts.
func TestUnreadTextsAreCountedAsTheyCome(t *testing.T) {
	for name, can := range map[string]documents.Capabilities{
		"feed": {Revisions: true, Offsets: true, Feed: true}, "no feed": {Offsets: true}} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, can)
			var ids []string
			for n := range 4 {
				ids = append(ids, l.put("denied", n), l.put("backup", n))
			}
			l.look()
			l.labelledFirst("each", true, ids[:6])
			l.labelledFirst("texts", false, ids[:1])
			l.unreadNow("the start")
			l.put("scan", 1)
			l.unreadNow("a new text")
			l.put("scan", 2)
			l.unreadNow("a second document with that text")
			ids[0] = l.write("denied-0", "scan", textOf("scan", 3))
			l.unreadNow("another text for a document")
			l.gone(ids[1], false)
			l.gone(ids[7], true)
			l.unreadNow("two documents are gone")
			for n := range 4 {
				l.gone(l.put("backup", n), false)
			}
			l.unreadNow("a text is gone")
			l.put("backup", 9)
			l.unreadNow("a text is back")
		})
	}
}

// watched is a graph that notes which documents a job asks it to link, and has news of its own.
type watched struct {
	anyGraph
	asked *[]string
	news  *[]string
	at    *int
}

// Connect notes the documents.
func (g watched) Connect(_ context.Context, _ Node, docs []string, _ func([]string) (map[string]Place, error)) error {
	*g.asked = append(*g.asked, docs...)
	return nil
}

// Touched tells the news once.
func (g watched) Touched(context.Context, string, int) ([]string, string, bool, error) {
	some := *g.news
	*g.news = nil
	*g.at++
	return some, fmt.Sprint(*g.at), false, nil
}

// TestAPinLooksOnlyAtNews follows a pinned pattern. A job links the documents that are new or that the graph has news
// of, and all of them only after somebody changed the pin.
func TestAPinLooksOnlyAtNews(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	var asked, news []string
	at := 0
	l.s.Graph = watched{anyGraph{map[string]int{}}, &asked, &news, &at}
	var ids []string
	for n := range 5 {
		ids = append(ids, l.put("denied", n))
	}
	id, _ := onlyPattern(l)
	pin, err := l.s.Pin(l.Context(), l.in, &pb.PinClusterRequest{Id: id, View: &pb.View{MinSize: 1}}, argus)
	if err != nil {
		t.Fatal(err)
	}
	links := func(what string, want ...string) {
		t.Helper()
		asked = nil
		followed(l)
		slices.Sort(asked)
		slices.Sort(want)
		if got := slices.Compact(asked); !slices.Equal(got, want) {
			t.Errorf("after %s the documents %v were linked, not %v", what, got, want)
		}
	}
	links("the pin was made", ids...)
	links("nothing")
	time.Sleep(5 * time.Millisecond)
	more := l.put("denied", 9)
	links("a new document", more)
	l.put("backup", 1)
	links("a document of another pattern")
	news = ids[1:2]
	links("somebody took back a link", ids[1])
	if _, err := l.s.Change(l.Context(), l.in, &pb.ChangePinRequest{PinId: pin.Id, LeaveOutIds: ids[:1]},
		argus); err != nil {
		t.Fatal(err)
	}
	links("a document was taken out", append([]string{more}, ids[1:]...)...)
}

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

// TestPatterns groups texts by wording, measures the groups and names them.
func TestPatterns(t *testing.T) {
	texts := groupingLines()
	f := grown(standard(t), texts)
	gs := f.Cut(0.4)
	if len(gs) != 4 || gs[0].Texts != 8 || gs[1].Texts != 6 || gs[3].Texts != 1 {
		t.Fatalf("groups %+v", gs)
	}
	g := gs[0]
	if g.Spread > 0.1 || g.Gap < 0.9 || g.Separation < 0.9 {
		t.Errorf("measures %+v", g.Measures)
	}
	if gs[3].Separation != 0 {
		t.Errorf("a text on its own stands apart by %v", gs[3].Separation)
	}
	name := f.Tell(texts[slices.Index(f.Of, g.Medoid)], f.Fixed(g), f.Frequencies()).Name
	if name != "Access denied for user […] from […] because the session expired" {
		t.Errorf("name %q", name)
	}
	if n := len(f.Cut(1)); n > 4 {
		t.Errorf("%d groups at the largest distance", n)
	}
	if !reflect.DeepEqual(gs, grown(standard(t), texts).Cut(0.4)) {
		t.Error("the same texts give other groups")
	}
	if none := grown(standard(t), nil).Cut(0.4); len(none) != 0 {
		t.Errorf("groups of nothing: %v", none)
	}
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

// circle are points around some directions of a plane, n for each, that hardly differ.
func circle(n int, angles ...float64) Points {
	p := Points{Dims: 2}
	for i := range n {
		for _, a := range angles {
			x := a + 0.02*float64(i%5)
			p.Vectors = append(p.Vectors, Dense([]float32{float32(math.Cos(x)), float32(math.Sin(x))}))
			p.Texts = append(p.Texts, 1+i%3)
		}
	}
	return p
}

// TestTopics finds the right number of topics and measures them.
func TestTopics(t *testing.T) {
	by, err := Topics.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := circle(30, 0, 1.5, 3)
	if n := Suggest(p, by); n != 3 {
		t.Errorf("suggested %d topics, want 3", n)
	}
	cs := by.Centres(p, 3)
	of := make([]int, len(p.Vectors))
	for i, v := range p.Vectors {
		of[i], _ = Closest(v, cs)
	}
	ts := Describe(p, of, len(cs))
	if len(ts) != 3 {
		t.Fatalf("%d topics", len(ts))
	}
	for _, x := range ts {
		if len(x.Points) != 30 || x.Spread > 0.01 || x.Separation < 0.95 || x.Gap < 0.8 || x.Nearest < 0 {
			t.Errorf("topic %+v", x.Measures)
		}
	}
	if !reflect.DeepEqual(cs, by.Centres(p, 3)) {
		t.Error("the same points give other centres")
	}
}

// TestMerged makes a topic of small groups that lie side by side, and leaves the one that is far away alone.
func TestMerged(t *testing.T) {
	p := circle(10, 0, 0.2, 0.4, 3)
	at := func(angle float64) []float32 { return []float32{float32(math.Cos(angle)), float32(math.Sin(angle))} }
	got := merged(p, [][]float32{at(3), at(0), at(0.2), at(0.4), at(1.7)}, 2)
	if len(got) != 2 {
		t.Fatalf("%d topics", len(got))
	}
	of := p.Assign(got)
	for i, g := range of {
		if want := of[0]; (g == want) != (i%4 < 3) {
			t.Errorf("point %d is in topic %d", i, g)
		}
	}
}

// TestFewPoints asks for more topics than there are points.
func TestFewPoints(t *testing.T) {
	by, err := Topics.Build(struct{}{}, algo.Spec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(by.Centres(circle(1, 0, 1), 9)); n != 2 {
		t.Errorf("%d topics of two points", n)
	}
	if n := len(by.Centres(Points{}, 3)); n != 0 {
		t.Errorf("%d topics of nothing", n)
	}
	if n := Suggest(circle(1, 0), by); n != 1 {
		t.Errorf("suggested %d topics for one point", n)
	}
}

// TestSeparation compares the quick silhouette with the one that compares every pair.
func TestSeparation(t *testing.T) {
	p := circle(12, 0, 0.6, 2)
	of := make([]int, len(p.Vectors))
	for i := range of {
		of[i] = i % 3
	}
	for i, got := range separations(p, of, 3, 1) {
		sum, n := make([]float64, 3), make([]float64, 3)
		for j, v := range p.Vectors {
			w := float64(p.Texts[j])
			sum[of[j]] += w * (1 - v.Dot(p.Vectors[i].Val))
			n[of[j]] += w
		}
		own, other := sum[of[i]]/(n[of[i]]-1), math.Inf(1)
		for g := range sum {
			if g != of[i] {
				other = min(other, sum[g]/n[g])
			}
		}
		if want := (other - own) / max(own, other); math.Abs(got-want) > 1e-3 {
			t.Fatalf("point %d: %v, want %v", i, got, want)
		}
	}
}

// readWords numbers the words of a text.
func readWords(w *Words, s string) []int32 {
	var out []int32
	for _, x := range strings.Fields(s) {
		out = append(out, w.add(x))
	}
	return out
}

// TestWordVectors puts texts on one subject closer than others, and names the subjects.
func TestWordVectors(t *testing.T) {
	w := newWords()
	var texts [][]int32
	for _, s := range []string{"the invoice and the payment", "the payment of an invoice", "the login and the password",
		"the password of a login"} {
		texts = append(texts, readWords(w, s))
	}
	one := []int{1, 1, 1, 1}
	vs, dims := WordVectors(texts, one, w)
	near, far := make([]float32, dims), make([]float32, dims)
	vs[1].addTo(near, 1)
	vs[2].addTo(far, 1)
	if vs[0].Dot(near) <= vs[0].Dot(far) {
		t.Errorf("%v is not above %v", vs[0].Dot(near), vs[0].Dot(far))
	}
	got := TellingWords(texts, one, []int{0, 0, 1, 1}, 2, 2, w)
	if !reflect.DeepEqual(got, [][]string{{"invoice", "payment"}, {"login", "password"}}) {
		t.Errorf("words %v", got)
	}
}

// TestParameters refuses values that cannot work.
func TestParameters(t *testing.T) {
	for _, bad := range []map[string]any{{"run": 0}, {"varied": 1}, {"compared": 100000}} {
		if _, err := Patterns.Build(struct{}{}, algo.Spec{Params: bad}, nil); err == nil {
			t.Errorf("%v is taken", bad)
		}
	}
	for _, bad := range []map[string]any{{"restarts": 0}, {"sample": 1}, {"small": 0}} {
		if _, err := Topics.Build(struct{}{}, algo.Spec{Params: bad}, nil); err == nil {
			t.Errorf("%v is taken", bad)
		}
	}
}

// TestSplit cuts texts that are in parts. One part has the groups of all, and with two parts no group crosses the
// border.
func TestSplit(t *testing.T) {
	texts := groupingLines()
	f := grown(standard(t), texts)
	shares := func(part func(text int) int) []Share {
		n := map[[2]int]int{}
		for i := range texts {
			if p := part(i); p >= 0 {
				n[[2]int{p, f.Of[i]}]++
			}
		}
		out := []Share{}
		for k, texts := range n {
			out = append(out, Share{k[0], k[1], texts})
		}
		return out
	}
	for _, distance := range []float64{0.1, 0.4, 0.9, 1} {
		if one := f.Split(shares(func(int) int { return 0 })); !reflect.DeepEqual(one.Cut(distance), f.Cut(distance)) {
			t.Errorf("one part has other groups at %v", distance)
		}
	}
	two := f.Split(shares(func(i int) int { return min(i%3, 2) - 1 }))
	if two.Texts != 10 {
		t.Errorf("%d texts are in parts", two.Texts)
	}
	for _, g := range two.Cut(0.4) {
		if g.Texts > 3 || g.Nearest >= 0 && g.Gap == 0 {
			t.Errorf("a group crosses the border: %+v", g)
		}
	}
}

// Tests of the places on the plane.

// TestStress draws a rectangle from the distances between its corners.
func TestStress(t *testing.T) {
	corners := []At{{0, 0}, {0.6, 0}, {0.6, 0.3}, {0, 0.3}, {0.3, 0.15}}
	apart := make([][]float64, len(corners))
	for i, a := range corners {
		for _, b := range corners {
			apart[i] = append(apart[i], math.Hypot(a.X-b.X, a.Y-b.Y))
		}
	}
	at := Stress{Rounds: 60}.Place(apart)
	for i := range at {
		for j := range at {
			if got := math.Hypot(at[i].X-at[j].X, at[i].Y-at[j].Y); math.Abs(got-apart[i][j]) > 1e-3 {
				t.Errorf("%d and %d are %.3f apart, not %.3f", i, j, got, apart[i][j])
			}
		}
	}
	for _, few := range [][][]float64{{}, {{0}}, {{0, 0}, {0, 0}}} {
		for _, p := range (Stress{Rounds: 3}).Place(few) {
			if math.IsNaN(p.X) || p.X != 0 || p.Y != 0 {
				t.Errorf("%v is placed at %v", few, p)
			}
		}
	}
}
