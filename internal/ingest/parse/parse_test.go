// Tests of the readers: every format against what the first version's reader returns for the same file
// (testdata/recorded.json was written by the first version's files.parse_bytes over testdata/cases and
// data/samples/drop), and the reading tests of tests/test_uploads.py and tests/test_core.py.

package parse_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
)

// golden is one file as the first version's reader returned it.
type golden struct {
	Error      string           `json:"error"`
	SourceType string           `json:"source_type"`
	SourceRef  string           `json:"source_ref"`
	Title      string           `json:"title"`
	Body       string           `json:"body"`
	Segments   []map[string]any `json:"segments"`
	Meta       map[string]any   `json:"meta"`
}

// segMap renders a segment as the golden file does.
func segMap(s parse.Segment) map[string]any {
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"speaker", "role", "heading", "t_start"} {
		if m[k] == nil {
			m[k] = ""
		}
	}
	if m["meta"] == nil {
		m["meta"] = map[string]any{}
	}
	return m
}

// TestMatchesTheRecording reads every file both readers have seen and compares the results field by field. The reader
// that was recorded knew no spreadsheets, and TestAnExcelFileAsAProgramWritesIt is the test of those.
func TestMatchesTheRecording(t *testing.T) {
	raw, err := os.ReadFile("testdata/recorded.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]golden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	paths, _ := filepath.Glob("testdata/cases/*")
	samples, _ := filepath.Glob("../../../data/samples/drop/*")
	for _, p := range append(paths, samples...) {
		name := filepath.Base(p)
		if parse.KindOf(name) == "Spreadsheet" {
			continue
		}
		w, ok := want[name]
		if !ok {
			t.Fatalf("no golden output for %s", name)
		}
		data, _ := os.ReadFile(p)
		got, err := parse.Bytes(context.Background(), name, data, "")
		if w.Error != "" {
			if err == nil || err.Error() != w.Error {
				t.Errorf("%s: want error %q, got %v", name, w.Error, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		compare(t, name, w, got)
	}
}

// compare checks one file's fields.
func compare(t *testing.T, name string, w golden, got parse.RawDoc) {
	t.Helper()
	if got.SourceType != w.SourceType || got.SourceRef != w.SourceRef || got.Title != w.Title {
		t.Errorf("%s: kind/ref/title %q %q %q, want %q %q %q", name, got.SourceType, got.SourceRef, got.Title,
			w.SourceType, w.SourceRef, w.Title)
	}
	if got.Body != w.Body {
		t.Errorf("%s: body\n%s\nwant\n%s", name, got.Body, w.Body)
	}
	gm, _ := json.Marshal(got.Meta)
	wm, _ := json.Marshal(w.Meta)
	if string(gm) != string(wm) {
		t.Errorf("%s: meta %s, want %s", name, gm, wm)
	}
	segs := make([]map[string]any, len(got.Segments))
	for i, s := range got.Segments {
		segs[i] = segMap(s)
	}
	gs, _ := json.Marshal(segs)
	ws, _ := json.Marshal(w.Segments)
	if string(gs) != string(ws) {
		t.Errorf("%s: segments\n%s\nwant\n%s", name, gs, ws)
	}
}

// lines splits a body into its lines.
func lines(body string) []string {
	return strings.Split(body, "\n")
}

// expect fails the test with a message when a condition does not hold.
func expect(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

// TestPDFKeepsHeadingsParagraphsAndTables ports test_pdf_keeps_headings_paragraphs_and_tables.
func TestPDFKeepsHeadingsParagraphsAndTables(t *testing.T) {
	raw, err := parse.Bytes(context.Background(), "northwind-review.pdf", parsetest.NotePDF(true), "")
	if err != nil {
		t.Fatal(err)
	}
	ls := lines(raw.Body)
	expect(t, raw.SourceType == "page", "kind %q", raw.SourceType)
	expect(t, raw.Title == "Northwind Robotics account review", "title %q", raw.Title)
	expect(t, raw.Meta["pages"] == 1 && raw.Meta["format"] == "pdf", "meta %v", raw.Meta)
	expect(t, ls[0] == "# Northwind Robotics account review", "first line %q", ls[0])
	expect(t, slices.Contains(ls, "## Open tickets"), "no second heading in %q", raw.Body)
	expect(t, slices.Contains(ls, "Northwind Robotics relies on Smart Routing. Northwind Robotics operates out of "+
		"the EMEA territory. Priya Nakamura works at Northwind Robotics."), "paragraph not joined: %q", raw.Body)
	prose := 0
	for _, ln := range ls {
		if ln != "" && !strings.HasPrefix(ln, "#") && !strings.HasPrefix(ln, "|") {
			prose++
		}
	}
	expect(t, prose == 3, "want 3 paragraphs, got %d", prose)
	expect(t, slices.Contains(ls, "| Northwind Robotics | Summit | EMEA | 320 |"), "row missing: %q", raw.Body)
	expect(t, slices.Contains(ls, "| Customer | Plan | Region | Seats |"), "header missing: %q", raw.Body)
	var table, last parse.Segment
	for _, s := range raw.Segments {
		if s.Kind == "table" && table.Kind == "" {
			table = s
		}
		if s.Kind == "section" {
			last = s
		}
	}
	want := map[string]any{"header": []any{"Customer", "Plan", "Region", "Seats"}, "n_rows": 2}
	expect(t, reflect.DeepEqual(table.Meta, want), "table meta %v", table.Meta)
	expect(t, strings.HasSuffix(table.Heading, "Open tickets"), "table heading %q", table.Heading)
	expect(t, strings.HasPrefix(string([]rune(raw.Body)[table.Start:table.End]), "| Customer"), "table span")
	expect(t, strings.HasSuffix(last.Heading, "> Open tickets"), "last section %q", last.Heading)
}

// TestPDFWithoutHeadingsIsCutByPage ports test_pdf_without_headings_is_cut_by_page_and_loses_running_heads.
func TestPDFWithoutHeadingsIsCutByPage(t *testing.T) {
	var pages [][]parsetest.Text
	for n := 1; n <= 4; n++ {
		p := []parsetest.Text{{X: 72, Y: 760, Size: 11, S: "ACME INTERNAL"}}
		body := parsetest.Wrap(strings.Repeat(fmt.Sprintf("Halcyon Freight relies on Smart Routing in region %d. ",
			n), 3), 62)
		for i, ln := range body {
			p = append(p, parsetest.Text{X: 72, Y: 700 - 14*float64(i), Size: 11, S: ln})
		}
		pages = append(pages, append(p, parsetest.Text{X: 300, Y: 30, Size: 11, S: fmt.Sprintf("Page %d of 4", n)}))
	}
	raw, err := parse.Bytes(context.Background(), "scan.pdf", parsetest.PDF(pages), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw.Body, "ACME INTERNAL") || strings.Contains(raw.Body, "of 4") {
		t.Fatalf("running heads kept: %q", raw.Body)
	}
	var heads []string
	for _, s := range raw.Segments {
		heads = append(heads, s.Heading)
	}
	if !reflect.DeepEqual(heads, []string{"Page 1", "Page 2", "Page 3", "Page 4"}) ||
		!reflect.DeepEqual(raw.Segments[2].Meta, map[string]any{"page": 3}) {
		t.Fatalf("segments %+v", raw.Segments)
	}
	s := raw.Segments[1]
	if n := strings.Count(string([]rune(raw.Body)[s.Start:s.End]), "\n"); n != 1 {
		t.Fatalf("one paragraph per page, got %d lines", n)
	}
}

// TestUnreadableFilesSayWhy ports test_pdf_that_cannot_be_read_says_why.
func TestUnreadableFilesSayWhy(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"scan.pdf", parsetest.PDF([][]parsetest.Text{{}}), "no text"},
		{"broken.pdf", []byte("%PDF-1.4 this is not a pdf at all"), "could not be read as a PDF"},
		{"photo.png", []byte("\x89PNG"), "not a kind of file"},
		{"old.docx", []byte("\xd0\xcf\x11\xe0 legacy word"), "Old binary formats"},
		{"empty.txt", nil, "This file is empty."},
	}
	for _, c := range cases {
		_, err := parse.Bytes(context.Background(), c.name, c.data, "")
		var u *parse.Unreadable
		if !errors.As(err, &u) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// utf16LE encodes text in UTF-16: a byte-order mark, then little-endian units.
func utf16LE(s string) []byte {
	out := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

// read parses a file and fails the test when it cannot.
func read(t *testing.T, name string, data []byte) parse.RawDoc {
	t.Helper()
	r, err := parse.Bytes(context.Background(), name, data, "")
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

// TestWordSlidesMarkdownHTMLAndText ports test_word_slides_markdown_html_and_text.
func TestWordSlidesMarkdownHTMLAndText(t *testing.T) {
	d := read(t, "Northwind review.docx", parsetest.DOCX())
	expect(t, strings.HasPrefix(d.Body, "# Northwind Robotics account review\n"), "docx %q", d.Body)
	expect(t, strings.Contains(d.Body, "## Open tickets\n"), "docx %q", d.Body)
	expect(t, d.Meta["date"] == "2026-09-14", "docx date %v", d.Meta)
	expect(t, strings.Contains(d.Body, "| Halcyon Freight | Launch | APAC | 85 |"), "docx %q", d.Body)
	expect(t, strings.Contains(d.Body, "Northwind Robotics relies on Smart Routing."), "docx %q", d.Body)
	s := read(t, "deck.pptx", parsetest.PPTX())
	expect(t, s.Body == "## Renewal plan\nNorthwind Robotics relies on Smart Routing.\n", "pptx %q", s.Body)
	expect(t, s.Meta["slides"] == 1 && s.Title == "Renewal plan", "pptx %v %q", s.Meta, s.Title)
	md := read(t, "notes.md", []byte("# Plans\n\nSummit is a plan.\n\n```\n# not a heading\n```\n\n## Regions\n\n"+
		"| Region | Lead |\n|---|---|\n| EMEA | Priya |\n"))
	var heads []string
	for _, x := range md.Segments {
		if x.Kind == "section" {
			heads = append(heads, x.Heading)
		}
	}
	expect(t, reflect.DeepEqual(heads, []string{"Plans", "Plans > Regions"}), "md sections %v", heads)
	expect(t, strings.Contains(md.Body, "# not a heading") && md.Title == "Plans", "md %q", md.Body)
	h := read(t, "page.html", []byte("<!doctype html><html><head><title>Plans page</title><style>p{}</style></head>"+
		"<body><nav>Home</nav><h1>Plans</h1><p>Summit is a plan.</p><section>Loose words in a section.</section>"+
		"</body></html>"))
	expect(t, h.Title == "Plans page", "html title %q", h.Title)
	expect(t, strings.Contains(h.Body, "Summit is a plan.") && strings.Contains(h.Body, "Loose words in a section."),
		"html %q", h.Body)
	expect(t, !strings.Contains(h.Body, "Home") && !strings.Contains(strings.ToLower(h.Body), "doctype"),
		"html %q", h.Body)
	prose := read(t, "readme.txt", utf16LE("Note: this is prose.\nSummit is a plan.\n\nWarning: prices change.\n"))
	expect(t, prose.SourceType == "page" && strings.Contains(prose.Body, "Summit is a plan."), "prose %q", prose.Body)
	checkCall(t, read(t, "call-halcyon.txt", []byte(parsetest.Call)))
	j := read(t, "c.json", []byte(`{"id": "call-9", "title": "Call nine", "turns": [{"speaker": "A", "text": "Hi."}]}`))
	expect(t, j.SourceRef == "call-9", "json ref %q", j.SourceRef)
}

// checkCall checks the transcript read from a text file.
func checkCall(t *testing.T, call parse.RawDoc) {
	t.Helper()
	var who []string
	for _, x := range call.Segments {
		who = append(who, x.Speaker)
	}
	if call.SourceType != "transcript" || !reflect.DeepEqual(who, []string{"Dana Agent", "Sam Rivera", "Dana Agent",
		"Sam Rivera"}) || call.Segments[1].TStart != "00:00:09" || !strings.Contains(call.Body,
		"It has been slow since Monday, mostly in the mornings.") || call.Title != "call halcyon" {
		t.Fatalf("call %q %v %+v", call.Title, who, call.Segments)
	}
}

// TestTranscriptAndPageParsingKeepOffsets ports test_transcript_and_page_parsing_keep_offsets.
func TestTranscriptAndPageParsingKeepOffsets(t *testing.T) {
	raw := parse.TranscriptText("Agent: Hello there.\nDana: We use Bulk Export. Reach me at dana@acme.com.", "call-9",
		"", nil)
	span := func(r parse.RawDoc, s parse.Segment) string { return string([]rune(r.Body)[s.Start:s.End]) }
	if len(raw.Segments) != 2 || raw.Segments[0].Speaker != "Agent" || raw.Segments[1].Speaker != "Dana" ||
		!strings.Contains(span(raw, raw.Segments[1]), "Bulk Export") ||
		!strings.Contains(span(raw, raw.Segments[0]), "Hello") {
		t.Fatalf("transcript %+v", raw.Segments)
	}
	page := parse.ConfluenceStorage("<h1>Plans</h1><p>The Summit plan costs $900.</p><table><tr><th>Plan</th>"+
		"<th>Price</th></tr><tr><td>Summit</td><td>$900</td></tr></table>", "p1", "Plans", nil)
	hasTable := false
	for _, s := range page.Segments {
		hasTable = hasTable || s.Kind == "table"
	}
	if !strings.Contains(page.Body, "| Summit | $900 |") || !hasTable {
		t.Fatalf("page %q", page.Body)
	}
	vtt := parse.VTTSRT("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<v Dana>We renew in March.\n", "v1", "", nil)
	if vtt.Segments[0].Speaker != "Dana" || !strings.Contains(vtt.Body, "renew") {
		t.Fatalf("vtt %+v", vtt)
	}
}

// TestOffsetsCountCodePoints checks that offsets count characters, not bytes, as the first version's do.
func TestOffsetsCountCodePoints(t *testing.T) {
	raw := parse.TranscriptText("Zoë: Ça va très bien.\nAnn: ok", "c", "", nil)
	if s := raw.Segments[0]; s.Start != 5 || string([]rune(raw.Body)[s.Start:s.End]) != "Ça va très bien." {
		t.Fatalf("segment %+v of %q", s, raw.Body)
	}
}

// TestJSONTranscriptKeepsWords checks that the words of an exported transcript stay as they are, and that the segments
// still point at them.
func TestJSONTranscriptKeepsWords(t *testing.T) {
	said := []string{" Two  spaces,\n\nand a break. ", "é\tFine.\n"}
	raw := parse.TranscriptJSON(map[string]any{"turns": []any{map[string]any{"speaker": "Ann", "text": said[0]},
		map[string]any{"speaker": "Bob", "text": " \n"}, map[string]any{"speaker": "Bob", "text": said[1]}}}, "chat")
	if len(raw.Segments) != 2 {
		t.Fatalf("segments %+v", raw.Segments)
	}
	for i, s := range raw.Segments {
		if got := string([]rune(raw.Body)[s.Start:s.End]); got != said[i] {
			t.Errorf("%q, not %q", got, said[i])
		}
	}
}
