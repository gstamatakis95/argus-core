// Tests of storing documents: redaction and chunking against the first version's output, revisions and idempotence,
// chunks as passages, the text formats and reading a folder (test_core.py, test_uploads.py).

package ingest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse/parsetest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/documents"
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
	want := "unknown format 'docx' (text, transcript_json, vtt, srt, transcript_text, confluence_storage)"
	if !errors.Is(err, ErrInvalid) || err.Error() != want {
		t.Fatalf("unknown format: %v", err)
	}
	docs := must(e.g.Library().List(e.ctx, scope.Default, documents.Query{Current: true}))
	if len(docs) != 6 || docs[0].SourceRef == "" {
		t.Fatalf("documents %v", docs)
	}
}

// TestTheCommandLineReadsTheSameFormats reads a folder: three readable files, one skipped.
func TestTheCommandLineReadsTheSameFormats(t *testing.T) {
	e := open(t)
	dir := t.TempDir()
	files := map[string][]byte{"a.pdf": parsetest.NotePDF(true), "b.docx": parsetest.DOCX(),
		"c.txt": []byte(parsetest.Call), "skip.png": []byte("\x89PNG")}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ids := must(e.g.SyncDirectory(e.ctx, dir))
	var types []string
	for _, id := range ids {
		types = append(types, store.Str(must(e.g.st.Get(e.ctx, docTable, id)), "source_type"))
	}
	if !reflect.DeepEqual(types, []string{"page", "page", "transcript"}) {
		t.Fatalf("types %v", types)
	}
}
