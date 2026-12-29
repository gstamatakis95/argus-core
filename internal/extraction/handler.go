// The Connect procedures of ExtractionService over Service: runs started, read, listed, cancelled and watched,
// and the preview of one document or text.

package extraction

import (
	"context"
	"errors"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02"}

// tsOf reads a stored instant or day.
func tsOf(s string) *timestamppb.Timestamp {
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); s != "" && err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// stateOf maps a run's status to the API's state.
func stateOf(status string) string {
	if status == "" {
		return "queued"
	}
	return status
}

// runOf converts a run row.
func runOf(r store.Row) *extractionv1.Run {
	stats := store.Map(r, "stats")
	params := store.Map(r, "params")
	out := &extractionv1.Run{Id: store.Str(r, "id"), Kind: store.Str(r, "kind"), State: stateOf(store.Str(r, "status")),
		StartedAt: tsOf(store.Str(r, "started_at")), FinishedAt: tsOf(store.Str(r, "finished_at")),
		Error: store.Str(r, "error"), RegistryChangesetId: gstr(stats, "changeset_id")}
	out.Documents = int32(fnum(stats, "documents", fnum(params, "documents",
		float64(len(store.List(params, "doc_ids"))))))
	out.StatementsProposed = int32(fnum(stats, "ops", 0))
	out.FactsWritten = int32(fnum(stats, "committed", 0))
	if u, ok := stats["usage"].(map[string]any); ok {
		out.SpendUsd = fnum(u, "cost_usd", 0)
	}
	return out
}

// reply wraps a run row.
func reply(r store.Row, err error) (*connect.Response[extractionv1.Run], error) {
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, connect.NewError(connect.CodeNotFound, ErrNotFound)
	}
	return connect.NewResponse(runOf(r)), nil
}

// StartDiscovery runs discovery over the documents (all latest ones when none are named).
func (s *Service) StartDiscovery(ctx context.Context, r *connect.Request[extractionv1.StartDiscoveryRequest]) (
	*connect.Response[extractionv1.Run], error) {
	m := r.Msg
	return reply(s.Run(ctx, m.GetScope(), "discovery", m.GetDocumentIds(), paramsOf(m.GetOptions(), m.GetAuthor())))
}

// StartPopulation runs population over the documents (all latest ones when none are named).
func (s *Service) StartPopulation(ctx context.Context, r *connect.Request[extractionv1.StartPopulationRequest]) (
	*connect.Response[extractionv1.Run], error) {
	m := r.Msg
	return reply(s.Run(ctx, m.GetScope(), "population", m.GetDocumentIds(), paramsOf(m.GetOptions(), m.GetAuthor())))
}

// getRun reads one run row.
func (s *Service) getRun(ctx context.Context, sc *commonv1.Scope, id string) (*bound, store.Row, error) {
	b, err := s.bind(ctx, sc)
	if err != nil {
		return nil, nil, err
	}
	row, err := b.st.Get(ctx, Runs, id)
	return b, row, err
}

// GetRun reads one run.
func (s *Service) GetRun(ctx context.Context, r *connect.Request[extractionv1.GetRunRequest]) (
	*connect.Response[extractionv1.Run], error) {
	_, row, err := s.getRun(ctx, r.Msg.GetScope(), r.Msg.GetId())
	return reply(row, err)
}

// ListRuns lists the runs, newest first, a page at a time.
func (s *Service) ListRuns(ctx context.Context, r *connect.Request[extractionv1.ListRunsRequest]) (
	*connect.Response[extractionv1.ListRunsResponse], error) {
	b, err := s.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := b.st.Rows(ctx, Runs, store.Query{Order: []expr.Order{expr.Desc("started_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	size := int(r.Msg.GetPage().GetSize())
	if size <= 0 {
		size = 50
	}
	off, _ := strconv.Atoi(r.Msg.GetPage().GetCursor())
	off = min(max(off, 0), len(rows))
	end := min(off+size, len(rows))
	out := &extractionv1.ListRunsResponse{Page: &commonv1.PageResponse{Total: int64(len(rows))}}
	for _, row := range rows[off:end] {
		out.Runs = append(out.Runs, runOf(row))
	}
	if end < len(rows) {
		out.Page.Next = strconv.Itoa(end)
	}
	return connect.NewResponse(out), nil
}

// CancelRun marks a run that has not finished as cancelled, and the run stops before it writes another document. A
// finished run cannot be cancelled.
func (s *Service) CancelRun(ctx context.Context, r *connect.Request[extractionv1.GetRunRequest]) (
	*connect.Response[extractionv1.Run], error) {
	b, row, err := s.getRun(ctx, r.Msg.GetScope(), r.Msg.GetId())
	if err != nil || row == nil {
		return reply(row, err)
	}
	if st := store.Str(row, "status"); st == "done" || st == "failed" || st == "cancelled" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("run already "+st))
	}
	n, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", r.Msg.GetId()), expr.In("status", "queued", "running")), "",
		store.Row{"status": "cancelled", "finished_at": store.Now()})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("run already finished"))
	}
	return reply(b.st.Get(ctx, Runs, r.Msg.GetId()))
}

// WatchRun sends the run's state. Runs complete within the call that starts them, so one event closes the stream.
func (s *Service) WatchRun(ctx context.Context, r *connect.Request[extractionv1.GetRunRequest],
	stream *connect.ServerStream[extractionv1.RunEvent]) error {
	_, row, err := s.getRun(ctx, r.Msg.GetScope(), r.Msg.GetId())
	if err != nil {
		return err
	}
	if row == nil {
		return connect.NewError(connect.CodeNotFound, ErrNotFound)
	}
	run := runOf(row)
	return stream.Send(&extractionv1.RunEvent{Stage: "commit", Done: run.GetDocuments(), Total: run.GetDocuments(),
		Message: run.GetState(), Run: run})
}

// Preview reads one document, or a pasted text, against the ontology as it is, writing nothing.
func (s *Service) Preview(ctx context.Context, r *connect.Request[extractionv1.PreviewRequest]) (
	*connect.Response[extractionv1.PreviewResponse], error) {
	m := r.Msg
	b, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if sp, err := scopeOf(ctx, m.GetScope()); err == nil {
		ctx = scope.With(ctx, sp)
	}
	docs, id := b.docs, m.GetDocumentId()
	if m.GetText() != "" {
		mem := newMemDocs()
		id = "preview"
		mem.Put(&Document{ID: id, Title: "preview", SourceType: "page", Body: m.GetText(), Revision: 1},
			[]Chunk{{ID: "preview-0", DocID: id, End: rlen(m.GetText()), Text: m.GetText(), SourceType: "page"}})
		docs = mem
	} else if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("document_id or text is required"))
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	view, err := SchemaViewOf(ctx, o, b.k.Review(), len(o.ActiveClasses()) > 0, nil)
	if err != nil {
		return nil, err
	}
	be, err := s.Backend(ctx, paramsOf(m.GetOptions(), nil), "")
	if err != nil {
		return nil, err
	}
	if showsExamples(be) {
		if view.Solved, err = approvedExamples(ctx, b.k, o); err != nil {
			return nil, err
		}
	}
	dx, err := ExtractDocument(ctx, docs, be, id, view)
	if errors.Is(err, ErrNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(previewOf(dx, be)), nil
}

// previewOf converts what was read from one document.
func previewOf(dx *DocExtraction, be Backend) *extractionv1.PreviewResponse {
	out := &extractionv1.PreviewResponse{SpendUsd: be.Usage().CostUSD}
	for _, mn := range dx.Mentions {
		out.Mentions = append(out.Mentions, &extractionv1.Mention{Text: mn.Text, ClassIri: mn.TypeLabel,
			Span:       &commonv1.Span{DocId: dx.DocID, Start: int32(mn.Start), End: int32(mn.End), Quote: mn.Text},
			Confidence: 1})
	}
	for _, f := range dx.Facts {
		t := &extractionv1.Triple{Subject: f.Subject, Predicate: f.Predicate, Object: f.target(),
			Span:       &commonv1.Span{DocId: dx.DocID, Start: int32(f.Start), End: int32(f.End), Quote: f.Quote},
			Confidence: f.Confidence}
		if f.ValidFrom != "" || f.ValidTo != "" {
			t.Validity = &commonv1.Validity{From: tsOf(f.ValidFrom), To: tsOf(f.ValidTo)}
		}
		out.Triples = append(out.Triples, t)
	}
	return out
}
