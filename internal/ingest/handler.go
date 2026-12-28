// The argus.ingest.v1.IngestService handler: each call is bound to its scope (the request's, else the call's) and
// answered from the domain.

package ingest

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Handler serves IngestService over an Ingest.
type Handler struct {
	G    *Ingest
	Poll time.Duration // how often Watch looks for new events, 500ms when unset
}

var _ ingestv1connect.IngestServiceHandler = (*Handler)(nil)

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	var bad *parse.Unreadable
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound), errors.Is(err, documents.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrInvalid), errors.As(err, &bad):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, ErrTooLarge):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return err
}

// bind returns the domain for the request's scope, else the call's, else its own.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Ingest, error) {
	s, ok := scope.From(ctx)
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		var err error
		if s, err = scope.New(sc.GetTenant(), sc.GetNamespace()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ok = true
	}
	if !ok {
		return h.G, nil
	}
	return h.G.For(ctx, s)
}

// reply wraps a message, or maps the error.
func reply[T any](m *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(m), nil
}

// authorKind names an author kind as the store records it, human when unset.
func authorKind(k commonv1.AuthorKind) string {
	switch k {
	case commonv1.AuthorKind_AUTHOR_KIND_AGENT:
		return "agent"
	case commonv1.AuthorKind_AUTHOR_KIND_SEED:
		return "seed"
	case commonv1.AuthorKind_AUTHOR_KIND_IMPORT:
		return "import"
	}
	return "human"
}

// Upload receives a header and the file's bytes, stores them and queues the reading.
func (h *Handler) Upload(ctx context.Context, st *connect.ClientStream[ingestv1.UploadChunk]) (
	*connect.Response[ingestv1.UploadResponse], error) {
	var head *ingestv1.UploadHeader
	var data bytes.Buffer
	for st.Receive() {
		if hd := st.Msg().GetHeader(); hd != nil {
			head = hd
			continue
		}
		if head == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("the header comes first"))
		}
		if int64(data.Len()) <= int64(h.G.maxMB(ctx))*1024*1024 {
			data.Write(st.Msg().GetData())
		}
	}
	if err := st.Err(); err != nil {
		return nil, err
	}
	if head == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no header"))
	}
	g, err := h.bind(ctx, head.GetScope())
	if err != nil {
		return nil, err
	}
	d := Drop{Name: head.GetFilename(), Data: data.Bytes(), By: head.GetAuthor().GetId(),
		Modified: head.GetModified()}
	v, err := g.Accept(ctx, d)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(&ingestv1.UploadResponse{UploadId: v.ID, Duplicate: v.Duplicate}), nil
}

// Parse reads a file and writes nothing.
func (h *Handler) Parse(ctx context.Context, r *connect.Request[ingestv1.ParseRequest]) (
	*connect.Response[ingestv1.ParseResponse], error) {
	raw, err := parse.Bytes(ctx, CleanName(r.Msg.GetFilename()), r.Msg.GetData(), "")
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(&ingestv1.ParseResponse{Document: rawMessage(raw)}), nil
}

// PutDocument stores a document given as text: parsed in its metadata's format, else as given.
func (h *Handler) PutDocument(ctx context.Context, r *connect.Request[ingestv1.PutDocumentRequest]) (
	*connect.Response[ingestv1.Document], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	d := r.Msg.GetDocument()
	meta := decodeMeta(d.GetMetadata())
	format := d.GetMetadata()["format"]
	var id string
	if format != "" {
		delete(meta, "format")
		id, err = g.Content(ctx, d.GetBody(), format, d.GetSourceRef(), d.GetTitle(), meta)
	} else {
		id, err = g.Ingest(ctx, rawOf(d, meta))
	}
	if err != nil {
		return nil, codeOf(err)
	}
	return reply(g.document(ctx, id))
}

// document reads one document with its body and blocks.
func (g *Ingest) document(ctx context.Context, id string) (*ingestv1.Document, error) {
	d, err := g.Library().Get(ctx, g.st.Scope(), id, atOf(ctx))
	if err != nil {
		return nil, err
	}
	return docMessage(d, true), nil
}

// GetDocument reads one document with its body and blocks.
func (h *Handler) GetDocument(ctx context.Context, r *connect.Request[ingestv1.GetDocumentRequest]) (
	*connect.Response[ingestv1.Document], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return reply(g.document(ctx, r.Msg.GetId()))
}

// atOf is the time a context looks at.
func atOf(ctx context.Context) documents.At {
	if p := store.ViewOf(ctx); p != nil {
		return documents.At{Valid: p.ValidAt, Recorded: p.TxAt}
	}
	return documents.At{}
}

// page cuts a list by an offset cursor and a size (default def, at most 200).
func page[T any](items []T, p *commonv1.PageRequest, def int) ([]T, *commonv1.PageResponse) {
	size := int(p.GetSize())
	if size <= 0 {
		size = def
	}
	size = min(size, 200)
	off, _ := strconv.Atoi(p.GetCursor())
	off = max(0, min(off, len(items)))
	end := min(off+size, len(items))
	resp := &commonv1.PageResponse{Total: int64(len(items))}
	if end < len(items) {
		resp.Next = strconv.Itoa(end)
	}
	return items[off:end], resp
}

// ListDocuments lists documents without their bodies.
func (h *Handler) ListDocuments(ctx context.Context, r *connect.Request[ingestv1.ListDocumentsRequest]) (
	*connect.Response[ingestv1.ListDocumentsResponse], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := g.Library().List(ctx, g.st.Scope(), documents.Query{Text: r.Msg.GetQuery(),
		SourceType: r.Msg.GetSourceType(), Current: true, Order: documents.LatestDate, Body: true, At: atOf(ctx)})
	if err != nil {
		return nil, codeOf(err)
	}
	items, pg := page(rows, r.Msg.GetPage(), 50)
	out := &ingestv1.ListDocumentsResponse{Page: pg}
	for _, d := range items {
		out.Documents = append(out.Documents, docMessage(&d, false))
	}
	return connect.NewResponse(out), nil
}

// Search ranks passages, or whole documents, for a text.
func (h *Handler) Search(ctx context.Context, r *connect.Request[ingestv1.SearchRequest]) (
	*connect.Response[ingestv1.SearchResponse], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	limit := int(r.Msg.GetLimit())
	if limit <= 0 {
		limit = 10
	}
	q := documents.SearchQuery{Text: r.Msg.GetQuery(), Whole: r.Msg.GetWhole(), SourceType: r.Msg.GetSourceType(),
		Limit: min(limit, 200), At: atOf(ctx)}
	q.Pool = max(50, q.Limit)
	if ids := r.Msg.GetDocumentIds(); len(ids) > 0 {
		q.DocIDs = ids
	}
	hits, err := g.Library().Search(ctx, g.st.Scope(), q)
	if err != nil {
		return nil, codeOf(err)
	}
	out := &ingestv1.SearchResponse{}
	for _, x := range hits {
		out.Hits = append(out.Hits, hitMessage(x))
	}
	return connect.NewResponse(out), nil
}

// hitMessage shapes one hit.
func hitMessage(x documents.Hit) *ingestv1.SearchHit {
	m := &ingestv1.SearchHit{Document: docMessage(&x.Document, false), Score: x.Score,
		Methods: map[string]*ingestv1.Placed{}}
	for name, at := range x.Methods {
		m.Methods[name] = &ingestv1.Placed{Score: at.Score, Rank: int32(at.Rank)}
	}
	if p := x.Passage; p != nil {
		m.Passage = &ingestv1.Passage{Id: p.ID, Idx: int32(p.Idx), Start: int32(p.Start), End: int32(p.End),
			Text: p.Text}
	}
	return m
}

// DeleteDocument deletes every revision of a document's source.
func (h *Handler) DeleteDocument(ctx context.Context, r *connect.Request[ingestv1.DeleteDocumentRequest]) (
	*connect.Response[ingestv1.DeleteDocumentResponse], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	a := r.Msg.GetAuthor()
	out, err := g.DeleteDocument(ctx, r.Msg.GetId(), a.GetId(), authorKind(a.GetKind()), r.Msg.GetPurge())
	if err != nil {
		return nil, codeOf(err)
	}
	m := &ingestv1.DeleteDocumentResponse{Documents: out.Documents}
	if out.PurgedVersions != nil {
		n := int32(*out.PurgedVersions)
		m.PurgedVersions = &n
	}
	return connect.NewResponse(m), nil
}

// ListUploads lists the newest uploads first.
func (h *Handler) ListUploads(ctx context.Context, r *connect.Request[ingestv1.ListUploadsRequest]) (
	*connect.Response[ingestv1.ListUploadsResponse], error) {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	size := int(r.Msg.GetPage().GetSize())
	if size <= 0 {
		size = 30
	}
	list, err := g.Uploads(ctx, r.Msg.GetIds(), min(size, 200))
	if err != nil {
		return nil, codeOf(err)
	}
	out := &ingestv1.ListUploadsResponse{Accepts: list.Accepts, MaxMb: int32(list.MaxMB),
		Page: &commonv1.PageResponse{Total: -1}}
	for _, v := range list.Items {
		out.Uploads = append(out.Uploads, uploadMessage(v))
	}
	return connect.NewResponse(out), nil
}

// Watch streams document events after a sequence number until the call ends.
func (h *Handler) Watch(ctx context.Context, r *connect.Request[ingestv1.WatchRequest],
	st *connect.ServerStream[ingestv1.DocumentEvent]) error {
	g, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return err
	}
	poll := h.Poll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	after, log := r.Msg.GetAfterSeq(), &store.Patience{}
	for {
		evs, err := g.settledEvents(ctx, log, after, 500)
		if err != nil {
			return codeOf(err)
		}
		for _, e := range evs {
			if err := st.Send(g.message(ctx, e)); err != nil {
				return err
			}
			after = store.Int(e, "seq")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// message shapes one feed row. A document that is gone carries only its id and its source.
func (g *Ingest) message(ctx context.Context, e store.Row) *ingestv1.DocumentEvent {
	id := store.Str(e, "doc_id")
	doc := &ingestv1.Document{Id: id, SourceRef: store.Str(e, "source_ref")}
	if d, err := g.Library().Get(ctx, g.st.Scope(), id, documents.At{}); err == nil {
		doc = docMessage(d, false)
	}
	return &ingestv1.DocumentEvent{Seq: store.Int(e, "seq"), Kind: store.Str(e, "kind"), Document: doc,
		Previous: store.Str(e, "previous"), Purged: store.Bool(e, "purged")}
}
