// Keeping clusters current. A change of the documents or of the graph files one job per scope and window. The job takes
// in the documents (take.go), adds those that fit to the pinned clusters, and brings the graph in line: every document
// of a pinned cluster is its evidence, and the entities in it are linked. What is there already costs one read, so a
// job that finds nothing to do is cheap.

package clusters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// FollowKind is the kind of the jobs that keep pinned clusters current.
	FollowKind = "clusters.follow"

	// window is how long changes are collected before a job looks at them together.
	window = 30 * time.Second
	// lock keeps two jobs of a scope from changing the same pins at once.
	lock = "clusters.pins"
)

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
	c, st, err := s.in(ctx, sc)
	if err != nil {
		return err
	}
	x, err := stateOf(c, st)
	if err != nil || x == nil {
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
	ctx, st, err := s.in(ctx, j.Scope)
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
		if err := w.one(ctx, r); err != nil {
			failures = append(failures, fmt.Errorf("pinned cluster %s: %w", store.Str(r, "id"), err))
		}
	}
	return nil, errors.Join(append(failures, w.join(ctx))...)
}

// following is one run over the pins of a scope.
type following struct {
	s    *Service
	st   *store.Store
	pins []pinned
}

// pinned is a pin with its documents.
type pinned struct {
	Node
	docs []string
}

// one brings one pin up to date. A pin whose entity people rejected is dropped.
func (w *following) one(ctx context.Context, r store.Row) error {
	id := store.Str(r, "id")
	entity, _, err := w.s.Graph.Known(ctx, store.Str(r, "entity_id"))
	if err != nil {
		return err
	}
	if entity == "" {
		return w.s.drop(ctx, w.st, r)
	}
	if err := w.s.withCorpus(ctx, w.st, func(c *corpus) error { return w.fit(ctx, c, r) }); err != nil {
		return err
	}
	ms, err := w.st.Rows(ctx, members, store.Query{Where: belong(id),
		Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return err
	}
	p := pinned{Node: nodeOf(r)}
	p.Entity = entity
	for _, m := range ms {
		p.docs = append(p.docs, store.Str(m, "doc_id"))
	}
	w.pins = append(w.pins, p)
	if kind := store.Str(r, "record_kind"); kind != "" {
		if err := w.s.Fields.Keep(ctx, w.st.Scope(), kind, p.docs); err != nil {
			return err
		}
	}
	return w.s.Graph.Connect(ctx, p.Node, p.docs, func(docs []string) (out map[string]Place, err error) {
		err = w.s.withCorpus(ctx, w.st, func(c *corpus) error {
			var fixed map[int32]bool
			if p.Kind == pb.Kind_KIND_PATTERN {
				fixed = c.wordingOf(c.present(p.docs))
			}
			out, err = c.places(ctx, w.s, docs, fixed)
			return err
		})
		return out, err
	})
}

// present are the places of the documents that are in the corpus.
func (c *corpus) present(ids []string) []int {
	var out []int
	for _, id := range ids {
		if at, ok := c.at[id]; ok {
			out = append(out, at)
		}
	}
	return out
}

// fit adds the documents that came after the pin and are close enough to its centre.
func (w *following) fit(ctx context.Context, c *corpus, r store.Row) error {
	ms, err := w.st.Rows(ctx, members, store.Query{Where: expr.Eq("pin_id", store.Str(r, "id"))})
	if err != nil {
		return err
	}
	in := map[string]bool{}
	var first, away []string
	for _, m := range ms {
		in[store.Str(m, "doc_id")] = true
		if _, ok := c.at[store.Str(m, "doc_id")]; !ok {
			away = append(away, store.Str(m, "doc_id"))
		}
		if store.Bool(m, "first") && !store.Bool(m, "left_out") {
			first = append(first, store.Str(m, "doc_id"))
		}
	}
	if err := w.leave(ctx, store.Str(r, "id"), away); err != nil {
		return err
	}
	fresh := c.since(when(store.Str(r, "created_at")), in)
	if len(fresh) == 0 {
		return nil
	}
	far, err := w.distances(ctx, c, r, c.present(first))
	if err != nil || far == nil {
		return err
	}
	var add []string
	for _, d := range fresh {
		if far(d) <= store.Float(r, "reach")+1e-6 {
			add = append(add, c.docs[d].id)
		}
	}
	if err := addMembers(ctx, w.st, store.Str(r, "id"), add, false); err != nil {
		return err
	}
	counted(stepFollow, len(add))
	return nil
}

// since are the documents that came after a moment, without those that are in already.
func (c *corpus) since(t time.Time, in map[string]bool) []int {
	var out []int
	for i, d := range c.docs {
		if d.id != "" && !in[d.id] && d.taken > t.UnixMicro() {
			out = append(out, i)
		}
	}
	return out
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

// distances measures how far documents are from the centre of a pin, given the documents it was pinned with. It is nil
// while that cannot be told: none of those is there any more, or the model has yet to read the new ones.
func (w *following) distances(ctx context.Context, c *corpus, r store.Row, first []int) (func(doc int) float64, error) {
	if len(first) == 0 {
		return nil, nil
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
		reading, err := w.s.ready(ctx, w.st, c, view{by: by}, model)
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

// join says of every pinned pattern in which pinned topic most of its documents are.
func (w *following) join(ctx context.Context) error {
	for _, t := range w.pins {
		if t.Kind != pb.Kind_KIND_TOPIC {
			continue
		}
		in := map[string]bool{}
		for _, d := range t.docs {
			in[d] = true
		}
		for _, p := range w.pins {
			if p.Kind != pb.Kind_KIND_PATTERN {
				continue
			}
			both := ""
			n := 0
			for _, d := range p.docs {
				if in[d] {
					n++
					both = d
				}
			}
			if 2*n <= len(p.docs) {
				continue
			}
			at, err := w.place(ctx, both)
			if err != nil {
				return err
			}
			if err := w.s.Graph.Join(ctx, p.Node, t.Node, at); err != nil {
				return err
			}
		}
	}
	return nil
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
	ctx, st, err := s.in(ctx, sc)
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
		if _, err := s.Unpin(ctx, sc, pin, argus); err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	return nil
}
