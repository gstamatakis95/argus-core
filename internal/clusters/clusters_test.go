// Tests of how the clusters follow a document store: changes, deletions, a store without a change feed, a new process
// and a scope that starts over all end with the groups that reading everything at once gives.

package clusters

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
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
	if err := x.Migrate(t.Context(), store.Migrations(), Migrations()); err != nil {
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
	ctx, st, err := l.s.in(l.Context(), l.in)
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
