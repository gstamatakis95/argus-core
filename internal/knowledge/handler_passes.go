// KnowledgeService calls for resolution, the knowledge passes and time: merge candidates and merges,
// contradictions, near-duplicate facts, summaries, snapshots, diffs, timelines and the stream of ABox changes.

package knowledge

import (
	"context"
	"strings"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// watchPoll is how often Watch looks for new changes.
var watchPoll = 500 * time.Millisecond

// MergeCandidates scores the pairs of entities that may be the same, best first. Resolution reads no model.
// models are accepted for the request's shape.
func (h *Handler) MergeCandidates(ctx context.Context, r *connect.Request[knowledgev1.MergeCandidatesRequest]) (
	*connect.Response[knowledgev1.MergeCandidatesResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	res, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	cands, err := res.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	limit := basic.LimitOr(int(r.Msg.GetLimit()), 50)
	out := &knowledgev1.MergeCandidatesResponse{}
	for _, c := range cands {
		if len(out.Candidates) >= limit {
			break
		}
		if res.Decision(c) == "skip" {
			continue
		}
		reasons := append([]string{}, c.NameReason)
		reasons = append(reasons, c.Vetoes...)
		out.Candidates = append(out.Candidates, &knowledgev1.MergeCandidate{A: c.A, B: c.B, Score: c.Score,
			Reasons: reasons})
	}
	return connect.NewResponse(out), nil
}

// Merge merges entities into a survivor on a person's word. merge_id lists the merges made, comma-separated.
func (h *Handler) Merge(ctx context.Context, r *connect.Request[knowledgev1.MergeRequest]) (
	*connect.Response[knowledgev1.MergeResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	res, err := k.MergeByPerson(ctx, r.Msg.GetSurvivor(), r.Msg.GetMerged(), who)
	if err != nil {
		return nil, err
	}
	if _, err := k.RevalidatePart(ctx, Part{Entities: []string{store.Str(res.Survivor, "id")}}); err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&knowledgev1.MergeResponse{MergeId: strings.Join(res.MergeIDs, ","),
		Survivor: c.entity(res.Survivor), FactsMoved: int32(res.FactsMoved)}), nil
}

// UndoMerge takes a merge back. The survivor returned is the entity that came back.
func (h *Handler) UndoMerge(ctx context.Context, r *connect.Request[knowledgev1.UndoMergeRequest]) (
	*connect.Response[knowledgev1.MergeResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	src, dst, err := k.UndoMerge(ctx, r.Msg.GetMergeId(), who)
	if err != nil {
		return nil, err
	}
	if _, err := k.RevalidatePart(ctx, Part{Entities: []string{src, dst}}); err != nil {
		return nil, err
	}
	m, err := k.get(ctx, EntityMerges, r.Msg.GetMergeId())
	if err != nil {
		return nil, err
	}
	e, err := k.get(ctx, Entities, src)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	mv := store.Map(m, "moved")
	return connect.NewResponse(&knowledgev1.MergeResponse{MergeId: r.Msg.GetMergeId(), Survivor: c.entity(e),
		FactsMoved: int32(len(store.List(mv, "subjects")) + len(store.List(mv, "objects")))}), nil
}

// Contradictions runs the contradiction pass (in its mode, with the request's models) and lists the
// contradictions: the retirements it applied, then the ones waiting for a person.
func (h *Handler) Contradictions(ctx context.Context, r *connect.Request[knowledgev1.ContradictionsRequest]) (
	*connect.Response[knowledgev1.ContradictionsResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if k.modesFor(ctx).Contradiction != "off" {
		if _, err := k.Contradictions(ctx, r.Msg.GetModels()); err != nil {
			return nil, err
		}
	}
	return rpc.Reply(k.listContradictions(ctx, r.Msg.GetPage()))
}

// contradiction is one contradiction to list.
type contradiction struct {
	id, a, b, kind, resolution string
}

// listContradictions lists the links and open items as one page.
func (k *Knowledge) listContradictions(ctx context.Context, p *commonv1.PageRequest) (
	*knowledgev1.ContradictionsResponse, error) {
	links, err := k.Links(ctx, "", "")
	if err != nil {
		return nil, err
	}
	var all []contradiction
	for _, l := range links {
		all = append(all, contradiction{id: store.Str(l, "id"), a: store.Str(l, "a_id"), b: store.Str(l, "b_id"),
			kind: store.Str(l, "reason"), resolution: store.Str(l, "status")})
	}
	items, err := k.review.Items(ctx, "contradiction")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		pair := store.Strings(it.Payload, "pair")
		if it.Status != "open" || len(pair) != 2 {
			continue
		}
		reason, _ := it.Payload["reason"].(string)
		all = append(all, contradiction{id: it.ID, a: pair[0], b: pair[1], kind: reason, resolution: "open"})
	}
	off, size := pageOf(p)
	lo, hi, page := window(len(all), off, size)
	out := &knowledgev1.ContradictionsResponse{Page: page}
	for _, x := range all[lo:hi] {
		a, err := k.factByID(ctx, x.a)
		if err != nil {
			return nil, err
		}
		b, err := k.factByID(ctx, x.b)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, &knowledgev1.Contradiction{Id: x.id, A: a, B: b, Kind: x.kind,
			Resolution: x.resolution})
	}
	return out, nil
}

// Duplicates lists the groups of near-duplicate facts, survivor first. The pass reads no model, models are
// accepted for the request's shape. Every group's score is 1: its facts have the same or a near-identical value.
func (h *Handler) Duplicates(ctx context.Context, r *connect.Request[knowledgev1.DuplicatesRequest]) (
	*connect.Response[knowledgev1.DuplicatesResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	groups, err := k.FindDuplicates(ctx, nil)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	limit := basic.LimitOr(int(r.Msg.GetLimit()), 100)
	out := &knowledgev1.DuplicatesResponse{}
	for _, g := range groups[:min(limit, len(groups))] {
		fs, err := c.facts(ctx, g)
		if err != nil {
			return nil, err
		}
		out.Groups = append(out.Groups, &knowledgev1.DuplicatesResponse_Group{Facts: fs, Score: 1})
	}
	return connect.NewResponse(out), nil
}

// Summary returns an entity's current summary, written (in the summaries mode, with the request's models) when
// asked to refresh or when there is none yet.
func (h *Handler) Summary(ctx context.Context, r *connect.Request[knowledgev1.SummaryRequest]) (
	*connect.Response[knowledgev1.SummaryResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.summary(ctx, r.Msg.GetEntityId(), r.Msg.GetRefresh(), r.Msg.GetModels()))
}

// summary carries out Summary.
func (k *Knowledge) summary(ctx context.Context, eid string, refresh bool, models *commonv1.Models) (
	*knowledgev1.SummaryResponse, error) {
	e, err := k.Entity(ctx, eid)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(eid)
	}
	s := k.NewSummaries(ctx, models)
	row, err := s.Get(ctx, store.Str(e, "id"))
	if err != nil {
		return nil, err
	}
	if refresh || row == nil {
		if _, err := s.Refresh(ctx, []string{store.Str(e, "id")}, refresh); err != nil {
			return nil, err
		}
		if row, err = s.Get(ctx, store.Str(e, "id")); err != nil {
			return nil, err
		}
	}
	out := &knowledgev1.SummaryResponse{Text: store.Str(row, "text"),
		At: bitemporal.Stamp(store.Str(row, "created_at"))}
	for _, sn := range store.List(row, "sentences") {
		m, _ := sn.(map[string]any)
		out.FactIds = append(out.FactIds, store.Strings(m, "fact_ids")...)
	}
	return out, nil
}

// Snapshot lists the live facts believed at a point and true at its valid time.
func (h *Handler) Snapshot(ctx context.Context, r *connect.Request[knowledgev1.SnapshotRequest]) (
	*connect.Response[knowledgev1.ListFactsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(k.pageFacts(ctx, expr.In("status", LiveFactStates...), "", r.Msg.GetPage()))
}

// Diff compares the facts at two points: added, removed and changed.
func (h *Handler) Diff(ctx context.Context, r *connect.Request[knowledgev1.DiffRequest]) (
	*connect.Response[knowledgev1.DiffResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	d, err := k.st.DiffPoints(ctx, Assertions.Name, pointOf(r.Msg.GetFrom()), pointOf(r.Msg.GetTo()), true)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	conv := func(vs []store.Row) []*knowledgev1.Fact {
		out := make([]*knowledgev1.Fact, 0, len(vs))
		for _, v := range vs {
			out = append(out, c.version(v))
		}
		return out
	}
	return connect.NewResponse(&knowledgev1.DiffResponse{Added: conv(d.Added), Removed: conv(d.Removed),
		Changed: conv(d.Changed)}), nil
}

// Timeline returns how the facts about an entity changed, one band per property.
func (h *Handler) Timeline(ctx context.Context, r *connect.Request[knowledgev1.TimelineRequest]) (
	*connect.Response[knowledgev1.TimelineResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	e, bands, err := k.Timeline(ctx, r.Msg.GetEntityId())
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.TimelineResponse{Entity: c.entity(e)}
	for _, b := range bands {
		band := &knowledgev1.TimelineResponse_Band{PropertyIri: b.PropertyID}
		for _, v := range b.Versions {
			band.Versions = append(band.Versions, c.version(v))
		}
		out.Bands = append(out.Bands, band)
	}
	return connect.NewResponse(out), nil
}

// Watch streams the ABox log after a sequence number, then every change as it is made, until the call ends.
// Each event carries the op as its kind and the fact or entity it touched as it is now.
func (h *Handler) Watch(ctx context.Context, r *connect.Request[knowledgev1.WatchRequest],
	st *connect.ServerStream[knowledgev1.FactEvent]) error {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return err
	}
	after, log := r.Msg.GetAfterSeq(), &store.Patience{}
	for {
		evs, err := k.Changes(ctx, log, after, 500)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if err := st.Send(ev); err != nil {
				return err
			}
			after = ev.GetSeq()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(watchPoll):
		}
	}
}

// Changes reads at most limit ABox changes after a sequence number as events. It reads them once the writes under way
// have ended, so that no change with a lower number appears after them, and waits only when there is something to read.
// When log runs out of patience there are none, and the next call has them.
func (k *Knowledge) Changes(ctx context.Context, log *store.Patience, after int64, limit int) (
	[]*knowledgev1.FactEvent, error) {
	rows, err := k.logged(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ok, err := log.Settled(ctx, k.st, func(ctx context.Context) error {
		rows, err = k.logged(ctx, after, limit)
		return err
	})
	if err != nil || !ok {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*knowledgev1.FactEvent, 0, len(rows))
	for _, r := range rows {
		op := store.Map(r, "op")
		ev := &knowledgev1.FactEvent{Seq: store.Int(r, "seq"), Kind: store.Str(op, "op")}
		if err := k.touched(ctx, c, ev, op); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// logged reads at most limit rows of the ABox log after a sequence number.
func (k *Knowledge) logged(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	return k.st.Rows(ctx, Oplog, store.Query{Where: expr.Gt("seq", after),
		Order: []expr.Order{expr.Asc("seq")}, Limit: limit})
}

// touched fills an event with the fact or entity its op names.
func (k *Knowledge) touched(ctx context.Context, c *conv, ev *knowledgev1.FactEvent, op map[string]any) error {
	ids := []string{store.Str(op, "id"), store.Str(op, "target"), store.Str(op, "source")}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if a, err := k.get(ctx, Assertions, id); err != nil || a != nil {
			if a != nil {
				ev.Fact, err = c.fact(ctx, a)
			}
			return err
		}
		if e, err := k.get(ctx, Entities, id); err != nil || e != nil {
			ev.Entity = c.entity(e)
			return err
		}
	}
	return nil
}
