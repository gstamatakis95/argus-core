// Labels: groups that documents are in already, such as the values of a field or the subjects of a taxonomy. A corpus
// reads the label of each document once and hears of changes from the source after that. That takes a while for a
// million documents the first time, so a look reads for a moment and says how far it is.

package clusters

import (
	"context"
	"fmt"
	"math"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Labels is a source of such groups. It works on the scope of the context.
type Labels interface {
	// By names the source.
	By() pb.By
	// Choices are what the documents can be grouped by, the best first: the fields, or the taxonomies.
	Choices(ctx context.Context) ([]*pb.Choice, error)
	// Tree reads the groups of a choice. It is a refusal when there is no such choice.
	Tree(ctx context.Context, of string) (*Tree, error)
	// Changed reads documents whose label may have changed after a cursor, empty for the beginning, and returns the
	// cursor to go on from. It is at the end when more is false. A document that comes again has its new label.
	Changed(ctx context.Context, of, after string, limit int) (some []Labelled, next string, more bool, err error)
}

// Tree is the groups of a choice. Without groups every label is a group with itself as its name.
type Tree struct {
	Name    string
	Version string // another one when the groups change
	Groups  []Label
}

// Label is a group that documents can be in.
type Label struct {
	ID, Parent string // Parent is empty at the top
	Name       string
	About      string
}

// Labelled is a document with its label, empty when it has none. A document counts once, so it has one label.
type Labelled struct {
	Doc, Label string
}

const (
	// deepest is how many levels of a tree are looked at. It also ends a circle of parents.
	deepest = 20
	// mostLabelled is how many choices of a corpus are kept, with a label for every document.
	mostLabelled = 6
)

// labelled is what a corpus knows of one choice.
type labelled struct {
	from   Labels
	of     string
	cursor string
	done   bool             // everything there was has been read
	change int              // goes up whenever a label changes
	names  []string         // the labels
	number map[string]int32 // of a label
	in     map[string]int32 // the label of each document
	tree   *Tree
	above  map[string]Label
	used   time.Time
}

// labelsBy is the source of labels of a kind, nil when there is none.
func (s *Service) labelsBy(by pb.By) Labels {
	for _, l := range s.Labels {
		if l.By() == by {
			return l
		}
	}
	return nil
}

// labelsKey is what a corpus keeps a choice under.
func labelsKey(by pb.By, of string) string { return fmt.Sprintf("%d %s", by, of) }

// labels brings what the corpus knows of a choice up to date, as far as a moment allows.
func (x *sight) labels(ctx context.Context, by pb.By, of string) (*labelled, error) {
	key := labelsKey(by, of)
	l := x.c.labels[key]
	if l != nil && x.read[key] {
		return l, nil
	}
	if l == nil {
		from := x.s.labelsBy(by)
		if from == nil {
			return nil, fault.Invalid("documents cannot be grouped by that here")
		}
		l = &labelled{from: from, of: of, number: map[string]int32{}, in: map[string]int32{}}
	}
	var err error
	if l.tree, err = l.from.Tree(ctx, of); err != nil {
		return nil, err
	}
	l.above = make(map[string]Label, len(l.tree.Groups))
	for _, g := range l.tree.Groups {
		l.above[g.ID] = g
	}
	if err := l.read(ctx, time.Now().Add(glance)); err != nil {
		return nil, err
	}
	l.used = time.Now()
	x.c.keepLabels(key, l, mostHeld)
	x.read[key] = true
	return l, nil
}

// keepLabels keeps a choice, and forgets those that nobody looked at for the longest time while there are too many or
// with them the corpus takes more room than most.
func (c *corpus) keepLabels(key string, l *labelled, most int) {
	c.labels[key] = l
	for len(c.labels) > mostLabelled || len(c.labels) > 1 && c.size() > most {
		oldest := key
		for k, o := range c.labels {
			if o.used.Before(c.labels[oldest].used) {
				oldest = k
			}
		}
		delete(c.labels, oldest)
	}
}

// size is how much room a corpus takes, in documents. The label of a document takes about half of what it does.
func (c *corpus) size() int {
	n := len(c.docs)
	for _, l := range c.labels {
		n += len(l.in) / 2
	}
	return n
}

// read goes on reading labels until all are read or the time is over.
func (l *labelled) read(ctx context.Context, until time.Time) (err error) {
	ctx, done := telemetry.Work(ctx, "clusters", "labels")
	defer func() { done(err) }()
	for l.done = false; !l.done; {
		some, next, more, err := l.from.Changed(ctx, l.of, l.cursor, stepSize)
		if err != nil {
			return err
		}
		for _, d := range some {
			l.put(d)
		}
		l.cursor, l.done = next, !more
		if time.Now().After(until) {
			return nil
		}
	}
	return nil
}

// put notes the label of a document.
func (l *labelled) put(d Labelled) {
	n, ok := l.number[d.Label]
	if !ok {
		n = int32(min(len(l.names), math.MaxInt32)) //nolint:gosec // it is cut to fit
		l.number[d.Label], l.names = n, append(l.names, d.Label)
	}
	if was, known := l.in[d.Doc]; !known || was != n {
		l.in[d.Doc] = n
		l.change++
	}
}

// labelOf is the number of a document's label, -1 for a document without one. ok is false while that is not known.
func (l *labelled) labelOf(doc string) (int32, bool) {
	if n, ok := l.in[doc]; ok {
		return n, true
	}
	return -1, l.done
}

// path is a label with those above it, the top one first. A label that the tree does not have is none, and has no
// path. Without a tree it is the label itself.
func (l *labelled) path(label string) []string {
	if label == "" {
		return nil
	}
	if len(l.tree.Groups) == 0 && l.tree.Version == "" {
		return []string{label}
	}
	var out []string
	for g, ok := l.above[label]; ok && len(out) < deepest; g, ok = l.above[g.Parent] {
		out = append([]string{g.ID}, out...)
	}
	return out
}

// group is a label as a group, by its id.
func (l *labelled) group(label string) Label {
	if g, ok := l.above[label]; ok {
		return g
	}
	return Label{ID: label, Name: label}
}

// levels is how deep the tree is below a label, or in all when that is empty.
func (l *labelled) levels(below string) int {
	most, from := 0, len(l.path(below))
	for _, g := range l.tree.Groups {
		p := l.path(g.ID)
		if from == 0 || len(p) > from && p[from-1] == below {
			most = max(most, len(p)-from)
		}
	}
	return most
}

// version says what groups made of these labels hang on.
func (l *labelled) version() string {
	return fmt.Sprintf("%s %s %d %t", l.of, l.tree.Version, l.change, l.done)
}
