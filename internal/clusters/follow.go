// Keeping clusters current. A change of the documents or of the graph files one job per scope and window. The job takes
// in the documents (take.go), adds those that fit to the pinned clusters, and brings the graph in line: every document
// of a pinned cluster is its evidence, and the entities in it are linked. What is there already costs one read, so a
// job that finds nothing to do is cheap.

package clusters

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// FollowKind is the kind of the jobs that keep pinned clusters current.
	FollowKind = "clusters.follow"

	// window is how long changes are collected before a job looks at them together.
	window = 30 * time.Second
	// lock keeps two jobs of a scope from changing the same pins at once.
	lock = "clusters.pins"
)

// errUnpinned ends the work on a pin that somebody took away meanwhile.
var errUnpinned = errors.New("the cluster is no longer pinned")

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and one small read in a scope whose clusters nobody ever looked at.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	x, err := stateOf(c, st)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, pins, nil); err != nil || x == nil && n == 0 {
		return err
	}
	if err := s.file(ctx, sc, FollowKind, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.filed == nil {
		s.filed = map[scope.Scope]int64{}
	}
	s.filed[sc] = max(s.filed[sc], end)
	s.mu.Unlock()
	return nil
}

// follow files a job that runs now, after somebody pinned a cluster.
func (s *Service) follow(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, FollowKind, "now "+strconv.FormatInt(time.Now().UnixNano(), 10), time.Time{})
}

// Follow is the handler of clusters.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	if left, err := s.catchUp(ctx, j.Scope, st); err != nil || left {
		return nil, err
	}
	rows, err := st.Rows(ctx, pins, store.Query{Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	w := &following{s: s, st: st}
	var failures []error
	for _, r := range rows {
		if err := w.settled(ctx, r); err != nil {
			failures = append(failures, fmt.Errorf("pinned cluster %s: %w", store.Str(r, "id"), err))
		}
	}
	return nil, errors.Join(append(failures, w.join(ctx))...)
}

// following is one run over the pins of a scope.
type following struct {
	s     *Service
	st    *store.Store
	pins  []pinned
	told  map[seen]*news // by how far pins were current
	moved bool           // a pin has other documents than before, or may have
}

// pinned is a pin that is current.
type pinned struct {
	Node
	pin string
}

// settled brings one pin up to date. Connecting many documents takes long, and somebody may unpin the cluster while it
// goes on. What was written after that is taken back.
func (w *following) settled(ctx context.Context, r store.Row) error {
	err := w.one(ctx, r)
	now, gone := w.st.Get(ctx, pins, store.Str(r, "id"))
	if gone != nil || now != nil {
		return errors.Join(err, gone)
	}
	w.pins = slices.DeleteFunc(w.pins, func(p pinned) bool { return p.pin == store.Str(r, "id") })
	_, undone := w.s.Graph.Withdraw(context.WithoutCancel(ctx), store.Str(r, "entity_id"), argus)
	if errors.Is(err, errUnpinned) {
		err = nil
	}
	return errors.Join(err, undone)
}

// one brings one pin up to date. A pin whose entity people rejected is dropped.
func (w *following) one(ctx context.Context, r store.Row) error {
	entity, _, err := w.s.Graph.Known(ctx, store.Str(r, "entity_id"))
	if err != nil {
		return err
	}
	if entity == "" {
		return w.s.drop(ctx, w.st, r)
	}
	n, err := w.news(ctx, r)
	if err != nil {
		return err
	}
	moved, waits := false, false
	err = w.s.withCorpus(ctx, w.st, func(c *corpus) (err error) {
		moved, waits, err = w.fit(ctx, c, r, n)
		return err
	})
	if err != nil {
		return err
	}
	moved = moved || n.all
	p := pinned{Node: nodeOf(r), pin: store.Str(r, "id")}
	p.Entity = entity
	w.pins, w.moved = append(w.pins, p), w.moved || moved
	if err := w.fields(ctx, r, moved); err != nil {
		return err
	}
	if err := w.connect(ctx, p, n); err != nil || waits {
		return err
	}
	return w.noted(ctx, r, n.now)
}

// fields says which documents are of the kind of records that a pin was read as, when that may be others now.
func (w *following) fields(ctx context.Context, r store.Row, moved bool) error {
	kind := store.Str(r, "record_kind")
	if kind == "" || !moved {
		return nil
	}
	docs, err := w.s.membersOf(ctx, w.st, r)
	if err != nil {
		return err
	}
	return w.s.Fields.Keep(ctx, w.st.Scope(), kind, docs)
}

// connect brings the graph in line with the documents of a pin that are to be looked at.
func (w *following) connect(ctx context.Context, p pinned, n *news) error {
	rows, err := w.rowsOf(ctx, p.pin, n)
	if err != nil {
		return err
	}
	var fixed map[int32]bool
	return w.s.Graph.Connect(ctx, p.Node, keptIn(rows), func(docs []string) (out map[string]Place, err error) {
		if p.Kind == pb.Kind_KIND_PATTERN && fixed == nil {
			if fixed, err = w.wording(ctx, p); err != nil {
				return nil, err
			}
		}
		err = w.s.withCorpus(ctx, w.st, func(c *corpus) error {
			out, err = c.places(ctx, w.s, docs, fixed)
			return err
		})
		return out, err
	})
}

// wording is what the documents of a pinned pattern have in common.
func (w *following) wording(ctx context.Context, p pinned) (out map[int32]bool, err error) {
	docs, err := w.docsOf(ctx, p)
	if err != nil {
		return nil, err
	}
	return out, w.s.withCorpus(ctx, w.st, func(c *corpus) error {
		out = c.wordingOf(c.present(docs))
		return nil
	})
}

// docsOf are the documents of a pin.
func (w *following) docsOf(ctx context.Context, p pinned) ([]string, error) {
	return w.s.membersOf(ctx, w.st, store.Row{"id": p.pin})
}

// present are the places of the documents that are in the corpus.
func (c *corpus) present(ids []string) []int {
	var out []int
	for _, id := range ids {
		if at, ok := c.doc(id); ok {
			out = append(out, at)
		}
	}
	return out
}

// fit adds the documents that came after the pin and are close enough to its centre. moved tells that the pin has other
// documents now, and waits that the new ones could not be compared yet.
func (w *following) fit(ctx context.Context, c *corpus, r store.Row, n *news) (moved, waits bool, err error) {
	id := store.Str(r, "id")
	ms, err := w.rowsOf(ctx, id, n)
	if err != nil {
		return false, false, err
	}
	in, moved, err := w.stay(ctx, c, id, ms)
	if err != nil {
		return false, false, err
	}
	fresh := c.since(r, in, n)
	if len(fresh) == 0 {
		return moved, false, nil
	}
	far, err := w.distances(ctx, c, r)
	if err != nil || far == nil {
		return moved, true, err
	}
	var add []string
	for _, d := range fresh {
		if far(d) <= store.Float(r, "reach")+1e-6 {
			add = append(add, c.docs[d].id)
		}
	}
	err = w.st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if now, err := w.st.Get(ctx, pins, id); err != nil || now == nil {
			return cmp.Or(err, errUnpinned)
		}
		return addMembers(ctx, w.st, id, add, false)
	})
	if err != nil {
		return false, false, err
	}
	counted(stepFollow, len(add))
	return moved || len(add) > 0, false, nil
}

// stay lets go of the members of a pin whose documents are gone or have a newer text. in has the documents of those
// rows that are of the pin, and moved tells whether some may have left.
func (w *following) stay(ctx context.Context, c *corpus, pin string, ms []store.Row) (in map[string]bool, moved bool,
	err error) {
	in = map[string]bool{}
	var away, without []string
	for _, m := range ms {
		id := store.Str(m, "doc_id")
		in[id] = true
		if _, ok := c.at[id]; ok {
			continue
		}
		away = append(away, id)
		if store.Bool(m, "left_out") {
			without = append(without, id)
		}
	}
	if err := w.replaced(ctx, pin, without, in); err != nil {
		return nil, false, err
	}
	return in, len(away) > 0, w.leave(ctx, pin, away)
}

// since are the documents among the news that came after a pin, without those in it. They are told by the write that
// brought them here, because the document store may have had them for longer. When everything was started over since,
// they are told by the date.
func (c *corpus) since(pin store.Row, in map[string]bool, n *news) []int {
	var out []int
	at, step := bitemporal.Moment(store.Str(pin, "created_at")).UnixMicro(), store.Int(pin, "step")
	known := store.Str(pin, "epoch") == c.epoch
	for i, d := range c.docs {
		if d.id != "" && !in[d.id] && n.about(d.id) && (known && d.step > step || !known && d.taken > at) {
			out = append(out, i)
		}
	}
	return out
}

// replaced keeps the newer revisions of documents that somebody took out of a pin out of it too. in has the documents
// of the pin, and gets those.
func (w *following) replaced(ctx context.Context, pin string, without []string, in map[string]bool) error {
	for some := range slices.Chunk(without, pageSize) {
		ds, err := w.s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if !d.Superseded {
				continue
			}
			now, err := w.s.Docs.List(ctx, documents.Query{SourceRef: d.SourceRef, Current: true, Limit: 1})
			if err != nil {
				return err
			}
			if len(now) == 0 || in[now[0].ID] {
				continue
			}
			in[now[0].ID] = true
			if err := addMembers(ctx, w.st, pin, []string{now[0].ID}, false); err != nil {
				return err
			}
			if err := leaveOut(ctx, w.st, pin, []string{now[0].ID}, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// leave takes documents out of a pin that a newer revision replaced, or that not everybody may read any more. They
// are some of those that are not grouped. The others have yet to be taken in, and stay.
func (w *following) leave(ctx context.Context, pin string, away []string) error {
	for some := range slices.Chunk(away, pageSize) {
		ds, err := w.s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		old := slices.DeleteFunc(slices.Clone(some), func(id string) bool {
			d, ok := ds[id]
			return ok && !d.Superseded
		})
		gone := expr.And(expr.Eq("pin_id", pin), expr.In("doc_id", old...))
		if _, err := w.st.Delete(ctx, members, gone); err != nil {
			return err
		}
	}
	return nil
}

// distances measures how far documents are from the centre of a pin, by the documents it was pinned with. It is nil
// while that cannot be told, because the model has yet to read the new ones. When none of those it was pinned with is
// there any more, everything is far.
func (w *following) distances(ctx context.Context, c *corpus, r store.Row) (func(doc int) float64, error) {
	where := expr.And(belong(store.Str(r, "id")), expr.Eq("first", true))
	rows, err := w.st.Rows(ctx, members, store.Query{Where: where,
		Cols: []string{"doc_id"}, Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	first := c.present(keptIn(rows))
	if len(first) == 0 {
		return func(int) float64 { return math.Inf(1) }, nil
	}
	if kindIn(r) == pb.Kind_KIND_PATTERN {
		centre, ok := c.at[store.Str(r, "central")]
		if !ok {
			centre = first[0]
		}
		return func(doc int) float64 { return c.forest.Between(c.leaf(centre), c.leaf(doc)) }, nil
	}
	by := pb.By_BY_WORDS
	if store.Str(r, "found_by") == "meaning" {
		by = pb.By_BY_MEANING
		_, model, err := w.s.model(ctx)
		if err != nil || model == "" {
			return nil, err
		}
		reading, err := w.s.ready(ctx, w.st, c, model)
		if err != nil || !enough(reading) {
			return nil, err
		}
	}
	p := c.points(by)
	centre := c.centre(p, first)
	if centre == nil {
		return nil, nil
	}
	return func(doc int) float64 { return 1 - p.Vectors[c.pointOf[c.leaf(doc)]].Dot(centre) }, nil
}

// join says of every pinned pattern in which pinned topic most of its documents are. That can be another one only after
// a pin got or lost documents.
func (w *following) join(ctx context.Context) error {
	if !w.moved {
		return nil
	}
	docs := map[string][]string{}
	for _, p := range w.pins {
		ids, err := w.docsOf(ctx, p)
		if err != nil {
			return err
		}
		docs[p.pin] = ids
	}
	for _, t := range w.pins {
		if t.Kind != pb.Kind_KIND_TOPIC {
			continue
		}
		in := map[string]bool{}
		for _, d := range docs[t.pin] {
			in[d] = true
		}
		for _, p := range w.pins {
			if p.Kind != pb.Kind_KIND_PATTERN {
				continue
			}
			if err := w.part(ctx, p, t, docs[p.pin], in); err != nil {
				return err
			}
		}
	}
	return nil
}

// part says that a pattern is part of a topic when most of its documents are in it.
func (w *following) part(ctx context.Context, p, t pinned, docs []string, in map[string]bool) error {
	n, both := 0, ""
	for _, d := range docs {
		if in[d] {
			n++
			both = d
		}
	}
	if 2*n <= len(docs) {
		return nil
	}
	at, err := w.place(ctx, both)
	if err != nil {
		return err
	}
	return w.s.Graph.Join(ctx, p.Node, t.Node, at)
}

// place is the beginning of a document.
func (w *following) place(ctx context.Context, doc string) (Place, error) {
	body, err := w.s.bodies(ctx, []string{doc})
	if err != nil {
		return Place{}, err
	}
	return opening(doc, body[doc].Body), nil
}

// Gone settles the deletion of documents: what the model made of them goes, and they leave the pinned clusters. A
// cluster that has none left is taken out of the graph.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	if _, err := st.Delete(ctx, vectors, expr.In("id", docs...)); err != nil {
		return err
	}
	if err := errors.Join(unname(ctx, st, docs), s.goneFrom(ctx, st, docs)); err != nil {
		return err
	}
	lost, err := st.Distinct(ctx, members, expr.In("doc_id", docs...), "pin_id")
	if err != nil {
		return err
	}
	if _, err := st.Delete(ctx, members, expr.In("doc_id", docs...)); err != nil {
		return err
	}
	for id := range lost {
		pin, _ := id.(string)
		n, err := st.Count(ctx, members, belong(pin))
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := s.Unpin(ctx, sc, pin, argus); err != nil && !errors.Is(err, fault.ErrNotFound) {
			return err
		}
	}
	return nil
}
