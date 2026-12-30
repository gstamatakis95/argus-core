// Tests of dropped files: every format is read into the same kind of source, the work runs on the queue, and what it
// writes follows the rules of the rest of the store (revisions, both time axes, the change feed).

package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// TestADroppedPDFBecomesASource drops a PDF under a person's name with a file date.
func TestADroppedPDFBecomesASource(t *testing.T) {
	e := open(t)
	first := must(e.g.Accept(e.ctx, Drop{Name: `C:\docs\northwind-review.pdf`, Modified: "2026-11-30",
		Data: parsetest.NotePDF(true), By: "George"}))
	check(t, all(first.Status == "queued", basic.Deref(first.Name) == "northwind-review.pdf",
		basic.Deref(first.Kind) == "PDF"),
		"accepted %+v", first)
	e.drain(t)
	u := must(e.g.Upload(e.ctx, first.ID))
	check(t, all(u.Status == "done", u.Stage == "done", basic.Deref(u.By) == "George", basic.Deref(u.Pages) == 1,
		!u.Duplicate,
		u.Error == nil), "upload %+v", u)
	check(t, all(basic.Deref(u.Title) == "Northwind Robotics account review"), "upload %+v", u)
	doc := must(e.g.st.Get(e.ctx, docTable, basic.Deref(u.DocID)))
	meta := store.Map(doc, "meta")
	up := store.Map(meta, "upload")
	check(t, all(store.Str(doc, "source_ref") == "upload:northwind-review.pdf", meta["date"] == "2026-11-30",
		meta["date_source"] == "file", up["by"] == "George", up["kind"] == "PDF", len(store.Str(up, "sha256")) == 64,
		store.Str(doc, "status") == "chunked"), "document %v", doc)
	vs := must(e.g.st.VersionsOf(e.ctx, "runs", first.ID))
	dv := must(e.g.st.VersionsOf(e.ctx, "documents", basic.Deref(u.DocID)))
	check(t, all(len(vs) >= 3, vs[0]["author"] == "George", dv[0]["author"] == "George",
		dv[0]["author_kind"] == "human"), "versions %v / %v", vs, dv)
	left := must(e.blobs.List(e.ctx, ""))
	check(t, all(len(left) == 0), "the bytes waited only until they were read: %v", left)
	listed := must(e.g.Uploads(e.ctx, nil, 0))
	check(t, all(listed.Items[0].ID == first.ID, listed.Accepts[0] == "pdf", listed.MaxMB == 50), "list %+v", listed)
	found := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{Text: "Northwind"}))
	check(t, all(len(found) == 1, found[0].ID == basic.Deref(u.DocID)), "find %v", found)
}

// TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision drops a call twice, then a longer one.
func TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision(t *testing.T) {
	e := open(t)
	a := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(parsetest.Call)})
	if a.Status != "done" || basic.Deref(a.SourceType) != "transcript" || basic.Deref(a.Revision) != 1 {
		t.Fatalf("first %+v", a)
	}
	b := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(parsetest.Call)})
	if b.Status != "done" || !b.Duplicate || basic.Deref(b.DocID) != basic.Deref(a.DocID) {
		t.Fatalf("again %+v", b)
	}
	more := parsetest.Call + "[00:00:40] Dana Agent: Halcyon Freight relies on Bulk Export as well.\n"
	c := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(more)})
	if basic.Deref(c.Revision) != 2 || basic.Deref(c.DocID) == basic.Deref(a.DocID) || c.Duplicate {
		t.Fatalf("changed %+v", c)
	}
	if store.Str(must(e.g.st.Get(e.ctx, docTable, basic.Deref(a.DocID))), "status") != "superseded" {
		t.Fatal("the first revision is superseded")
	}
}

// TestABadFileDoesNotStopTheRest drops four files, one of them a PDF with no text.
func TestABadFileDoesNotStopTheRest(t *testing.T) {
	e := open(t)
	files := []Drop{{Name: "review.docx", Data: parsetest.DOCX()}, {Name: "scan.pdf", Data: parsetest.PDF(nil)},
		{Name: "deck.pptx", Data: parsetest.PPTX()}, {Name: "call.txt", Data: []byte(parsetest.Call)}}
	var ids []string
	for _, f := range files {
		ids = append(ids, must(e.g.Accept(e.ctx, f)).ID)
	}
	e.drain(t)
	got := map[string]UploadView{}
	for _, u := range must(e.g.Uploads(e.ctx, ids, 0)).Items {
		got[basic.Deref(u.Name)] = u
	}
	scan := got["scan.pdf"]
	if scan.Status != "failed" || !strings.Contains(basic.Deref(scan.Error), "no text") || scan.DocID != nil {
		t.Fatalf("scan %+v", scan)
	}
	for _, n := range []string{"review.docx", "deck.pptx", "call.txt"} {
		if got[n].Status != "done" || got[n].DocID == nil {
			t.Fatalf("%s: %+v", n, got[n])
		}
	}
	docx := must(e.g.st.Get(e.ctx, docTable, basic.Deref(got["review.docx"].DocID)))
	if store.Map(docx, "meta")["date"] != "2026-09-14" || got["review.docx"].At == nil {
		t.Fatalf("the Word file is dated by its own properties: %v", docx["meta"])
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

// TestRemovingAnUploadedSource deletes every revision, keeps the history and purges.
func TestRemovingAnUploadedSource(t *testing.T) {
	e := open(t)
	u := e.drop(t, Drop{Name: "northwind-review.pdf", Data: parsetest.NotePDF(true)})
	id := basic.Deref(u.DocID)
	before := store.Now()
	time.Sleep(2 * time.Millisecond)
	out := must(e.g.DeleteDocument(e.ctx, id, "George", "", false))
	if len(out.Documents) != 1 || out.PurgedVersions != nil {
		t.Fatalf("deletion %+v", out)
	}
	if d := must(e.g.st.Get(e.ctx, docTable, id)); d != nil {
		t.Fatal("the document left current belief")
	}
	if n := must(e.g.st.Count(e.ctx, chunkTable, expr.Eq("doc_id", id))); n != 0 {
		t.Fatalf("%d chunks left", n)
	}
	if found := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{Text: "Northwind"})); len(found) != 0 {
		t.Fatalf("still found: %v", found)
	}
	past := must(e.g.st.Get(store.WithView(e.ctx, bitemporal.Point{TxAt: before}), docTable, id))
	if !strings.Contains(store.Str(past, "body"), "Northwind") {
		t.Fatal("the text is still readable as of before the deletion")
	}
	if vs := must(e.g.st.VersionsOf(e.ctx, "documents", id)); vs[len(vs)-1]["tx_to"] == nil {
		t.Fatal("the last version is closed on the transaction axis")
	}
	if _, err := e.g.DeleteDocument(e.ctx, id, "", "", false); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("twice: %v", err)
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
	v := must(e.g.Accept(e.ctx, Drop{Name: "call.txt", Data: []byte(parsetest.Call)}))
	infos := must(e.blobs.List(e.ctx, ""))
	if len(infos) != 1 || !strings.HasPrefix(infos[0].Key, e.g.st.Scope().Key()+"/") ||
		!strings.HasSuffix(infos[0].Key, v.ID) {
		t.Fatalf("keys %v", infos)
	}
}
