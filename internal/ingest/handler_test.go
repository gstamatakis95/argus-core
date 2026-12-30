// Tests of the IngestService handler over HTTP: upload as a client stream, parse, put, get, list, delete, the
// list of uploads and the feed Watch reads.

package ingest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
)

// client serves the handler and returns a client of it.
func client(t *testing.T, e *env) ingestv1connect.IngestServiceClient {
	calls := rpc.NewServer(nil)
	calls.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return ingestv1connect.NewIngestServiceHandler(&Handler{G: e.g, Poll: 10 * time.Millisecond}, opts...)
	})
	srv := httptest.NewUnstartedServer(calls.Mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return ingestv1connect.NewIngestServiceClient(srv.Client(), srv.URL, connect.WithGRPC())
}

// codeIs tells whether err carries a Connect code.
func codeIs(err error, c connect.Code) bool {
	var ce *connect.Error
	return errors.As(err, &ce) && ce.Code() == c
}

// TestHandlerUploadsAndLists streams a file in two chunks, reads it and lists the upload.
func TestHandlerUploadsAndLists(t *testing.T) {
	e := open(t)
	c := client(t, e)
	data := parsetest.NotePDF(true)
	st := c.Upload(e.ctx)
	head := &ingestv1.UploadHeader{Filename: "northwind-review.pdf", Modified: "2026-11-30",
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "George"}}
	parts := []*ingestv1.UploadChunk{{Part: &ingestv1.UploadChunk_Header{Header: head}},
		{Part: &ingestv1.UploadChunk_Data{Data: data[:100]}}, {Part: &ingestv1.UploadChunk_Data{Data: data[100:]}}}
	for _, p := range parts {
		if err := st.Send(p); err != nil {
			t.Fatal(err)
		}
	}
	resp := must(st.CloseAndReceive())
	if resp.Msg.GetUploadId() == "" {
		t.Fatal("no upload id")
	}
	e.drain(t)
	list := must(c.ListUploads(e.ctx, connect.NewRequest(&ingestv1.ListUploadsRequest{
		Ids: []string{resp.Msg.GetUploadId()}})))
	u := list.Msg.GetUploads()[0]
	check(t, all(u.GetState() == "done", u.GetBy() == "George", u.GetKind() == "PDF", u.GetPages() == 1,
		u.GetDocumentId() != "", list.Msg.GetMaxMb() == 50, u.At != nil), "upload %v", u)
	doc := must(c.GetDocument(e.ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: u.GetDocumentId()})))
	check(t, all(doc.Msg.GetMetadata()["date"] == "2026-11-30", doc.Msg.GetKind() == ingestv1.DocKind_DOC_KIND_PAGE,
		len(doc.Msg.GetBlocks()) > 0, doc.Msg.GetStatus() == "chunked", doc.Msg.GetRevision() == 1),
		"document %v", doc.Msg)
	bad := c.Upload(e.ctx)
	_ = bad.Send(&ingestv1.UploadChunk{Part: &ingestv1.UploadChunk_Header{Header: &ingestv1.UploadHeader{
		Filename: "photo.png"}}})
	_ = bad.Send(&ingestv1.UploadChunk{Part: &ingestv1.UploadChunk_Data{Data: []byte("\x89PNG")}})
	if _, err := bad.CloseAndReceive(); !codeIs(err, connect.CodeInvalidArgument) {
		t.Fatalf("png: %v", err)
	}
}

// TestHandlerDocuments puts, parses, gets, lists, watches and deletes documents.
func TestHandlerDocuments(t *testing.T) {
	e := open(t)
	c := client(t, e)
	put := must(c.PutDocument(e.ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Document: &ingestv1.Document{
		SourceRef: "call-1", Body: "Dana: We renew in March. Mail dana@acme.com.",
		Metadata: map[string]string{"format": "transcript_text", "date": "2026-05-01"}}})))
	check(t, all(put.Msg.GetKind() == ingestv1.DocKind_DOC_KIND_TRANSCRIPT,
		put.Msg.GetBlocks()[0].GetSpeaker() == "Dana",
		put.Msg.GetMetadata()["date"] == "2026-05-01", put.Msg.GetAuthoredAt() != nil), "put %v", put.Msg)
	given := must(c.PutDocument(e.ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Document: &ingestv1.Document{
		SourceRef: "page-1", Title: "Plans", Kind: ingestv1.DocKind_DOC_KIND_PAGE, Body: "# Plans\nSummit.\n",
		Blocks: []*ingestv1.Block{{Kind: "section", Start: 0, End: 16, Heading: "Plans"}}}})))
	if given.Msg.GetBody() != "# Plans\nSummit.\n" || given.Msg.GetBlocks()[0].GetHeading() != "Plans" {
		t.Fatalf("as given %v", given.Msg)
	}
	_, err := c.PutDocument(e.ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Document: &ingestv1.Document{
		Body: "x", Metadata: map[string]string{"format": "docx"}}}))
	if !codeIs(err, connect.CodeInvalidArgument) {
		t.Fatalf("unknown format: %v", err)
	}
	parsed := must(c.Parse(e.ctx, connect.NewRequest(&ingestv1.ParseRequest{Filename: "deck.pptx",
		Data: parsetest.PPTX()})))
	if parsed.Msg.GetDocument().GetTitle() != "Renewal plan" {
		t.Fatalf("parse %v", parsed.Msg)
	}
	list := must(c.ListDocuments(e.ctx, connect.NewRequest(&ingestv1.ListDocumentsRequest{Query: "renew"})))
	check(t, all(len(list.Msg.GetDocuments()) == 1, list.Msg.GetDocuments()[0].GetBody() == "",
		list.Msg.GetPage().Total == 1), "list %v", list.Msg)
	del := must(c.DeleteDocument(e.ctx, connect.NewRequest(&ingestv1.DeleteDocumentRequest{Id: put.Msg.GetId(),
		Purge: true})))
	if len(del.Msg.GetDocuments()) != 1 || del.Msg.PurgedVersions == nil {
		t.Fatalf("delete %v", del.Msg)
	}
	if _, err := c.GetDocument(e.ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: put.Msg.GetId()})); !codeIs(
		err, connect.CodeNotFound) {
		t.Fatalf("gone: %v", err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, 300*time.Millisecond)
	defer cancel()
	w := must(c.Watch(ctx, connect.NewRequest(&ingestv1.WatchRequest{})))
	var kinds []string
	for len(kinds) < 3 && w.Receive() {
		kinds = append(kinds, w.Msg().GetKind()+":"+w.Msg().GetDocument().GetId())
	}
	want := []string{"put:" + put.Msg.GetId(), "put:" + given.Msg.GetId(), "deleted:" + put.Msg.GetId()}
	check(t, all(len(kinds) == 3, fmt.Sprint(kinds) == fmt.Sprint(want)), "events %v, want %v", kinds, want)
}
