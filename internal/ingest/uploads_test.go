// Tests of dropped files, ported from test_uploads.py: every format is read into the same kind of source, the
// work runs on the queue, and what it writes follows the rules of the rest of the store (revisions, both time
// axes, the cascade). Extraction and the knowledge domain are fakes.

package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse/parsetest"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/blob"
)

// TestADroppedPDFBecomesASourceWithFacts drops a PDF under a person's name with a file date.
func TestADroppedPDFBecomesASourceWithFacts(t *testing.T) {
	e := open(t)
	models := &commonv1.Models{All: &commonv1.ModelSpec{Model: "opus", Effort: "high"}}
	first := must(e.g.Accept(e.ctx, Drop{Name: `C:\docs\northwind-review.pdf`, Modified: "2026-11-30",
		Data: parsetest.NotePDF(true), By: "George", Models: models}))
	check(t, all(first.Status == "queued", deref(first.Name) == "northwind-review.pdf", deref(first.Kind) == "PDF"),
		"accepted %+v", first)
	e.drain(t)
	u := must(e.g.Upload(e.ctx, first.ID))
	check(t, all(u.Status == "done", u.Stage == "done", deref(u.By) == "George", deref(u.Pages) == 1, !u.Duplicate,
		u.Error == nil), "upload %+v", u)
	check(t, all(deref(u.Facts) >= 5, deref(u.Entities) >= 4, deref(u.Title) == "Northwind Robotics account review"),
		"upload %+v", u)
	check(t, all(deref(u.Run) == "run_pop", len(e.x.models) == 2, e.x.models[1].GetAll().GetModel() == "opus"),
		"the extraction gets the request's models: %v", e.x.models)
	doc := must(e.g.st.Get(e.ctx, Documents, deref(u.DocID)))
	meta := store.Map(doc, "meta")
	up := store.Map(meta, "upload")
	check(t, all(store.Str(doc, "source_ref") == "upload:northwind-review.pdf", meta["date"] == "2026-11-30",
		meta["date_source"] == "file", up["by"] == "George", up["kind"] == "PDF", len(store.Str(up, "sha256")) == 64,
		store.Str(doc, "status") == "extracted"), "document %v", doc)
	vs := must(e.g.st.VersionsOf(e.ctx, "runs", first.ID))
	dv := must(e.g.st.VersionsOf(e.ctx, "documents", deref(u.DocID)))
	check(t, all(len(vs) >= 3, vs[0]["author"] == "George", dv[0]["author"] == "George",
		dv[0]["author_kind"] == "human"), "versions %v / %v", vs, dv)
	left := must(e.blobs.List(e.ctx, ""))
	check(t, all(len(left) == 0), "the bytes waited only until they were read: %v", left)
	listed := must(e.g.Uploads(e.ctx, nil, 0))
	check(t, all(listed.Items[0].ID == first.ID, listed.Accepts[0] == "pdf", listed.MaxMB == 50), "list %+v", listed)
	found := must(e.g.Find(e.ctx, "Northwind", ""))
	check(t, all(len(found) == 1, store.Str(found[0], "id") == deref(u.DocID)), "find %v", found)
}

// TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision drops a call twice, then a longer one.
func TestSameFileAgainIsRecognisedAndAChangedOneIsANewRevision(t *testing.T) {
	e := open(t)
	a := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(parsetest.Call)})
	if a.Status != "done" || deref(a.SourceType) != "transcript" || deref(a.Facts) < 1 || deref(a.Revision) != 1 {
		t.Fatalf("first %+v", a)
	}
	b := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(parsetest.Call)})
	if b.Status != "done" || !b.Duplicate || deref(b.DocID) != deref(a.DocID) || deref(b.Facts) != deref(a.Facts) {
		t.Fatalf("again %+v", b)
	}
	if len(e.x.populated) != 1 {
		t.Fatalf("nothing is extracted twice: %v", e.x.populated)
	}
	more := parsetest.Call + "[00:00:40] Dana Agent: Halcyon Freight relies on Bulk Export as well.\n"
	c := e.drop(t, Drop{Name: "call-halcyon.txt", Data: []byte(more)})
	if deref(c.Revision) != 2 || deref(c.DocID) == deref(a.DocID) || c.Duplicate {
		t.Fatalf("changed %+v", c)
	}
	if store.Str(must(e.g.st.Get(e.ctx, Documents, deref(a.DocID))), "status") != "superseded" {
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
		got[deref(u.Name)] = u
	}
	scan := got["scan.pdf"]
	if scan.Status != "failed" || !strings.Contains(deref(scan.Error), "no text") || scan.DocID != nil {
		t.Fatalf("scan %+v", scan)
	}
	for _, n := range []string{"review.docx", "deck.pptx", "call.txt"} {
		if got[n].Status != "done" || deref(got[n].Facts) < 1 {
			t.Fatalf("%s: %+v", n, got[n])
		}
	}
	docx := must(e.g.st.Get(e.ctx, Documents, deref(got["review.docx"].DocID)))
	if store.Map(docx, "meta")["date"] != "2026-09-14" || got["review.docx"].At == nil {
		t.Fatalf("the Word file is dated by its own properties: %v", docx["meta"])
	}
}

// TestWhatIsRefusedAtTheDoor checks the kinds, the empty file, the size limit and a missing upload.
func TestWhatIsRefusedAtTheDoor(t *testing.T) {
	e := open(t)
	_, err := e.g.Accept(e.ctx, Drop{Name: "photo.png", Data: []byte("\x89PNG")})
	want := "photo.png: this kind of file is not read. Drop pdf, docx, pptx, md, markdown, txt, text, html, htm, " +
		"xhtml, vtt, srt, json."
	if !errors.Is(err, ErrInvalid) || err.Error() != want {
		t.Fatalf("png: %v", err)
	}
	if _, err := e.g.Accept(e.ctx, Drop{Name: "empty.pdf"}); !errors.Is(err, ErrInvalid) ||
		err.Error() != "empty.pdf is empty." {
		t.Fatalf("empty: %v", err)
	}
	e.g.o.MaxMB = 1
	_, err = e.g.Accept(e.ctx, Drop{Name: "big.txt", Data: bytes.Repeat([]byte("x"), 1024*1024+1)})
	if !errors.Is(err, ErrTooLarge) || err.Error() != "big.txt is larger than 1 MB." {
		t.Fatalf("big: %v", err)
	}
	if _, err := e.g.Upload(e.ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if items := must(e.g.Uploads(e.ctx, nil, 0)).Items; len(items) != 0 {
		t.Fatalf("nothing was recorded: %v", items)
	}
	if CleanName("  ../a\x01b.txt ") != "ab.txt" || CleanName(" / ") != "file" {
		t.Fatal("clean names")
	}
}

// TestWithNoOntologyFilesWaitUntilThereIsEnoughToProposeOne keeps the first file pending and reads it with the
// files that let discovery propose an ontology.
func TestWithNoOntologyFilesWaitUntilThereIsEnoughToProposeOne(t *testing.T) {
	e := open(t)
	e.x.ontology, e.x.proposeAt = false, 3
	one := e.drop(t, Drop{Name: "review.docx", Data: parsetest.DOCX()})
	if one.Status != "done" || !one.Pending || deref(one.Facts) != 0 || !strings.Contains(deref(one.Note),
		"no ontology") || one.DocID == nil {
		t.Fatalf("pending %+v", one)
	}
	e.drop(t, Drop{Name: "a.md", Data: []byte("# Accounts\n\n| Customer | Plan | Seats |\n|---|---|---|\n" +
		"| Acme Corp | Summit | 250 |\n| Globex | Launch | 40 |\n")})
	last := e.drop(t, Drop{Name: "c.pdf", Data: parsetest.NotePDF(true)})
	if last.Status != "done" || last.Pending || !e.x.ontology {
		t.Fatalf("last %+v", last)
	}
	if n := len(e.x.discovered[len(e.x.discovered)-1]); n != 3 {
		t.Fatalf("with no ontology discovery looks at everything unread, %d documents", n)
	}
	again := must(e.g.Upload(e.ctx, one.ID))
	if again.Pending || again.Note != nil || deref(again.Facts) < 1 {
		t.Fatalf("read since: %+v", again)
	}
}

// TestExtractionFailureAndDiscoveryNote fails population and checks the reason a person reads.
func TestExtractionFailureAndDiscoveryNote(t *testing.T) {
	e := open(t)
	e.x.failPop = "backend unavailable\ntraceback ..."
	u := e.drop(t, Drop{Name: "call.txt", Data: []byte(parsetest.Call)})
	if u.Status != "failed" || deref(u.Error) != "The file was stored, but extraction failed: backend unavailable" {
		t.Fatalf("failed %+v", u)
	}
}

// TestUnfinishedUploadsWhoseBytesAreGoneSayDropItAgain runs a job whose bytes were never stored.
func TestUnfinishedUploadsWhoseBytesAreGoneSayDropItAgain(t *testing.T) {
	e := open(t)
	rid := must(e.g.st.Insert(e.ctx, Runs, store.Row{"kind": "upload", "status": "running", "started_at": store.Now(),
		"stats": map[string]any{"stage": "reading"}, "params": map[string]any{"name": "gone.pdf", "size": 1,
			"sha256": strings.Repeat("0", 64), "by": "George", "ref": "upload:gone.pdf", "modified": nil}}))
	p := must(json.Marshal(payload{Upload: rid, Extract: true}))
	if _, err := jobs.Enqueue(e.ctx, e.g.o.Jobs, e.g.st.Scope(), jobs.Job{Kind: JobKind, Payload: p}); err != nil {
		t.Fatal(err)
	}
	e.drain(t)
	u := must(e.g.Upload(e.ctx, rid))
	if u.Status != "failed" || !strings.Contains(deref(u.Error), "Drop it again") {
		t.Fatalf("lost %+v", u)
	}
}

// TestRemovingAnUploadedSourceTakesItsFactsWithIt deletes every revision, keeps the history and purges.
func TestRemovingAnUploadedSourceTakesItsFactsWithIt(t *testing.T) {
	e := open(t)
	u := e.drop(t, Drop{Name: "northwind-review.pdf", Data: parsetest.NotePDF(true)})
	id := deref(u.DocID)
	before := store.Now()
	time.Sleep(2 * time.Millisecond)
	out := must(e.g.DeleteDocument(e.ctx, id, "George", "", false))
	if len(out.Documents) != 1 || int64(out.FactsRetracted) != deref(u.Facts) || out.PurgedVersions != nil {
		t.Fatalf("deletion %+v", out)
	}
	if d := must(e.g.st.Get(e.ctx, Documents, id)); d != nil {
		t.Fatal("the document left current belief")
	}
	if n := must(e.g.st.Count(e.ctx, Chunks, expr.Eq("doc_id", id))); n != 0 {
		t.Fatalf("%d chunks left", n)
	}
	if found := must(e.g.Find(e.ctx, "Northwind", "")); len(found) != 0 {
		t.Fatalf("still found: %v", found)
	}
	past := must(e.g.st.Get(store.WithView(e.ctx, bitemporal.Point{TxAt: before}), Documents, id))
	if !strings.Contains(store.Str(past, "body"), "Northwind") {
		t.Fatal("the text is still readable as of before the deletion")
	}
	if vs := must(e.g.st.VersionsOf(e.ctx, "documents", id)); vs[len(vs)-1]["tx_to"] == nil {
		t.Fatal("the last version is closed on the transaction axis")
	}
	if _, err := e.g.DeleteDocument(e.ctx, id, "", "", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("twice: %v", err)
	}
}

// TestPurgeErasesTheWordsFromTheLog deletes a transcript with purge.
func TestPurgeErasesTheWordsFromTheLog(t *testing.T) {
	e := open(t)
	id := must(e.g.Content(e.ctx, "Dana: Halcyon Freight uses Audit Log. Mail dana@acme.com.", "transcript_text",
		"c3", "Call three", map[string]any{"date": "2026-07-01", "secret": "x"}))
	out := must(e.g.DeleteDocument(e.ctx, id, "dana", "", true))
	if out.PurgedVersions == nil || *out.PurgedVersions < 5 {
		t.Fatalf("purged %v", out.PurgedVersions)
	}
	for _, kind := range []string{"documents", "segments", "chunks", "pii_map"} {
		rows, err := e.g.st.DB().Pool.Query(e.ctx, "SELECT data::text FROM versions WHERE kind = $1", kind)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(s, "Audit Log") || strings.Contains(s, "Call three") || strings.Contains(s, "secret") {
				t.Fatalf("%s keeps words: %s", kind, s)
			}
		}
		rows.Close()
	}
	var n int
	if err := e.g.st.DB().Pool.QueryRow(e.ctx, "SELECT count(*) FROM blobs WHERE text LIKE '%Audit Log%'").Scan(
		&n); err != nil || n != 0 {
		t.Fatalf("hashed text left: %d %v", n, err)
	}
}

// TestBlobKeysStayInTheScope checks where the bytes of an upload wait.
func TestBlobKeysStayInTheScope(t *testing.T) {
	e := open(t)
	e.x.ontology = false
	v := must(e.g.Accept(e.ctx, Drop{Name: "call.txt", Data: []byte(parsetest.Call)}))
	infos := must(e.blobs.List(e.ctx, ""))
	if len(infos) != 1 || !blob.InScope(e.g.st.Scope(), infos[0].Key) || !strings.HasSuffix(infos[0].Key, v.ID) {
		t.Fatalf("keys %v", infos)
	}
}
