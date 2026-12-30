// Tests of the groups that documents are in already: the values of a field, the subjects of a tree, looking inside one
// of them, and what becomes of the groups when labels change.

package clusters

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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
