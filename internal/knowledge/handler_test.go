// KnowledgeService end to end over Connect, in process: every call on the planted scenario.

package knowledge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
)

// client serves the domain and returns a client of it.
func client(t *testing.T, e *env) knowledgev1connect.KnowledgeServiceClient {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return knowledgev1connect.NewKnowledgeServiceHandler(&Handler{K: e.k}, opts...)
	})
	ts := httptest.NewServer(srv.Mux)
	t.Cleanup(ts.Close)
	return knowledgev1connect.NewKnowledgeServiceClient(ts.Client(), ts.URL)
}

// call runs a unary call and fails the test on an error.
func call[Req, Res any](t *testing.T, fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	req *Req) *Res {
	t.Helper()
	r, err := fn(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// TestHandlerWriteAndRead writes facts over the service and reads them back every way.
func TestHandlerWriteAndRead(t *testing.T) {
	e := newEnv(t, nil)
	c := client(t, e)
	day := func(s string) *timestamppb.Timestamp { return bitemporal.Stamp(s) }
	w := call(t, c.WriteFacts, &knowledgev1.WriteFactsRequest{
		Entities: []*knowledgev1.Entity{{Id: "x1", Name: "Globex", ClassIri: "c_acc"},
			{Id: "x2", Name: "SSO", ClassIri: "c_feature"}, {Id: "x3", Name: "Dana Rahimi", ClassIri: "c_contact"}},
		Facts: []*knowledgev1.Fact{
			{SubjectId: "x1", PropertyIri: "p_uses", Object: &knowledgev1.Value{V: &knowledgev1.Value_EntityId{
				EntityId: "x2"}}, Validity: &commonv1.Validity{From: day("2026-02-01")},
				Provenance: &commonv1.Provenance{Confidence: 0.9, Evidence: []*commonv1.Span{{DocId: "d1", Start: 0,
					End: 16, Quote: "Globex uses SSO."}}}},
			{SubjectId: "x3", PropertyIri: "p_works", Object: &knowledgev1.Value{V: &knowledgev1.Value_EntityId{
				EntityId: "x1"}}, Validity: &commonv1.Validity{From: day("2026-02-05")},
				Provenance: &commonv1.Provenance{Confidence: 0.9}},
			{SubjectId: "x3", PropertyIri: "p_email", Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{
				Text: "dana@globex.example"}}, Provenance: &commonv1.Provenance{Confidence: 0.9}}},
		Models: &commonv1.Models{All: &commonv1.ModelSpec{Model: "claude-opus-5-5", Effort: "high"}}})
	failIf(t, len(w.EntityIds) != 3 || len(w.FactIds) != 3 || w.EntityIds[0] != "x1", "write %v", w)
	view := call(t, c.GetEntity, &knowledgev1.GetEntityRequest{Id: "x1"})
	failIf(t, view.Entity.GetName() != "Globex" || len(view.Facts) != 1 || len(view.Incoming) != 1 ||
		!strings.Contains(view.Summary, "Globex uses SSO (since 2026-02-01)."), "view %v", view)
	f := view.Facts[0]
	from := f.GetValidity().GetFrom().AsTime().Format("2006-01-02")
	failIf(t, f.GetObject().GetEntityId() != "x2" || from != "2026-02-01" ||
		f.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED || len(f.GetProvenance().GetEvidence()) != 1,
		"fact %v", f)
	ents := call(t, c.ListEntities, &knowledgev1.ListEntitiesRequest{ClassIri: "c_person",
		Page: &commonv1.PageRequest{Size: 1}})
	failIf(t, len(ents.Entities) != 1 || ents.Entities[0].GetName() != "Dana Rahimi" || ents.Page.GetTotal() != 1,
		"entities %v", ents)
	facts := call(t, c.ListFacts, &knowledgev1.ListFactsRequest{SubjectId: "x3", Page: &commonv1.PageRequest{Size: 1}})
	failIf(t, len(facts.Facts) != 1 || facts.Page.GetNext() != "1" || facts.Page.GetTotal() != 2, "facts %v", facts)
	editCalls(t, c, w)
	graphCalls(t, c)
}

// editCalls checks a person's edits on what TestHandlerWriteAndRead wrote.
func editCalls(t *testing.T, c knowledgev1connect.KnowledgeServiceClient, w *knowledgev1.WriteFactsResponse) {
	t.Helper()
	human := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "dana"}
	day := func(s string) *timestamppb.Timestamp { return bitemporal.Stamp(s) }
	email := w.FactIds[2]
	ed := call(t, c.EditFact, &knowledgev1.EditFactRequest{FactId: email, Author: human,
		Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{Text: "dana.rahimi@globex.example"}}})
	failIf(t, ed.GetId() == email || ed.GetObject().GetText() != "dana.rahimi@globex.example" || !ed.GetLocked() ||
		ed.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED, "edited %v", ed)
	h := call(t, c.FactHistory, &knowledgev1.FactHistoryRequest{FactId: email})
	failIf(t, len(h.Versions) != 2 || h.Versions[1].GetStatus() != "rejected", "history %v", h.Versions)
	_, err := c.EditFact(context.Background(), connect.NewRequest(&knowledgev1.EditFactRequest{FactId: email,
		Author: human, Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{Text: "x"}}}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), "this fact is rejected and can no longer be edited"),
		"edit of a rejected fact: %v", err)
	sv := call(t, c.SetValidity, &knowledgev1.SetValidityRequest{FactId: w.FactIds[0], Author: human,
		Validity: &commonv1.Validity{From: day("2026-01-01")}})
	failIf(t, !sv.GetLocked() || sv.GetValidity().GetFrom().AsTime().Format("2006-01-02") != "2026-01-01",
		"validity %v", sv)
	_, err = c.SetValidity(context.Background(), connect.NewRequest(&knowledgev1.SetValidityRequest{
		FactId: w.FactIds[0], Validity: &commonv1.Validity{From: day("2026-05-01"), To: day("2026-04-01")}}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(),
		"valid_from must be before valid_to"), "bad interval: %v", err)
	rt := call(t, c.Retype, &knowledgev1.RetypeRequest{EntityId: "x1", ClassIri: "c_org", Author: human})
	failIf(t, rt.GetClassIri() != "c_org" || !rt.GetLocked() ||
		rt.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED,
		"retyped %v", rt)
	_, err = c.GetEntity(context.Background(), connect.NewRequest(&knowledgev1.GetEntityRequest{Id: "nope"}))
	failIf(t, rpc.CodeOf(err) != connect.CodeNotFound, "missing entity: %v", err)
}

// graphCalls checks neighbours, paths, timeline, snapshot and diff on what TestHandlerWriteAndRead wrote.
func graphCalls(t *testing.T, c knowledgev1connect.KnowledgeServiceClient) {
	t.Helper()
	nb := call(t, c.Neighbours, &knowledgev1.NeighboursRequest{EntityId: "x3", Depth: 2})
	failIf(t, len(nb.Entities) != 3 || nb.Entities[0].GetId() != "x3" || len(nb.Edges) != 2, "neighbours %v", nb)
	ps := call(t, c.Paths, &knowledgev1.PathsRequest{From: "x3", To: "x2"})
	failIf(t, len(ps.Paths) != 1 || len(ps.Paths[0].Edges) != 2 || ps.Paths[0].Edges[1].GetTo() != "x2", "paths %v", ps)
	tl := call(t, c.Timeline, &knowledgev1.TimelineRequest{EntityId: "x1"})
	failIf(t, tl.Entity.GetId() != "x1" || len(tl.Bands) != 2 || tl.Bands[0].GetPropertyIri() != "p_uses" ||
		len(tl.Bands[0].Versions) != 2, "timeline %v", tl)
	before := &commonv1.TimePoint{KnownAt: tl.Bands[0].Versions[0].GetRecordedAt()}
	snap := call(t, c.Snapshot, &knowledgev1.SnapshotRequest{At: before})
	if len(snap.Facts) == 0 {
		t.Fatal("empty snapshot")
	}
	early := &commonv1.TimePoint{KnownAt: timestamppb.New(time.Unix(0, 0))}
	d := call(t, c.Diff, &knowledgev1.DiffRequest{From: early, To: &commonv1.TimePoint{}})
	failIf(t, len(d.Added) != 4 || len(d.Removed) != 0, "diff added %d removed %d", len(d.Added), len(d.Removed))
}

// TestHandlerPasses runs resolution, merges, contradictions, duplicates, summaries and watch over the service.
func TestHandlerPasses(t *testing.T) {
	e, _, _ := build(t)
	c := client(t, e)
	human := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "george"}
	mc := call(t, c.MergeCandidates, &knowledgev1.MergeCandidatesRequest{Limit: 3})
	failIf(t, len(mc.Candidates) != 3 || mc.Candidates[0].GetScore() < mc.Candidates[2].GetScore(), "candidates %v", mc)
	m := call(t, c.Merge, &knowledgev1.MergeRequest{Survivor: e.ids["Acme Corporation"],
		Merged: []string{e.ids["Acme Corp"]}, Author: human})
	failIf(t, m.GetMergeId() == "" || m.Survivor.GetId() != e.ids["Acme Corporation"] || m.GetFactsMoved() == 0,
		"merge %v", m)
	u := call(t, c.UndoMerge, &knowledgev1.UndoMergeRequest{MergeId: m.GetMergeId(), Author: human})
	failIf(t, u.Survivor.GetId() != e.ids["Acme Corp"] || u.GetFactsMoved() != m.GetFactsMoved(), "undo %v", u)
	_, err := c.UndoMerge(context.Background(), connect.NewRequest(&knowledgev1.UndoMergeRequest{
		MergeId: m.GetMergeId()}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), "merge is already undone"),
		"second undo: %v", err)
	con := call(t, c.Contradictions, &knowledgev1.ContradictionsRequest{})
	applied, open := 0, 0
	for _, it := range con.Items {
		switch it.GetResolution() {
		case "applied":
			applied++
		case "open":
			open++
		}
		failIf(t, it.A.GetId() == "" || it.B.GetId() == "", "item %v", it)
	}
	failIf(t, applied != 5 || open != 2 || con.Page.GetTotal() != 7,
		"contradictions applied %d open %d total %d", applied, open, con.Page.GetTotal())
	dup := call(t, c.Duplicates, &knowledgev1.DuplicatesRequest{})
	failIf(t, len(dup.Groups) != 0, "duplicates %v", dup)
	s := call(t, c.Summary, &knowledgev1.SummaryRequest{EntityId: e.ids["Globex"]})
	failIf(t, !strings.Contains(s.GetText(), "Earlier: Globex uses SSO (until 2026-05-01).") || len(s.FactIds) == 0,
		"summary %v", s)
	watch(t, c)
}

// watch reads the ABox log from the start and stops when the call times out.
func watch(t *testing.T, c knowledgev1connect.KnowledgeServiceClient) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := c.Watch(ctx, connect.NewRequest(&knowledgev1.WatchRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	n, last := 0, int64(0)
	for st.Receive() {
		ev := st.Msg()
		failIf(t, ev.GetSeq() <= last || ev.GetKind() == "", "event %v after %d", ev, last)
		last = ev.GetSeq()
		n++
	}
	if err := st.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) &&
		rpc.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatal(err)
	}
	failIf(t, n < 34, "%d events", n)
}
