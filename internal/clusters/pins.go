// Pinning: a cluster that is worth keeping becomes an entity of the graph. The pin remembers which documents were in it
// and how far from its centre they were, which is what decides whether a new document belongs to it.

package clusters

import (
	"context"
	"errors"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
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
		return nil, fault.Invalid("a name has at most %d characters", mostName)
	}
	v, err := pinnable(m)
	if err != nil {
		return nil, err
	}
	var row store.Row
	var docs []string
	err = s.see(ctx, sc, v, func(ctx context.Context, x *sight) error {
		kind, all, err := x.together(m.Id, m.WithIds)
		if err != nil {
			return err
		}
		i := all[0]
		if err := x.pinsAs(kind, all); err != nil {
			return err
		}
		if name, err = x.pinName(ctx, name, kind, i); err != nil {
			return err
		}
		centrals, reach := x.reach(kind, all)
		row = store.Row{"kind": kindWord(kind), "name": name, "central": centrals[0], "reach": reach,
			"also":     strings.Join(centrals[1:], " "),
			"found_by": foundBy(x.g.by), "link_class": m.LinkClassId, "author_kind": store.AuthorKind(by),
			"author": by.GetId(),
			"epoch":  x.c.epoch, "step": x.c.step}
		docs = x.ids(x.within(kind, all...))
		return nil
	})
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if err := allIn(m.WithoutIds, docs); err != nil {
		return nil, err
	}
	id, err := s.keep(ctx, st, row, docs, m.WithoutIds, by)
	if err != nil {
		return nil, err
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

// pinsAs refuses clusters that cannot be pinned now: a topic that will still change, and one that is pinned already.
func (x *sight) pinsAs(kind pb.Kind, all []int) error {
	if !enough(x.reading) && kind == pb.Kind_KIND_TOPIC {
		return fault.Invalid("the documents are still being read for their meaning, so the topics will " +
			"change. Pin the topic when that is done, or group by words")
	}
	if slices.ContainsFunc(all, func(i int) bool { return x.pinOf(kind, i) != "" }) {
		return fault.Invalid("this cluster is pinned already")
	}
	return nil
}

// pinName is the name that somebody gives a cluster, or the one it has.
func (x *sight) pinName(ctx context.Context, name string, kind pb.Kind, i int) (string, error) {
	if name != "" {
		return name, nil
	}
	return x.nameOf(ctx, kind, i)
}

// pinnable is the view that a cluster is pinned with. A pattern is pinned with all documents of its wording, whichever
// groups they are in, because new ones are told by their wording alone. A topic made of a value or a subject has its
// own place already, and one inside a group could not tell which new documents are in the group.
func pinnable(m *pb.PinClusterRequest) (*pb.View, error) {
	given := m.View.GetBy() == pb.By_BY_FIELD || m.View.GetBy() == pb.By_BY_SUBJECT
	if !given && m.View.GetInside() == nil {
		return m.View, nil
	}
	if strings.HasPrefix(m.Id, topicID) {
		return nil, fault.Invalid("only topics that were found among all documents can be pinned. Pin a pattern " +
			"of it, or show the subjects of the taxonomy in the graph")
	}
	return &pb.View{Distance: m.View.Distance, MinSize: m.View.MinSize}, nil
}

// keep adds the entity of a pin, the pin and its documents, and returns the id. One pin is added at a time.
func (s *Service) keep(ctx context.Context, st *store.Store, row store.Row, docs, without []string,
	by *commonv1.Author) (id string, err error) {
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		id, err = s.added(ctx, st, row, docs, without, by)
		return err
	})
	return id, err
}

// added is keep for whoever has the lock. Somebody else may have pinned the same cluster since it was looked at.
func (s *Service) added(ctx context.Context, st *store.Store, row store.Row, docs, without []string,
	by *commonv1.Author) (string, error) {
	n, err := st.Count(ctx, pins, expr.And(expr.Eq("kind", row["kind"]), expr.Eq("central", row["central"]),
		expr.Eq("reach", row["reach"])))
	if err != nil {
		return "", err
	}
	if n > 0 {
		return "", fault.Invalid("this cluster is pinned already")
	}
	node := nodeOf(row)
	node.Author = by
	entity, err := s.Graph.Add(ctx, node)
	if err != nil {
		return "", err
	}
	row["entity_id"], row["seen"] = entity, ""
	id, err := st.Insert(ctx, pins, row)
	if err == nil {
		err = addMembers(ctx, st, id, docs, true)
	}
	if err == nil {
		err = leaveOut(ctx, st, id, without, true)
	}
	if err != nil {
		_, undone := s.Graph.Withdraw(context.WithoutCancel(ctx), entity, by)
		return "", errors.Join(err, undone)
	}
	return id, nil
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
		LinkClass: store.Str(r, "link_class"), Author: store.AuthorOf(r)}
}

// belong are the documents of a pin without those that somebody took out.
func belong(pin string) expr.Expr {
	return expr.And(expr.Eq("pin_id", pin), expr.Eq("left_out", false))
}

// addMembers adds documents to a pin.
func addMembers(ctx context.Context, st *store.Store, pin string, docs []string, first bool) error {
	rows := make([]store.Row, len(docs))
	for i, d := range docs {
		rows[i] = store.Row{"id": pin + "/" + d, "pin_id": pin, "doc_id": d, "first": first,
			"left_out": false}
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
func (x *sight) reach(kind pb.Kind, all []int) ([]string, float64) {
	var centrals []string
	if kind == pb.Kind_KIND_PATTERN {
		first := x.g.patterns[all[0]]
		far := min(x.g.distance, first.Gap/2)
		for _, i := range all {
			p := x.g.patterns[i]
			centrals = append(centrals, x.c.central(p))
			for _, l := range p.Leaves {
				far = max(far, x.c.forest.Between(first.Medoid, l))
			}
		}
		return centrals, far
	}
	own, centre := grouping.Points{Dims: x.g.points.Dims}, x.g.topics[all[0]].Centre
	for _, i := range all {
		t := x.g.topics[i]
		centrals = append(centrals, x.c.central(x.c.base[t.Central]))
		for _, p := range t.Points {
			own.Vectors, own.Texts = append(own.Vectors, x.g.points.Vectors[p]), append(own.Texts, x.g.points.Texts[p])
		}
	}
	if len(all) > 1 {
		centre = grouping.Middle(own)
	}
	far := make([]float64, 0, len(own.Vectors))
	for _, v := range own.Vectors {
		far = append(far, 1-v.Dot(centre))
	}
	slices.Sort(far)
	return centrals, far[int(usual*float64(len(far)-1))]
}

// together finds a cluster and others of its kind that are to be kept as one with it.
func (x *sight) together(id string, with []string) (pb.Kind, []int, error) {
	kind, i, err := x.find(id)
	if err != nil {
		return kind, nil, err
	}
	all := []int{i}
	for _, id := range with {
		k, j, err := x.find(id)
		if err != nil {
			return kind, nil, err
		}
		if k != kind {
			return kind, nil, fault.Invalid("a pattern and a topic cannot be kept as one")
		}
		if !slices.Contains(all, j) {
			all = append(all, j)
		}
	}
	return kind, all, nil
}

// allIn refuses documents that are not among some others.
func allIn(ids, docs []string) error {
	if len(ids) == 0 {
		return nil
	}
	in := make(map[string]bool, len(docs))
	for _, d := range docs {
		in[d] = true
	}
	for _, id := range ids {
		if !in[id] {
			return fault.Invalid("the document %s is not in this cluster", id)
		}
	}
	return nil
}

// leaveOut marks documents of a pin as taken out, or takes the mark away.
func leaveOut(ctx context.Context, st *store.Store, pin string, docs []string, out bool) error {
	for some := range slices.Chunk(docs, pageSize) {
		if _, err := st.Update(ctx, members, expr.And(expr.Eq("pin_id", pin), expr.In("doc_id", some...)), "",
			store.Row{"left_out": out}); err != nil {
			return err
		}
	}
	return nil
}

// Change takes documents out of a pin, or puts them back.
func (s *Service) Change(ctx context.Context, sc scope.Scope, m *pb.ChangePinRequest, by *commonv1.Author) (*pb.Pin,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := pinNamed(ctx, st, m.PinId)
	if err != nil {
		return nil, err
	}
	have, err := st.Distinct(ctx, members, expr.Eq("pin_id", m.PinId), "doc_id")
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Concat(m.LeaveOutIds, m.PutBackIds) {
		if !have[id] {
			return nil, fault.Invalid("the document %s is not in this cluster", id)
		}
	}
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if err := leaveOut(ctx, st, m.PinId, m.LeaveOutIds, true); err != nil {
			return err
		}
		if err := leaveOut(ctx, st, m.PinId, m.PutBackIds, false); err != nil {
			return err
		}
		if err := disturb(ctx, st, m.PinId, store.Row{}); err != nil {
			return err
		}
		return s.Graph.Part(ctx, store.Str(r, "entity_id"), m.LeaveOutIds, by)
	})
	if err != nil {
		return nil, err
	}
	out, err := s.pinsOf(ctx, st, []store.Row{r})
	if err != nil {
		return nil, err
	}
	return out[0], s.follow(ctx, sc)
}

// pinNamed is the row of a pin.
func pinNamed(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, pins, id)
	if err == nil && r == nil {
		err = fault.NotFound("there is no pin %s", id)
	}
	return r, err
}

// Unpin takes a pinned cluster out of the graph. It tells whether its entity stays.
func (s *Service) Unpin(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) (bool, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return false, err
	}
	r, err := pinNamed(ctx, st, id)
	if err != nil {
		return false, err
	}
	kept := false
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if err := s.drop(ctx, st, r); err != nil {
			return err
		}
		kept, err = s.Graph.Withdraw(ctx, store.Str(r, "entity_id"), by)
		return err
	})
	return kept, err
}

// drop deletes a pin with its members, and what was read from them as fields.
func (s *Service) drop(ctx context.Context, st *store.Store, r store.Row) error {
	id := store.Str(r, "id")
	if kind := store.Str(r, "record_kind"); kind != "" {
		if err := s.Fields.Drop(ctx, st.Scope(), kind); err != nil {
			return err
		}
	}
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
		n, err := st.Count(ctx, members, belong(id))
		if err != nil {
			return nil, err
		}
		added, err := st.Count(ctx, members, expr.And(belong(id), expr.Eq("first", false)))
		if err != nil {
			return nil, err
		}
		away, err := st.Count(ctx, members, expr.And(expr.Eq("pin_id", id), expr.Eq("left_out", true)))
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
			LinkClassId: store.Str(r, "link_class"), Documents: basic.Int32(n), Added: basic.Int32(added),
			Author:   store.AuthorOf(r),
			PinnedAt: bitemporal.Stamp(store.Str(r, "created_at")), RecordKindId: store.Str(r, "record_kind"),
			LeftOut: basic.Int32(away)})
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
