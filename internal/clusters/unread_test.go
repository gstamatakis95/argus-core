// Tests of what the steps keep up to date: how many texts a labelling has yet to read, and what a job looks at for a
// pinned cluster.

package clusters

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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
