// Pinning: a cluster that is worth keeping becomes an entity of the graph. The pin remembers which documents were in it
// and how far from its centre they were, which is what decides whether a new document belongs to it.

package clusters

import (
	"context"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	mostName = 200 // characters
	// usual is the share of a topic's documents that a new one must be as close as.
	usual = 0.9
)

// kindIn reads the kind of a pin.
func kindIn(r store.Row) pb.Kind {
	if store.Str(r, "kind") == "topic" {
		return pb.Kind_KIND_TOPIC
	}
	return pb.Kind_KIND_PATTERN
}

// kindWord is a kind as rows hold it.
func kindWord(k pb.Kind) string {
	if k == pb.Kind_KIND_TOPIC {
		return "topic"
	}
	return "pattern"
}

// Pin keeps a cluster in the graph. Its documents are linked by a job right after.
func (s *Service) Pin(ctx context.Context, sc scope.Scope, m *pb.PinClusterRequest, by *commonv1.Author) (*pb.Pin,
	error) {
	name := strings.Join(strings.Fields(m.Name), " ")
	if len([]rune(name)) > mostName {
		return nil, refuse(ErrInvalid, "a name has at most %d characters", mostName)
	}
	var row store.Row
	var docs []string
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		kind, i, err := x.find(m.Id)
		if err != nil {
			return err
		}
		if !enough(x.reading) && kind == pb.Kind_KIND_TOPIC {
			return refuse(ErrInvalid, "the documents are still being read for their meaning, so the topics will "+
				"change. Pin the topic when that is done, or group by words")
		}
		if x.pinOf(kind, i) != "" {
			return refuse(ErrInvalid, "this cluster is pinned already")
		}
		if name == "" {
			if name, err = x.nameOf(ctx, kind, i); err != nil {
				return err
			}
		}
		central, reach := x.reach(kind, i)
		row = store.Row{"kind": kindWord(kind), "name": name, "central": central, "reach": reach,
			"found_by": foundBy(x.g.by), "link_class": m.LinkClassId, "author_kind": kindOf(by), "author": by.GetId()}
		docs = x.ids(x.within(kind, i))
		return nil
	})
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.in(ctx, sc)
	if err != nil {
		return nil, err
	}
	return s.keep(ctx, st, row, docs, by)
}

// keep adds the entity of a pin, the pin and its documents.
func (s *Service) keep(ctx context.Context, st *store.Store, row store.Row, docs []string,
	by *commonv1.Author) (*pb.Pin, error) {
	n := nodeOf(row)
	n.Author = by
	entity, err := s.Graph.Add(ctx, n)
	if err != nil {
		return nil, err
	}
	row["entity_id"] = entity
	var id string
	err = st.InTx(ctx, func(ctx context.Context) error {
		if id, err = st.Insert(ctx, pins, row); err != nil {
			return err
		}
		return addMembers(ctx, st, id, docs, true)
	})
	if err != nil {
		_, undone := s.Graph.Withdraw(context.WithoutCancel(ctx), entity, by)
		return nil, firstOf(err, undone)
	}
	if err := s.follow(ctx, st.Scope()); err != nil {
		return nil, err
	}
	made, err := st.Get(ctx, pins, id)
	if err != nil {
		return nil, err
	}
	out, err := s.pinsOf(ctx, st, []store.Row{made})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// firstOf is the first error.
func firstOf(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// foundBy is what a cluster was found by, as rows hold it.
func foundBy(by pb.By) string {
	if by == pb.By_BY_MEANING {
		return "meaning"
	}
	return "words"
}

// nodeOf is a pin as the graph knows it.
func nodeOf(r store.Row) Node {
	return Node{Kind: kindIn(r), Entity: store.Str(r, "entity_id"), Name: store.Str(r, "name"),
		LinkClass: store.Str(r, "link_class"), Author: authorOf(r)}
}

// addMembers adds documents to a pin.
func addMembers(ctx context.Context, st *store.Store, pin string, docs []string, first bool) error {
	rows := make([]store.Row, len(docs))
	for i, d := range docs {
		rows[i] = store.Row{"id": pin + "/" + d, "pin_id": pin, "doc_id": d, "first": first}
	}
	for some := range slices.Chunk(rows, rowsAtOnce) {
		if err := st.InsertMany(ctx, members, some); err != nil {
			return err
		}
	}
	return nil
}

// reach is the central document of a cluster and how far from the centre a new document of it may be. A pattern takes
// what is as close as its own documents are, or closer than halfway to the next pattern. A topic takes what is as close
// as most of its documents.
func (x *sight) reach(kind pb.Kind, i int) (string, float64) {
	if kind == pb.Kind_KIND_PATTERN {
		p := x.g.patterns[i]
		far := min(x.g.distance, p.Gap/2)
		for _, l := range p.Leaves {
			far = max(far, x.c.forest.Between(p.Medoid, l))
		}
		return x.c.central(p), far
	}
	t := x.g.topics[i]
	far := make([]float64, 0, len(t.Points))
	for _, p := range t.Points {
		far = append(far, 1-x.g.points.Vectors[p].Dot(t.Centre))
	}
	slices.Sort(far)
	return x.c.central(x.c.base[t.Central]), far[int(usual*float64(len(far)-1))]
}

// Unpin takes a pinned cluster out of the graph. It tells whether its entity stays.
func (s *Service) Unpin(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) (bool, error) {
	ctx, st, err := s.in(ctx, sc)
	if err != nil {
		return false, err
	}
	r, err := st.Get(ctx, pins, id)
	if err != nil {
		return false, err
	}
	if r == nil {
		return false, refuse(errNotFound, "there is no pin %s", id)
	}
	kept := false
	return kept, st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if err := drop(ctx, st, id); err != nil {
			return err
		}
		kept, err = s.Graph.Withdraw(ctx, store.Str(r, "entity_id"), by)
		return err
	})
}

// drop deletes a pin with its members.
func drop(ctx context.Context, st *store.Store, id string) error {
	if _, err := st.Delete(ctx, members, expr.Eq("pin_id", id)); err != nil {
		return err
	}
	_, err := st.Delete(ctx, pins, expr.Eq("id", id))
	return err
}

// pinsOf writes pins as messages, with the number of their documents and the name that their entity has now.
func (s *Service) pinsOf(ctx context.Context, st *store.Store, rows []store.Row) ([]*pb.Pin, error) {
	out := make([]*pb.Pin, 0, len(rows))
	for _, r := range rows {
		id := store.Str(r, "id")
		n, err := st.Count(ctx, members, expr.Eq("pin_id", id))
		if err != nil {
			return nil, err
		}
		added, err := st.Count(ctx, members, expr.And(expr.Eq("pin_id", id), expr.Eq("first", false)))
		if err != nil {
			return nil, err
		}
		entity, name, err := s.Graph.Known(ctx, store.Str(r, "entity_id"))
		if err != nil {
			return nil, err
		}
		if entity == "" {
			entity, name = store.Str(r, "entity_id"), store.Str(r, "name")
		}
		out = append(out, &pb.Pin{Id: id, Kind: kindIn(r), Name: name, EntityId: entity,
			LinkClassId: store.Str(r, "link_class"), Documents: count(n), Added: count(added), Author: authorOf(r),
			PinnedAt: stamp(store.Str(r, "created_at"))})
	}
	return out, nil
}

// centre is the middle of the documents that a topic was pinned with, nil when none of them is there any more.
func (c *corpus) centre(p grouping.Points, docs []int) []float32 {
	own := grouping.Points{Dims: p.Dims}
	n := map[int]int{}
	for _, d := range docs {
		n[c.pointOf[c.leaf(d)]]++
	}
	for i := range p.Vectors {
		if n[i] > 0 && !p.Vectors[i].Empty() {
			own.Vectors, own.Texts = append(own.Vectors, p.Vectors[i]), append(own.Texts, n[i])
		}
	}
	if len(own.Vectors) == 0 {
		return nil
	}
	return grouping.Middle(own)
}
