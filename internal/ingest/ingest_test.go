// Tests of storing documents: redaction and chunking against Python's output, revisions and idempotence, chunks
// as extraction reads them, the text formats and reading a folder (test_core.py, test_uploads.py).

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
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// golden is what testdata/python.json holds: the Python version's redactor and chunker on the same inputs.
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

// loadGolden reads testdata/python.json.
func loadGolden(t *testing.T) golden {
	var g golden
	b, err := os.ReadFile(filepath.Join("testdata", "python.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestRedactorMatchesPython compares bodies, edits, tokens and remapped offsets with Python's.
func TestRedactorMatchesPython(t *testing.T) {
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

// TestChunksMatchPython compares chunk spans of transcripts and pages with Python's.
func TestChunksMatchPython(t *testing.T) {
	for i, c := range loadGolden(t).Chunks {
		raw := parse.RawDoc{SourceType: c.SourceType, Body: c.Body, Segments: c.Segments}
		var got [][2]int
		for _, s := range MakeChunks(raw, c.Max) {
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
	doc := must(e.g.st.Get(e.ctx, Documents, d1))
	if b := store.Str(doc, "body"); strings.Contains(b, "dana@acme.com") || !strings.Contains(b, "[EMAIL_") {
		t.Fatalf("body %q", b)
	}
	pii := must(e.g.st.Rows(e.ctx, PIIMap, store.Query{}))
	if len(pii) != 2 || store.Str(pii[0], "original") != "dana@acme.com" {
		t.Fatalf("pii map %v", pii)
	}
	if again := must(e.g.Ingest(e.ctx, parse.TranscriptText(text, "call-1", "", nil))); again != d1 {
		t.Fatalf("same text, new document %s", again)
	}
	d2 := must(e.g.Ingest(e.ctx, parse.TranscriptText("Dana: Reach me at dana@acme.com instead.", "call-1", "",
		nil)))
	if d2 == d1 || store.Int(must(e.g.st.Get(e.ctx, Documents, d2)), "revision") != 2 {
		t.Fatalf("a changed text is revision 2")
	}
	if store.Str(must(e.g.st.Get(e.ctx, Documents, d1)), "status") != "superseded" {
		t.Fatal("the first revision is superseded")
	}
	if len(e.d.revised) != 1 || e.d.revised[0] != [2]string{d1, d2} {
		t.Fatalf("evidence re-validated: %v", e.d.revised)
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
	docs := must(e.g.Documents(e.ctx, []string{a, b}))
	if docs[a].CreatedAt == "" || docs[a].CreatedAt >= docs[b].CreatedAt {
		t.Fatalf("arrived at %q, then %q", docs[a].CreatedAt, docs[b].CreatedAt)
	}
}

// TestSegmentsAndChunksKeepOffsetsAfterRedaction checks that segment offsets move with the tokens and that
// chunks carry their segments relative to themselves.
func TestSegmentsAndChunksKeepOffsetsAfterRedaction(t *testing.T) {
	e := open(t)
	raw := parse.TranscriptText("Agent: Hello there.\nDana: We use Bulk Export. Reach me at dana@acme.com.", "call-9",
		"", map[string]any{"date": "2026-05-01"})
	id := must(e.g.Ingest(e.ctx, raw))
	doc := must(e.g.st.Get(e.ctx, Documents, id))
	body := []rune(store.Str(doc, "body"))
	segs := must(e.g.st.Rows(e.ctx, Segments, store.Query{Where: expr.Eq("doc_id", id),
		Order: []expr.Order{expr.Asc("idx")}}))
	second := string(body[store.Int(segs[1], "start"):store.Int(segs[1], "end")])
	if !strings.HasPrefix(second, "We use Bulk Export.") || !strings.HasSuffix(second, "].") {
		t.Fatalf("second turn %q", second)
	}
	chunks := must(e.g.LoadChunks(e.ctx, id))
	if len(chunks) != 1 || chunks[0].Text != string(body) || len(chunks[0].Segments) != 2 {
		t.Fatalf("chunks %+v", chunks)
	}
	if chunks[0].DocMeta["title"] != "call-9" || chunks[0].DocMeta["date"] != "2026-05-01" {
		t.Fatalf("doc meta %v", chunks[0].DocMeta)
	}
	if s := chunks[0].Segments[1]; s["speaker"] != "Dana" || s["start"] != int(store.Int(segs[1], "start")) {
		t.Fatalf("segment %v", s)
	}
	if v := must(e.g.st.VersionsOf(e.ctx, "segments", store.Str(segs[0], "id"))); v[0]["valid_from"] !=
		"2026-05-01" {
		t.Fatalf("a segment is valid from its document's date: %v", v[0]["valid_from"])
	}
	if _, err := e.g.LoadChunks(e.ctx, "doc_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing document: %v", err)
	}
}

// TestContentFormats stores each text format and refuses an unknown one with Python's message.
func TestContentFormats(t *testing.T) {
	e := open(t)
	cases := []struct{ format, content string }{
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
	want := "unknown format 'docx' (transcript_json, vtt, srt, transcript_text, confluence_storage)"
	if !errors.Is(err, ErrInvalid) || err.Error() != want {
		t.Fatalf("unknown format: %v", err)
	}
	latest := must(e.g.LatestDocs(e.ctx, false))
	if len(latest) != 5 {
		t.Fatalf("latest %v", latest)
	}
	docs := must(e.g.Documents(e.ctx, append(latest, "doc_nope")))
	if len(docs) != 5 || docs[latest[0]].SourceRef == "" {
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
		types = append(types, store.Str(must(e.g.st.Get(e.ctx, Documents, id)), "source_type"))
	}
	if !reflect.DeepEqual(types, []string{"page", "page", "transcript"}) {
		t.Fatalf("types %v", types)
	}
}
