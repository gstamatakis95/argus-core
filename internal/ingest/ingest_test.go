// Tests of storing documents: redaction and chunking against the first version's output, revisions and idempotence,
// chunks as passages, the text formats and reading a folder (test_core.py, test_uploads.py).

package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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
		SourceType string          `json:"source_type"`
		Body       string          `json:"body"`
		Segments   []parse.Segment `json:"segments"`
		Max        int             `json:"max"`
		Spans      [][2]int        `json:"spans"`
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

// TestChunksMatchTheRecording compares chunk spans of transcripts and pages with the first version's.
func TestChunksMatchTheRecording(t *testing.T) {
	for i, c := range loadGolden(t).Chunks {
		raw := parse.RawDoc{SourceType: c.SourceType, Body: c.Body, Segments: c.Segments}
		var got [][2]int
		for _, s := range makeChunks(raw, c.Max) {
			got = append(got, [2]int{s.Start, s.End})
		}
		if !reflect.DeepEqual(got, c.Spans) {
			t.Errorf("case %d (%s, %d): %v, want %v", i, c.SourceType, c.Max, got, c.Spans)
		}
	}
}

// TestIngestRedactsPIIReversiblyAndIsIdempotent is test_core's: tokens replace PII, the map keeps the value, the
// same text is the same document and a change is revision 2.
func TestIngestRedactsPIIReversiblyAndIsIdempotent(t *testing.T) {
	e := open(t)
	text := "Dana: Reach me at dana@acme.com or +1 415 555 0100."
	d1 := must(e.g.Ingest(e.ctx, parse.TranscriptText(text, "call-1", "", nil)))
	doc := must(e.g.st.Get(e.ctx, docTable, d1))
	if b := store.Str(doc, "body"); strings.Contains(b, "dana@acme.com") || !strings.Contains(b, "[EMAIL_") {
		t.Fatalf("body %q", b)
	}
	pii := must(e.g.st.Rows(e.ctx, piiTable, store.Query{}))
	if len(pii) != 2 || store.Str(pii[0], "original") != "dana@acme.com" {
		t.Fatalf("pii map %v", pii)
	}
	if again := must(e.g.Ingest(e.ctx, parse.TranscriptText(text, "call-1", "", nil))); again != d1 {
		t.Fatalf("same text, new document %s", again)
	}
	d2 := must(e.g.Ingest(e.ctx, parse.TranscriptText("Dana: Reach me at dana@acme.com instead.", "call-1", "",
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

// TestDocumentsKnowWhenTheyArrived checks that readers get the time a document was stored, in the order of arrival.
func TestDocumentsKnowWhenTheyArrived(t *testing.T) {
	e := open(t)
	a := must(e.g.Ingest(e.ctx, parse.TranscriptText("Dana: The first call.", "call-1", "", nil)))
	b := must(e.g.Ingest(e.ctx, parse.TranscriptText("Dana: The second call.", "call-2", "", nil)))
	docs := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{}))
	if len(docs) != 2 || docs[0].ID != a || docs[1].ID != b || docs[0].CreatedAt == "" ||
		docs[0].CreatedAt >= docs[1].CreatedAt {
		t.Fatalf("arrived: %+v", docs)
	}
}

// TestSegmentsAndChunksKeepOffsetsAfterRedaction checks that segment offsets move with the tokens and that
// chunks carry their segments relative to themselves.
func TestSegmentsAndChunksKeepOffsetsAfterRedaction(t *testing.T) {
	e := open(t)
	raw := parse.TranscriptText("Agent: Hello there.\nDana: We use Bulk Export. Reach me at dana@acme.com.", "call-9",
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

// TestContentFormats stores each text format and refuses an unknown one with the first version's message.
func TestContentFormats(t *testing.T) {
	e := open(t)
	cases := []struct{ format, content string }{
		{"text", "# Plans\n\nThe Summit plan costs $900."},
		{"transcript_json", `{"id": "call-9", "title": "Call nine", "turns": [{"speaker": "A", "text": "Hi."}]}`},
		{"vtt", "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<v Dana>We renew in March.\n"},
		{"srt", "1\n00:00:01,000 --> 00:00:03,000\nDana: We renew in March.\n"},
		{"transcript_text", "Dana: We renew in March."},
		{"confluence_storage", "<h1>Plans</h1><p>The Summit plan costs $900.</p>"},
	}
	for _, c := range cases {
		id, err := e.g.Content(e.ctx, c.content, c.format, "ref-"+c.format, "", nil)
		if err != nil || id == "" {
			t.Fatalf("%s: %v", c.format, err)
		}
	}
	_, err := e.g.Content(e.ctx, "x", "docx", "r", "", nil)
	want := "unknown format 'docx' (text, transcript_json, vtt, srt, transcript_text, confluence_storage, json)"
	if !errors.Is(err, fault.ErrInvalid) || err.Error() != want {
		t.Fatalf("unknown format: %v", err)
	}
	docs := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{Current: true}))
	if len(docs) != 6 || docs[0].SourceRef == "" {
		t.Fatalf("documents %v", docs)
	}
}

// TestAFolderIsRead reads a folder: three readable files, one skipped.
func TestAFolderIsRead(t *testing.T) {
	e := open(t)
	dir := folder(t, map[string][]byte{"a.pdf": parsetest.NotePDF(true), "b.docx": parsetest.DOCX(),
		"c.txt": []byte(parsetest.Call), "skip.png": []byte("\x89PNG")})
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

// TestNoAddressIsLeftBesideTheBody redacts the title, the headings, the speakers and the metadata of a source as well,
// with the token that the body has.
func TestNoAddressIsLeftBesideTheBody(t *testing.T) {
	e := open(t)
	const address = "jane.doe@example.com"
	page := must(e.g.Content(e.ctx, "# Call with "+address+"\n\nShe is well.\n", "text", "page", "", nil))
	call := must(e.g.Content(e.ctx, `{"title": "Call", "date": "2026-05-01", "attendees": [{"mail": "`+address+`"}],
		"turns": [{"speaker": "`+address+`", "text": "Hello there."}]}`, "transcript_json", "call", "", nil))
	token := piiToken(t, address)
	for _, id := range []string{page, call} {
		doc := must(e.g.st.Get(e.ctx, docTable, id))
		segs := must(e.g.st.Rows(e.ctx, segmentTable, store.Query{Where: expr.Eq("doc_id", id)}))
		said := fmt.Sprint(doc["title"], doc["body"], doc["meta"], segs)
		if strings.Contains(said, address) || strings.Count(said, token) < 2 {
			t.Errorf("stored %s", said)
		}
		if n := len(must(e.g.st.Rows(e.ctx, piiTable, store.Query{Where: expr.Eq("doc_id", id)}))); n == 0 {
			t.Error("the address is not in the map")
		}
	}
	if d := must(e.g.st.Get(e.ctx, docTable, call)); store.Map(d, "meta")["date"] != "2026-05-01" {
		t.Errorf("metadata %v", d["meta"])
	}
}

// piiToken is what stands for a value.
func piiToken(t *testing.T, val string) string {
	t.Helper()
	token, _, _ := RegexRedactor{}.Redact(val)
	return token
}

// TestALongTextIsRedactedAtOnce reads a megabyte that has almost an address at every letter.
func TestALongTextIsRedactedAtOnce(t *testing.T) {
	start := time.Now()
	RegexRedactor{}.Redact(strings.Repeat("a.", 1<<19))
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %s", took)
	}
}

// TestSourcesWithoutAReferenceStayApart stores two texts that nobody named, and the first one again.
func TestSourcesWithoutAReferenceStayApart(t *testing.T) {
	e := open(t)
	put := func(body string) string {
		return must(e.g.Ingest(e.ctx, parse.RawDoc{SourceType: "page", Body: body}))
	}
	first, second := put("first text"), put("second text")
	if put("first text") != first {
		t.Error("the same text is another source")
	}
	for _, id := range []string{first, second} {
		if d := must(e.g.st.Get(e.ctx, docTable, id)); store.Str(d, "status") == superseded {
			t.Errorf("%q was replaced", d["body"])
		}
	}
	for _, words := range []string{"One.", "Two."} {
		must(e.g.Content(e.ctx, `{"turns": [{"speaker": "Dana", "text": "`+words+`"}]}`, "transcript_json", "", "",
			nil))
	}
	if docs := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{Current: true})); len(docs) != 4 {
		t.Errorf("%d sources are current, want 4", len(docs))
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
	talk := must(parse.Bytes(t.Context(), "talk.vtt", []byte(cues.String()), ""))
	plain := parse.RawDoc{SourceType: "page", Body: strings.Repeat("some words here\n", 2000)}
	for name, raw := range map[string]parse.RawDoc{"talk": talk, "plain": plain} {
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
