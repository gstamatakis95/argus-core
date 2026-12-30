// Tests of how a document is cut into passages where a row of a table is longer than one.

package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	ingestv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Tests of the Confluence connector against a stub site: paging, the since bound, revisions, and that the
// credentials stay on the site the caller named.

// site is a stub Confluence with three pages on two listing pages, next is the link of the first listing.
func site(t *testing.T, next string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "dana@example.com" || p != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		item := func(id, at string) string {
			return fmt.Sprintf(`{"id":%q,"title":"Page %s","spaceId":"S1","version":{"number":2,"createdAt":%q}}`, id,
				id, at)
		}
		switch {
		case r.URL.Path == "/wiki/api/v2/spaces/S1/pages" && r.URL.Query().Get("cursor") == "":
			_, _ = fmt.Fprintf(w, `{"results":[%s,%s],"_links":{"next":%q}}`, item("3", "2026-05-03T10:00:00Z"),
				item("2", "2026-05-02T10:00:00Z"), next)
		case r.URL.Path == "/wiki/api/v2/spaces/S1/pages":
			_, _ = fmt.Fprintf(w, `{"results":[%s]}`, item("1", "2026-05-01T10:00:00Z"))
		default:
			_, _ = fmt.Fprintf(w, `{"id":"x","title":"Plans","spaceId":"S1","version":{"number":2,"createdAt":
				"2026-05-03T10:00:00Z"},"body":{"storage":{"value":"<h1>Plans</h1><p>Page %s of the site.</p>"}}}`,
				r.URL.Path[len("/wiki/api/v2/pages/"):])
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestConfluence reads a space, then only what changed since.
func TestConfluence(t *testing.T) {
	e := open(t)
	e.g.o.PrivateHosts = true
	srv := site(t, "/wiki/api/v2/spaces/S1/pages?cursor=2")
	c := Confluence{BaseURL: srv.URL + "/", Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
	ids := must(e.g.SyncConfluence(e.ctx, c, ""))
	d := must(e.g.Store().Get(e.ctx, docTable, ids[0]))
	if len(ids) != 3 || store.Str(d, "source_ref") != "confluence:3" || store.Str(d, "title") != "Plans" ||
		store.Map(d, "meta")["date"] != "2026-05-03" {
		t.Fatalf("synced %v %v", ids, d)
	}
	if again := must(e.g.SyncConfluence(e.ctx, c, "2026-05-02T10:00:00Z")); len(again) != 1 || again[0] != ids[0] {
		t.Fatalf("only page 3 changed since: %v", again)
	}
	c.APIToken = "wrong"
	if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("a refused sign-in is the caller's to fix: %v", err)
	}
}

// TestConfluenceStaysOnItsSite refuses a next link to another host before sending anything there.
func TestConfluenceStaysOnItsSite(t *testing.T) {
	e := open(t)
	e.g.o.PrivateHosts = true
	called := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer other.Close()
	srv := site(t, other.URL+"/steal")
	c := Confluence{BaseURL: srv.URL, Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
	if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) || called {
		t.Fatalf("followed a link to another site: %v %v", err, called)
	}
}

// TestConfluenceIsOutside refuses a site inside the private network before asking it anything, however it is written.
func TestConfluenceIsOutside(t *testing.T) {
	e := open(t)
	called := false
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer inside.Close()
	for _, base := range []string{inside.URL, "http://example.com", "example.com"} {
		c := Confluence{BaseURL: base, Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
		if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) || called {
			t.Errorf("%s: called %v, error %v", base, called, err)
		}
	}
}

// Tests of what goes wrong on the way in: values no store can hold, a store that fails halfway, and changes that
// happen at the same time. An upload always ends with a reason, and a source is never half gone.

// errDown is what the broken parts of these tests answer.
var errDown = errors.New("out of order")

// unerasing is a database that fails to erase words while it is on.
type unerasing struct {
	db.DB
	on bool
}

// InTx runs fn on a transaction that fails to erase words.
func (u *unerasing) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) error {
	return u.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, unerasingTx{tx, u}) })
}

// unerasingTx is a transaction of an unerasing database.
type unerasingTx struct {
	db.Tx
	u *unerasing
}

// Set changes rows unless they would lose their words.
func (x unerasingTx) Set(ctx context.Context, t *db.Table, where expr.Expr, vals db.Row) (int, error) {
	if x.u.on && strings.Contains(fmt.Sprint(vals["data"]), "[purged]") {
		return 0, errDown
	}
	return x.Tx.Set(ctx, t, where, vals)
}

// TestNULCharactersAreNotStored stores a document that has them everywhere. The segments still point at their words.
func TestNULCharactersAreNotStored(t *testing.T) {
	e := open(t)
	raw := RawDoc{SourceType: "page", SourceRef: "r\x00", Title: "T\x00\xff", Body: "\x00one\x00 two\xff",
		Meta: map[string]any{"a\x00": []any{"b\x00", map[string]any{"c": "d\x00"}, 1.0}},
		Segments: []Segment{{Start: 1, End: 4, Kind: "section", Heading: "h\x00", Speaker: "s\x00"},
			{Start: 6, End: 10, Kind: "section"}}}
	d := must(e.g.Library().Get(e.ctx, scope.Default, must(e.g.Ingest(e.ctx, raw)), documents.At{}))
	if s := fmt.Sprintf("%q", fmt.Sprint(*d)); strings.Contains(s, `\x00`) || d.Title != "T\ufffd" {
		t.Errorf("stored %s", s)
	}
	var parts []string
	for _, s := range d.Segments {
		parts = append(parts, string([]rune(d.Body)[s.Start:s.End]))
	}
	if d.Body != "one two\ufffd" || !slices.Equal(parts, []string{"one", "two\ufffd"}) {
		t.Errorf("body %q, segments %q", d.Body, parts)
	}
	u := e.drop(t, Drop{Name: "n.json", By: "Geo\x00rge", Modified: "2024-01-01\x00",
		Data: []byte(`{"title":"a\u0000b","turns":[{"speaker":"A\u0000","text":"hel\u0000lo"}]}`)})
	if u.Status != "done" || basic.Deref(u.By) != "George" || basic.Deref(u.Title) != "ab" {
		t.Errorf("upload %+v", u)
	}
}

// refusal is an error of a database with its SQLSTATE.
type refusal string

// Error names the state.
func (r refusal) Error() string { return "SQLSTATE " + string(r) }

// SQLState is the state.
func (r refusal) SQLState() string { return string(r) }

// TestWhatIsNotTriedAgain checks which errors of a store are final.
func TestWhatIsNotTriedAgain(t *testing.T) {
	for err, want := range map[error]bool{refusal("22021"): true, refusal("22007"): true, refusal("54000"): true,
		refusal("40001"): false, refusal("08006"): false, db.ErrDuplicate: false, errDown: false,
		fault.Invalid("no"): true} {
		if got := Permanent(fmt.Errorf("insert: %w", err)); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
	if Permanent(nil) {
		t.Error("no error is final")
	}
}

// TestAValueTheDatabaseRefusesFailsTheUpload makes the title too long for its column, which only a server can say.
func TestAValueTheDatabaseRefusesFailsTheUpload(t *testing.T) {
	dbtest.Server(t)
	e := open(t)
	pool := e.g.st.DB().(*pg.DB).Pool
	if _, err := pool.Exec(e.ctx, "ALTER TABLE documents ALTER title TYPE varchar(3)"); err != nil {
		t.Fatal(err)
	}
	u := e.drop(t, Drop{Name: "long name.txt", Data: []byte(Call)})
	check(t, all(u.Status == "failed", strings.Contains(basic.Deref(u.Error), "could not be stored")), "upload %+v", u)
}

// TestAPurgeThatFailsCanBeAskedForAgain checks that a deletion without its purge does not happen.
func TestAPurgeThatFailsCanBeAskedForAgain(t *testing.T) {
	ctx := context.Background()
	d := &unerasing{DB: dbtest.Schema(t, Migrations()...)}
	g := must(Open(ctx, d, scope.Default, Options{}))
	id := must(g.Content(ctx, "Dana: Halcyon uses Audit Log.", "transcript_text", "c", "", nil))
	d.on = true
	if _, err := g.DeleteDocument(ctx, id, "", "", true); !errors.Is(err, errDown) {
		t.Fatalf("got %v", err)
	}
	if evs := must(g.events(ctx, 0, 10)); len(evs) != 1 {
		t.Fatalf("the feed tells of a purge that did not happen: %v", evs)
	}
	d.on = false
	out := must(g.DeleteDocument(ctx, id, "", "", true))
	if out.PurgedVersions == nil || *out.PurgedVersions == 0 {
		t.Fatalf("deletion %+v", out)
	}
}

// slowly runs a write in a transaction of its own that stays open until the returned function is called, which waits
// for the commit.
func slowly(t *testing.T, e *env, write func(ctx context.Context) error) (commit func()) {
	t.Helper()
	wrote, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- e.g.st.InTx(e.ctx, func(ctx context.Context) error {
			err := write(ctx)
			close(wrote)
			<-release
			return err
		})
	}()
	<-wrote
	return func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// TestWatchDoesNotHoldWritersUp keeps a write open while someone watches: another writer goes on, and the watcher gets
// every change in order once the slow one is there. In memory writers take turns anyway, so it needs Postgres.
func TestWatchDoesNotHoldWritersUp(t *testing.T) {
	dbtest.Server(t)
	e := open(t)
	put := func(ctx context.Context, ref string) error {
		_, err := e.g.Ingest(ctx, TranscriptText("Dana: "+ref, ref, "", nil))
		return err
	}
	if err := put(e.ctx, "first"); err != nil {
		t.Fatal(err)
	}
	commit := slowly(t, e, func(ctx context.Context) error { return put(ctx, "slow") })
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	seen := make(chan string, 3)
	c := client(t, e)
	go func() {
		defer close(seen)
		w, err := c.Watch(ctx, connect.NewRequest(&ingestv1.WatchRequest{}))
		for err == nil && w.Receive() {
			seen <- w.Msg().GetDocument().GetSourceRef()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	beside := make(chan error, 1)
	go func() { beside <- put(e.ctx, "beside") }()
	select {
	case err := <-beside:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a writer waits for as long as the slow one takes")
	}
	if n := len(seen); n != 0 {
		t.Errorf("%d changes were read past a write under way", n)
	}
	commit()
	if got := []string{<-seen, <-seen, <-seen}; !slices.Equal(got, []string{"first", "slow", "beside"}) {
		t.Errorf("watched %q", got)
	}
}

// Tests of reading a folder: which folders may be read, and that no file takes the place of another or stops the rest.

// folder makes a folder with files, by their path below it.
func folder(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestSourceOfAnOlderVersionIsTakenOver: a file that was stored under its name only keeps its document and gets its
// path as the reference, unless several files have that name.
func TestSourceOfAnOlderVersionIsTakenOver(t *testing.T) {
	e := open(t)
	const before, plan = "# Plan\n\nAcme is on Scale.\n", "# Plan\n\nAcme is on Summit.\n"
	const notes = "# Notes\n\nBy Dana.\n"
	stored := func(name, text string) string {
		return must(e.g.Ingest(e.ctx, must(Bytes(e.ctx, name, []byte(text), ""))))
	}
	first, second, shared := stored("plan.md", before), stored("plan.md", plan), stored("readme.md", notes)
	dir := folder(t, map[string][]byte{"acme/plan.md": []byte(plan), "acme/readme.md": []byte(notes),
		"globex/readme.md": []byte(notes)})
	e.g.o.Folders = []string{dir}
	ids, failed, err := e.g.SyncDirectory(e.ctx, filepath.Join(dir, "acme"))
	if err != nil || len(failed) != 0 || len(ids) != 2 || ids[0] != second || ids[1] == shared {
		t.Fatalf("documents %v, failed %v, error %v, want %s first and not %s", ids, failed, err, second, shared)
	}
	for id, want := range map[string]string{first: "acme/plan.md", second: "acme/plan.md", shared: "readme.md",
		ids[1]: "acme/readme.md"} {
		if got := store.Str(must(e.g.st.Get(e.ctx, docTable, id)), "source_ref"); got != want {
			t.Errorf("the reference of a document is %s, want %s", got, want)
		}
	}
	events := must(e.g.st.Rows(e.ctx, eventTable, store.Query{Where: expr.Eq("source_ref", "acme/plan.md")}))
	if len(events) != 1 || store.Str(events[0], "doc_id") != second || store.Str(events[0], "kind") != documents.Timed {
		t.Errorf("the feed says %v", events)
	}
	again, _, err := e.g.SyncDirectory(e.ctx, filepath.Join(dir, "acme"))
	if err != nil || !slices.Equal(again, ids) {
		t.Errorf("the next reading gave %v, error %v", again, err)
	}
}

// Tests of the IngestService handler over HTTP: upload as a client stream, parse, put, get, and the feed Watch reads.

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
	data := NotePDF(true)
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
	u := must(e.g.Upload(e.ctx, resp.Msg.GetUploadId()))
	check(t, all(u.Status == "done", *u.By == "George", *u.Kind == "PDF", *u.Pages == 1), "upload %v", u)
	doc := must(c.GetDocument(e.ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: *u.DocID})))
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
	get := func(id string) *ingestv1.Document {
		return must(c.GetDocument(e.ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: id}))).Msg
	}
	put := must(c.PutDocument(e.ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Ref: "call-1",
		Format: "transcript_text", Content: structpb.NewStringValue("Dana: We renew in March. Mail dana@acme.com."),
		Meta: must(structpb.NewStruct(map[string]any{"date": "2026-05-01"}))})))
	call := get(put.Msg.GetId())
	check(t, all(put.Msg.GetRevision() == 1, call.GetKind() == ingestv1.DocKind_DOC_KIND_TRANSCRIPT,
		call.GetBlocks()[0].GetSpeaker() == "Dana", call.GetMetadata()["date"] == "2026-05-01",
		call.GetAuthoredAt() != nil), "put %v", call)
	given := must(c.PutDocument(e.ctx, connect.NewRequest(&ingestv1.PutDocumentRequest{Ref: "page-1", Title: "Plans",
		Kind: ingestv1.DocKind_DOC_KIND_PAGE, Content: structpb.NewStringValue("# Plans\nSummit.\n"),
		Blocks: []*ingestv1.Block{{Kind: "section", Start: 0, End: 16, Heading: "Plans"}}})))
	if page := get(given.Msg.GetId()); page.GetBody() != "# Plans\nSummit.\n" ||
		page.GetBlocks()[0].GetHeading() != "Plans" {
		t.Fatalf("as given %v", page)
	}
	for _, m := range []*ingestv1.PutDocumentRequest{{Ref: "x", Format: "docx", Content: structpb.NewStringValue("x")},
		{Format: "text", Content: structpb.NewStringValue("x")}, {Ref: "x", Format: "text"}} {
		if _, err := c.PutDocument(e.ctx, connect.NewRequest(m)); !codeIs(err, connect.CodeInvalidArgument) {
			t.Fatalf("%v: %v", m, err)
		}
	}
	parsed := must(c.Parse(e.ctx, connect.NewRequest(&ingestv1.ParseRequest{Filename: "deck.pptx",
		Data: PPTX()})))
	if parsed.Msg.GetDocument().GetTitle() != "Renewal plan" {
		t.Fatalf("parse %v", parsed.Msg)
	}
	must(e.g.DeleteDocument(e.ctx, put.Msg.GetId(), "George", "", true))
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

// Test helpers: a domain over a fresh schema with a folder for the bytes and a queue in its own schema.

// env is a domain under test with its queue and fakes.
type env struct {
	g     *Ingest
	ctx   context.Context
	w     *jobs.Worker
	blobs blob.Store
}

// open makes a domain over a fresh schema.
func open(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Schema(t, Migrations()...)
	q := dbtest.Jobs(t)
	b, err := blob.NewFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g, err := Open(ctx, d, scope.Default, Options{Blobs: b, Jobs: q})
	if err != nil {
		t.Fatal(err)
	}
	w := &jobs.Worker{Store: q, Kinds: []string{JobKind}, Handler: g.Handle, Concurrency: 1}
	return &env{g: g, ctx: ctx, w: w, blobs: b}
}

// drain runs the queue until nothing is left.
func (e *env) drain(t *testing.T) {
	t.Helper()
	for {
		n, err := e.w.RunOnce(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// drop accepts a file and reads it.
func (e *env) drop(t *testing.T, d Drop) UploadView {
	t.Helper()
	v, err := e.g.Accept(e.ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	e.drain(t)
	return must(e.g.Upload(e.ctx, v.ID))
}

// must panics on an error, which fails the test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// check fails the test when any condition is false.
func check(t *testing.T, conds []bool, format string, args ...any) {
	t.Helper()
	for _, c := range conds {
		if !c {
			t.Fatalf(format, args...)
		}
	}
}

// all lists conditions for check.
func all(conds ...bool) []bool {
	return conds
}

// Tests of storing documents: redaction and chunking against the first version's output, revisions and idempotence,
// chunks as passages, the text formats and reading a folder.

// golden is what testdata/recorded.json holds: the first version's redactor and chunker on the same inputs.
type golden struct {
	Redact []struct {
		In      string   `json:"in"`
		Body    string   `json:"body"`
		Edits   [][4]int `json:"edits"`
		Mapping []PII    `json:"mapping"`
		Remap   []int    `json:"remap"`
	} `json:"redact"`
	Chunks []struct {
		SourceType string    `json:"source_type"`
		Body       string    `json:"body"`
		Segments   []Segment `json:"segments"`
		Max        int       `json:"max"`
		Spans      [][2]int  `json:"spans"`
	} `json:"chunks"`
}

// loadGolden reads testdata/recorded.json.
func loadGolden(t *testing.T) golden {
	var g golden
	b, err := os.ReadFile(filepath.Join("testdata", "recorded.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestRedactorMatchesTheRecording compares bodies, edits, tokens and remapped offsets with the first version's.
func TestRedactorMatchesTheRecording(t *testing.T) {
	for _, c := range loadGolden(t).Redact {
		body, edits, mapping := RegexRedactor{}.Redact(c.In)
		if body != c.Body {
			t.Errorf("%q:\n got %q\nwant %q", c.In, body, c.Body)
		}
		got := make([][4]int, len(edits))
		for i, e := range edits {
			got[i] = [4]int{e.Start, e.End, e.NewStart, e.NewEnd}
		}
		if len(got) != len(c.Edits) || (len(got) > 0 && !reflect.DeepEqual(got, c.Edits)) {
			t.Errorf("%q: edits %v, want %v", c.In, got, c.Edits)
		}
		if len(mapping) != len(c.Mapping) || (len(mapping) > 0 && !reflect.DeepEqual(mapping, c.Mapping)) {
			t.Errorf("%q: mapping %v, want %v", c.In, mapping, c.Mapping)
		}
		for p, want := range c.Remap {
			if r := remap(p, edits); r != want {
				t.Errorf("%q: remap(%d) = %d, want %d", c.In, p, r, want)
			}
		}
	}
}

// TestIngestRedactsPIIReversiblyAndIsIdempotent is test_core's: tokens replace PII, the map keeps the value, the
// same text is the same document and a change is revision 2.
func TestIngestRedactsPIIReversiblyAndIsIdempotent(t *testing.T) {
	e := open(t)
	text := "Dana: Reach me at dana@acme.com or +1 415 555 0100."
	d1 := must(e.g.Ingest(e.ctx, TranscriptText(text, "call-1", "", nil)))
	doc := must(e.g.st.Get(e.ctx, docTable, d1))
	if b := store.Str(doc, "body"); strings.Contains(b, "dana@acme.com") || !strings.Contains(b, "[EMAIL_") {
		t.Fatalf("body %q", b)
	}
	pii := must(e.g.st.Rows(e.ctx, piiTable, store.Query{}))
	if len(pii) != 2 || store.Str(pii[0], "original") != "dana@acme.com" {
		t.Fatalf("pii map %v", pii)
	}
	if again := must(e.g.Ingest(e.ctx, TranscriptText(text, "call-1", "", nil))); again != d1 {
		t.Fatalf("same text, new document %s", again)
	}
	d2 := must(e.g.Ingest(e.ctx, TranscriptText("Dana: Reach me at dana@acme.com instead.", "call-1", "",
		nil)))
	if d2 == d1 || store.Int(must(e.g.st.Get(e.ctx, docTable, d2)), "revision") != 2 {
		t.Fatalf("a changed text is revision 2")
	}
	if store.Str(must(e.g.st.Get(e.ctx, docTable, d1)), "status") != "superseded" {
		t.Fatal("the first revision is superseded")
	}
	feed := must(e.g.Library().Changes(e.ctx, scope.Default, "", 10))
	if len(feed) != 2 || feed[1].DocID != d2 || feed[1].Previous != d1 {
		t.Fatalf("the feed names the revision that was replaced: %+v", feed)
	}
	vs := must(e.g.st.VersionsOf(e.ctx, "pii_map", store.Str(pii[0], "id")))
	if _, ok := vs[0]["data"].(map[string]any)["original"]; ok {
		t.Fatal("the PII value reached the version log")
	}
}

// TestSegmentsAndChunksKeepOffsetsAfterRedaction checks that segment offsets move with the tokens and that
// chunks carry their segments relative to themselves.
func TestSegmentsAndChunksKeepOffsetsAfterRedaction(t *testing.T) {
	e := open(t)
	raw := TranscriptText("Agent: Hello there.\nDana: We use Bulk Export. Reach me at dana@acme.com.", "call-9",
		"", map[string]any{"date": "2026-05-01"})
	id := must(e.g.Ingest(e.ctx, raw))
	doc := must(e.g.st.Get(e.ctx, docTable, id))
	body := []rune(store.Str(doc, "body"))
	segs := must(e.g.st.Rows(e.ctx, segmentTable, store.Query{Where: expr.Eq("doc_id", id),
		Order: []expr.Order{expr.Asc("idx")}}))
	second := string(body[store.Int(segs[1], "start"):store.Int(segs[1], "end")])
	if !strings.HasPrefix(second, "We use Bulk Export.") || !strings.HasSuffix(second, "].") {
		t.Fatalf("second turn %q", second)
	}
	chunks := must(e.g.Library().Passages(e.ctx, scope.Default, documents.PassageQuery{DocIDs: []string{id},
		Segments: true}))
	if len(chunks) != 1 || chunks[0].Text != string(body) || len(chunks[0].Segments) != 2 {
		t.Fatalf("chunks %+v", chunks)
	}
	if s := chunks[0].Segments[1]; s.Speaker != "Dana" || s.Start != int(store.Int(segs[1], "start")) {
		t.Fatalf("segment %v", s)
	}
	if v := must(e.g.st.VersionsOf(e.ctx, "segments", store.Str(segs[0], "id"))); v[0]["valid_from"] !=
		"2026-05-01" {
		t.Fatalf("a segment is valid from its document's date: %v", v[0]["valid_from"])
	}
}

// TestAFolderIsRead reads a folder: three readable files, one skipped.
func TestAFolderIsRead(t *testing.T) {
	e := open(t)
	dir := folder(t, map[string][]byte{"a.pdf": NotePDF(true), "b.docx": DOCX(),
		"c.txt": []byte(Call), "skip.png": []byte("\x89PNG")})
	e.g.o.Folders = []string{dir}
	ids, failed, err := e.g.SyncDirectory(e.ctx, dir)
	if err != nil || len(failed) != 0 {
		t.Fatalf("failed %v, error %v", failed, err)
	}
	var types []string
	for _, id := range ids {
		types = append(types, store.Str(must(e.g.st.Get(e.ctx, docTable, id)), "source_type"))
	}
	if !reflect.DeepEqual(types, []string{"page", "page", "transcript"}) {
		t.Fatalf("types %v", types)
	}
}

// TestALongTextIsRedactedAtOnce reads a megabyte that has almost an address at every letter.
func TestALongTextIsRedactedAtOnce(t *testing.T) {
	start := time.Now()
	RegexRedactor{}.Redact(strings.Repeat("a.", 1<<19))
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %s", took)
	}
}

// TestNoChunkIsLongerThanTheLimit cuts a talk without speakers, which is one turn on one line, and a body without
// blocks. The chunks hold the whole text and no word is cut.
func TestNoChunkIsLongerThanTheLimit(t *testing.T) {
	var cues strings.Builder
	cues.WriteString("WEBVTT\n\n")
	for i := range 1500 {
		fmt.Fprintf(&cues, "00:%02d:%02d.000 --> 00:%02d:%02d.900\nwe went over plan %d again\n\n", i/60, i%60, i/60,
			i%60, i)
	}
	talk := must(Bytes(t.Context(), "talk.vtt", []byte(cues.String()), ""))
	plain := RawDoc{SourceType: "page", Body: strings.Repeat("some words here\n", 2000)}
	for name, raw := range map[string]RawDoc{"talk": talk, "plain": plain} {
		body, at := []rune(raw.Body), 0
		for _, sp := range makeChunks(raw, maxChunkChars) {
			if sp.Start != at || sp.End-sp.Start > maxChunkChars+1 || !isSpace(body[sp.End-1]) {
				t.Errorf("%s: chunk %v after %d", name, sp, at)
			}
			at = sp.End
		}
		if at != len(body) {
			t.Errorf("%s: the chunks end at %d of %d", name, at, len(body))
		}
	}
}

// TestAPurgeLeavesNoWords purges an upload with a heading and a table. Only the name of its file is left.
func TestAPurgeLeavesNoWords(t *testing.T) {
	e := open(t)
	v := e.drop(t, Drop{Name: "letter.md", Data: []byte("# Dismissal of Jane Doe\n\n| Jane Doe | Reason |\n|---|---|" +
		"\n| a | b |\n\nWords here.\n")})
	must(e.g.DeleteDocument(e.ctx, *v.DocID, "", "", true))
	for _, kind := range []string{"documents", "segments", "chunks", "pii_map", "runs"} {
		for _, r := range must(e.g.st.Range(e.ctx, store.Window{Kind: kind})) {
			if strings.Contains(fmt.Sprint(r), "Jane") {
				t.Errorf("left in %s: %v", kind, r["data"])
			}
		}
	}
	if u := must(e.g.Upload(e.ctx, v.ID)); *u.Title != purged || *u.Name != "letter.md" {
		t.Errorf("the upload shows %q of %q", *u.Title, *u.Name)
	}
}

// The domain as a document store, against the contract of the port.

// Periods and cancellations: what a source says about itself, what others do to it, in whatever order they arrive.

// entry is a source of a test: when it is from, how long it holds and what it cancels.
type entry struct {
	ref, date, from, to string
	cancels             []any
}

// meta is the metadata of an entry.
func (e entry) meta() map[string]any {
	m := map[string]any{"date": e.date, "valid_from": e.from, "valid_to": e.to}
	if e.cancels != nil {
		m["cancels"] = e.cancels
	}
	return m
}

// put stores an entry and returns its id.
func (e *env) put(t *testing.T, s scope.Scope, x entry, body string) string {
	t.Helper()
	return must(must(e.g.For(e.ctx, s)).Ingest(e.ctx, RawDoc{SourceRef: x.ref, SourceType: "entry", Title: x.ref,
		Body: body, Meta: x.meta()}))
}

// periods maps the sources of a scope to the period of their newest document.
func (e *env) periods(t *testing.T, s scope.Scope) map[string]documents.Period {
	t.Helper()
	out := map[string]documents.Period{}
	for _, d := range must(e.g.Library().List(e.ctx, s, documents.Query{Current: true})) {
		out[d.SourceRef] = d.Period
	}
	return out
}

// void is a cancellation that takes a source back.
func void(ref string) map[string]any {
	return map[string]any{"ref": ref, "void": true}
}

// TestTheFeedTellsOfPeriods checks that a cancelled document is announced once, and that a source which comes again
// with the same text and another period keeps its id.
func TestTheFeedTellsOfPeriods(t *testing.T) {
	e := open(t)
	a := e.put(t, scope.Default, entry{ref: "a", date: "2024-01-01"}, "one")
	b := entry{ref: "b", date: "2024-02-01", cancels: []any{"a"}}
	id := e.put(t, scope.Default, b, "two")
	if again := e.put(t, scope.Default, b, "two"); again != id {
		t.Errorf("the same entry again is %s, not %s", again, id)
	}
	b.to = "2024-06-01"
	if again := e.put(t, scope.Default, b, "two"); again != id {
		t.Errorf("another period makes a new document %s", again)
	}
	var got [][2]string
	for _, c := range must(e.g.Library().Changes(e.ctx, scope.Default, "", 0)) {
		got = append(got, [2]string{c.Kind, c.DocID})
	}
	want := [][2]string{{documents.Put, a}, {documents.Put, id}, {documents.Timed, a}, {documents.Timed, id}}
	if !slices.Equal(got, want) {
		t.Errorf("the feed says %v, want %v", got, want)
	}
}

// TestSearchKnowsPeriods asks for passages of a day: a cancelled entry is found before its end and one that was taken
// back is never found.
func TestSearchKnowsPeriods(t *testing.T) {
	e := open(t)
	a := e.put(t, scope.Default, entry{ref: "a", date: "2024-01-01"}, "The harbour is open.")
	e.put(t, scope.Default, entry{ref: "x", date: "2024-01-01"}, "The harbour is haunted.")
	find := func(day string) []string {
		out := []string{}
		for _, h := range must(e.g.Library().Search(e.ctx, scope.Default, documents.SearchQuery{Text: "harbour",
			Methods: []string{documents.Lexical}, At: documents.At{Valid: day}})) {
			out = append(out, h.Document.ID)
		}
		slices.Sort(out)
		return out
	}
	if got := find("2024-03-01"); len(got) != 2 {
		t.Fatalf("before the cancellation: %v", got)
	}
	b := e.put(t, scope.Default, entry{ref: "b", date: "2024-02-01", cancels: []any{"a", void("x")}},
		"The harbour is closed.")
	for day, want := range map[string][]string{"2023-12-31": {}, "2024-01-15": {a}, "2024-02-01": {b},
		"2024-03-01": {b}} {
		if got := find(day); !slices.Equal(got, want) {
			t.Errorf("on %s: %v, want %v", day, got, want)
		}
	}
}

// TestCancellersAtOnce stores entries that cancel each other from many goroutines.
func TestCancellersAtOnce(t *testing.T) {
	e := open(t)
	const n = 24
	errs := make(chan error, n)
	for i := range n {
		go func() {
			x := entry{ref: fmt.Sprintf("e%02d", i), date: fmt.Sprintf("2024-01-%02d", i+1)}
			if i > 0 {
				x.cancels = []any{fmt.Sprintf("e%02d", i-1)}
			}
			_, err := e.g.Ingest(e.ctx, RawDoc{SourceRef: x.ref, SourceType: "entry", Title: x.ref,
				Body: "text of " + x.ref, Meta: x.meta()})
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	for ref, p := range e.periods(t, scope.Default) {
		var i int
		must(fmt.Sscanf(ref, "e%d", &i))
		if want := fmt.Sprintf("2024-01-%02d", i+2); i < n-1 && p.Ended != want {
			t.Errorf("%s ends %q, want %s", ref, p.Ended, want)
		}
	}
}

// The document layer by itself: a file goes in and a question is answered, without a model and without any table of the
// knowledge layer in the database.

// TestTheDocumentLayerAnswersByItself drops a file, searches it, and searches it as it was before it was deleted.
func TestTheDocumentLayerAnswersByItself(t *testing.T) {
	e := open(t)
	v := e.drop(t, Drop{Name: "plans.md", By: "George",
		Data: []byte("# Plans\n\nAcme runs on the Summit plan.\n\n# Support\n\nGlobex asked for bulk export.\n")})
	h := &Handler{G: e.g}
	ask := func(q string, whole bool) []*ingestv1.SearchHit {
		return must(h.Search(e.ctx, connect.NewRequest(&ingestv1.SearchRequest{Query: q, Whole: whole}))).Msg.GetHits()
	}
	hits := ask("which plan is Acme on", false)
	check(t, all(len(hits) > 0), "nothing found")
	p, d := hits[0].GetPassage(), hits[0].GetDocument()
	check(t, all(strings.Contains(p.GetText(), "Summit"), d.GetId() == basic.Deref(v.DocID), d.GetBody() == "",
		hits[0].GetMethods()["lexical"].GetRank() == 1, hits[0].GetMethods()["vector"].GetRank() > 0), "%v", hits)
	check(t, all(len(ask("bulk export", true)) == 1), "whole documents")

	stored := bitemporal.Today()
	_ = must(e.g.DeleteDocument(e.ctx, d.GetId(), "George", "human", false))
	check(t, all(len(ask("Summit plan", false)) == 0), "a deleted document is found")
	past := must(e.g.Library().Search(e.ctx, e.g.st.Scope(), documents.SearchQuery{Text: "Summit plan",
		At: documents.At{Recorded: stored}}))
	check(t, all(len(past) > 0), "the past does not find it")
}

// Tests of dropped files: every format is read into the same kind of source, the work runs on the queue, and what it
// writes follows the rules of the rest of the store (revisions, both time axes, the change feed).

// TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision drops a call twice, then a longer one.
func TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision(t *testing.T) {
	e := open(t)
	a := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(Call)})
	if a.Status != "done" || basic.Deref(a.SourceType) != "transcript" || basic.Deref(a.Revision) != 1 {
		t.Fatalf("first %+v", a)
	}
	b := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(Call)})
	if b.Status != "done" || !b.Duplicate || basic.Deref(b.DocID) != basic.Deref(a.DocID) {
		t.Fatalf("again %+v", b)
	}
	more := Call + "[00:00:40] Dana Agent: Halcyon Freight relies on Bulk Export as well.\n"
	c := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(more)})
	if basic.Deref(c.Revision) != 2 || basic.Deref(c.DocID) == basic.Deref(a.DocID) || c.Duplicate {
		t.Fatalf("changed %+v", c)
	}
	if store.Str(must(e.g.st.Get(e.ctx, docTable, basic.Deref(a.DocID))), "status") != "superseded" {
		t.Fatal("the first revision is superseded")
	}
}

// TestWhatIsRefusedAtTheDoor checks the kinds, the empty file, the size limit and a missing upload.
func TestWhatIsRefusedAtTheDoor(t *testing.T) {
	e := open(t)
	_, err := e.g.Accept(e.ctx, Drop{Name: "photo.png", Data: []byte("\x89PNG")})
	want := "photo.png: this kind of file is not read. Drop pdf, docx, pptx, xlsx, xlsm, csv, tsv, md, markdown, " +
		"txt, text, html, htm, xhtml, vtt, srt, json, jsonl, ndjson."
	if !errors.Is(err, fault.ErrInvalid) || err.Error() != want {
		t.Fatalf("png: %v", err)
	}
	if _, err := e.g.Accept(e.ctx, Drop{Name: "empty.pdf"}); !errors.Is(err, fault.ErrInvalid) ||
		err.Error() != "empty.pdf is empty." {
		t.Fatalf("empty: %v", err)
	}
	e.g.o.MaxMB = 1
	_, err = e.g.Accept(e.ctx, Drop{Name: "big.txt", Data: bytes.Repeat([]byte("x"), 1024*1024+1)})
	if !errors.Is(err, fault.ErrTooLarge) || err.Error() != "big.txt is larger than 1 MB." {
		t.Fatalf("big: %v", err)
	}
	if _, err := e.g.Upload(e.ctx, "nope"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if items := must(e.g.Uploads(e.ctx, nil, 0)).Items; len(items) != 0 {
		t.Fatalf("nothing was recorded: %v", items)
	}
	if CleanName("  ../a\x01b.txt ") != "ab.txt" || CleanName(" / ") != "file" {
		t.Fatal("clean names")
	}
}

// TestUnfinishedUploadsWhoseBytesAreGoneSayDropItAgain runs a job whose bytes were never stored.
func TestUnfinishedUploadsWhoseBytesAreGoneSayDropItAgain(t *testing.T) {
	e := open(t)
	rid := must(e.g.st.Insert(e.ctx, runTable, store.Row{"kind": "upload", "status": "running",
		"started_at": store.Now(),
		"stats":      map[string]any{"stage": "reading"}, "params": map[string]any{"name": "gone.pdf", "size": 1,
			"sha256": strings.Repeat("0", 64), "by": "George", "ref": "upload:gone.pdf", "modified": nil}}))
	p := must(json.Marshal(payload{Upload: rid}))
	if _, err := e.g.o.Jobs.Enqueue(e.ctx, e.g.st.Scope(), jobs.Job{Kind: JobKind, Payload: p}); err != nil {
		t.Fatal(err)
	}
	e.drain(t)
	u := must(e.g.Upload(e.ctx, rid))
	if u.Status != "failed" || !strings.Contains(basic.Deref(u.Error), "Drop it again") {
		t.Fatalf("lost %+v", u)
	}
}

// TestPurgeErasesTheWordsFromTheLog deletes a transcript with purge.
func TestPurgeErasesTheWordsFromTheLog(t *testing.T) {
	e := open(t)
	id := must(e.g.Content(e.ctx, "Dana: Halcyon Freight uses Audit Log. Mail dana@acme.com.", "transcript_text",
		"c3", "Call three", map[string]any{"date": "2026-07-01", "secret": "x"}))
	out := must(e.g.DeleteDocument(e.ctx, id, "dana", "", true))
	if out.PurgedVersions == nil || *out.PurgedVersions < 4 {
		t.Fatalf("purged %v", out.PurgedVersions)
	}
	for _, kind := range []string{"documents", "segments", "chunks", "pii_map"} {
		for _, r := range must(e.g.st.RawRows(e.ctx, store.Versions, store.Query{Where: expr.Eq("kind", kind)})) {
			s := fmt.Sprint(r["data"])
			if strings.Contains(s, "Audit Log") || strings.Contains(s, "Call three") || strings.Contains(s, "secret") {
				t.Fatalf("%s keeps words: %s", kind, s)
			}
		}
	}
	for _, r := range must(e.g.st.RawRows(e.ctx, store.Blobs, store.Query{})) {
		if strings.Contains(store.Str(r, "text"), "Audit Log") {
			t.Fatalf("hashed text left: %v", r)
		}
	}
}

// TestBlobKeysStayInTheScope checks where the bytes of an upload wait.
func TestBlobKeysStayInTheScope(t *testing.T) {
	e := open(t)
	v := must(e.g.Accept(e.ctx, Drop{Name: "call.txt", Data: []byte(Call)}))
	infos := must(e.blobs.List(e.ctx, ""))
	if len(infos) != 1 || !strings.HasPrefix(infos[0].Key, e.g.st.Scope().Key()+"/") ||
		!strings.HasSuffix(infos[0].Key, v.ID) {
		t.Fatalf("keys %v", infos)
	}
}

// Tests of JSON files: one record, several in every form that exports have, and what is refused with a reason.

// TestJSONThatIsNoRecord keeps transcripts and pages what they are, and says why the rest is not read.
func TestJSONThatIsNoRecord(t *testing.T) {
	docs, err := All(t.Context(), "t.json", []byte(`{"id":"T1","turns":[{"speaker":"Ann","text":"Hello there"}]}`), "t")
	if err != nil || len(docs) != 1 || docs[0].SourceType != "transcript" {
		t.Errorf("a transcript became %+v, %v", docs, err)
	}
	for text, why := range map[string]string{`[1,2]`: "no records", `"words"`: "no records", `{"a":1`: "not valid JSON",
		"{\"a\":1}\n{\"a\":": "line 2", `{}`: "empty", `[]`: "no records"} {
		if _, err := All(t.Context(), "x.json", []byte(text), "x"); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v, want %q", text, err, why)
		}
	}
	if _, err := All(t.Context(), "x.jsonl", []byte(strings.Repeat("{\"a\":1}\n", mostRecords+1)), "x"); err == nil ||
		!strings.Contains(err.Error(), "10000 are read") {
		t.Errorf("a file with too many records: %v", err)
	}
}

// Tests of the budget for a process with little memory, and of the turn that files with much in them take.

// TestASmallBudgetRefusesSooner reads a page that the full budget takes with a smaller one.
func TestASmallBudgetRefusesSooner(t *testing.T) {
	page := []byte("<html><body>" + strings.Repeat("<p>a</p>", 200_000) + "</body></html>")
	if _, err := Bytes(context.Background(), "a.html", page, ""); err != nil {
		t.Fatalf("with the full budget: %v", err)
	}
	Allow(64)
	defer Allow(0)
	if _, err := Bytes(context.Background(), "a.html", page, ""); err == nil || err.Error() != tooParts {
		t.Fatalf("with 64 MB: %v, want %q", err, tooParts)
	}
	if len(heavy) != 0 {
		t.Fatal("the refused file kept its turn")
	}
}

// TestPutWithoutAFormat puts content without a format, which still has blocks to read facts from.
func TestPutWithoutAFormat(t *testing.T) {
	e := open(t)
	c := client(t, e)
	turns := must(structpb.NewValue(map[string]any{"turns": []any{map[string]any{"speaker": "Dana", "text": "Hi."}}}))
	for ref, m := range map[string]*ingestv1.PutDocumentRequest{
		"plain": {Content: structpb.NewStringValue("# Plans\nSummit has 26 seats.")},
		"call": {Content: structpb.NewStringValue("Dana: We renew in March.\nLee: Good."),
			Kind: ingestv1.DocKind_DOC_KIND_TRANSCRIPT},
		"turns": {Content: turns}} {
		m.Ref = ref
		id := must(c.PutDocument(e.ctx, connect.NewRequest(m))).Msg.GetId()
		d := must(c.GetDocument(e.ctx, connect.NewRequest(&ingestv1.GetDocumentRequest{Id: id}))).Msg
		check(t, all(len(d.GetBlocks()) > 0, (d.GetBlocks()[0].GetSpeaker() == "Dana") == (ref != "plain")),
			"%s, put without a format: %v", ref, d)
	}
}
