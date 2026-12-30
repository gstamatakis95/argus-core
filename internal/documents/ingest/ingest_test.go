// Tests of files made to hurt: small ones that describe enormous ones, nesting without end, and broken ones. Whatever a
// file says, reading it ends soon, with a document or with a reason, and never with a panic.

package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
)

// soon is how long any of the files here may take, with room for a slow machine and the race detector.
const soon = 90 * time.Second

// hostile is one file and what reading it has to give: a part of the reason, or a part of the body.
type hostile struct {
	name string
	data []byte
	err  string
	body string
}

// readAll reads every file and checks how it ends.
func readAll(t *testing.T, cases map[string]hostile) {
	t.Helper()
	for what, c := range cases {
		t.Run(what, func(t *testing.T) {
			began := time.Now()
			raw, err := ingest.Bytes(context.Background(), c.name, c.data, "")
			if took := time.Since(began); took > soon {
				t.Errorf("took %v", took)
			}
			var bad *ingest.Unreadable
			switch {
			case c.err != "" && (!errors.As(err, &bad) || !strings.Contains(err.Error(), c.err)):
				t.Errorf("got %v, want a refusal with %q", err, c.err)
			case c.err == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.err == "" && !strings.Contains(raw.Body, c.body):
				t.Errorf("%q is not in the body", c.body)
			}
		})
	}
}

const (
	catalog = "<< /Type /Catalog /Pages 2 0 R >>"
	onePage = "<< /Type /Pages /Kids [5 0 R] /Count 1 >>"
	plain   = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"
	words   = "BT /F1 12 Tf 72 700 Td (Enough words to be read as text) Tj ET"
	leaf    = "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R " +
		"/Resources << /Font << /F1 3 0 R >> /XObject << /X 6 0 R >> >> >>"
	flate = "/Filter /FlateDecode"
)

// pdfOf makes a PDF of one page with a font and a content stream, and more objects from number 6 on.
func pdfOf(font, content string, more ...string) []byte {
	return ingest.RawPDF(append([]string{catalog, onePage, font, ingest.Stream("", content), leaf}, more...)...)
}

// packedPDF is pdfOf with compressed content.
func packedPDF(content string) []byte {
	return ingest.RawPDF(catalog, onePage, plain, ingest.Stream(flate, ingest.Deflate(content)), leaf)
}

// stamped makes pages that hold nothing but the same stamp.
func stamped(n int) []byte {
	pages := make([][]ingest.Text, n)
	for i := range pages {
		pages[i] = []ingest.Text{{X: 72, Y: 40, Size: 9, S: "Scanned with CamScanner"}}
	}
	return ingest.PDF(pages)
}

// cid is a font of two bytes a character with a W array and a ToUnicode map.
func cid(w string) string {
	return "<< /Type /Font /Subtype /Type0 /BaseFont /A /Encoding /Identity-H /ToUnicode 6 0 R /DescendantFonts " +
		"[<< /Type /Font /Subtype /CIDFontType2 /W [" + w + "] >>] >>"
}

// TestHostilePDFs reads PDFs that state more than they hold.
func TestHostilePDFs(t *testing.T) {
	t.Parallel()
	far := func(a, b ingest.Text) []byte { return ingest.PDF([][]ingest.Text{{a, b}}) }
	first := ingest.Text{X: 72, Y: 700, Size: 10, S: "hello world this is text"}
	self := func(k int) []byte {
		return pdfOf(plain, words+" /X Do", ingest.Stream("/Type /XObject /Subtype /Form /Resources "+
			"<< /XObject << /X 6 0 R >> >>", strings.Repeat("/X Do ", k)))
	}
	latin := ingest.Stream("", "begincmap 1 begincodespacerange <0000> <ffff> endcodespacerange "+
		"1 beginbfrange <0000> <00ff> <0000> endbfrange endcmap")
	wide := strings.ReplaceAll(words, "(Enough words to be read as text)",
		"<"+strings.Repeat("00410042", 20)+">")
	loop := "<< /Type /Pages /Kids [2 0 R 2 0 R 2 0 R] /Count 3 >>"
	readAll(t, map[string]hostile{
		"a page count of its own": {name: "a.pdf", body: "Enough words", data: ingest.RawPDF(catalog,
			"<< /Type /Pages /Kids [5 0 R] /Count 2147483647 >>", plain, ingest.Stream("", words), leaf)},
		"pages inside themselves": {name: "a.pdf", err: "more parts", data: ingest.RawPDF(catalog, loop)},
		"one page a million times": {name: "a.pdf", err: "more parts", data: ingest.RawPDF(catalog,
			"<< /Type /Pages /Kids ["+strings.Repeat("5 0 R ", 100000)+"] /Count 1 >>", plain,
			ingest.Stream("", words), leaf)},
		"lines far apart": {name: "a.pdf", body: "second line", data: far(first,
			ingest.Text{X: 72, Y: -4e12, Size: 1, S: "second line of the text"})},
		"words far apart": {name: "a.pdf", body: "far away", data: far(first,
			ingest.Text{X: 4e12, Y: 700, Size: 10, S: "words far away"})},
		"a form that draws itself": {name: "a.pdf", err: "unexpected structure", data: self(10)},
		"widths without end": {name: "a.pdf", body: "AB",
			data: pdfOf(cid(strings.Repeat("0 65535 500 ", 4000)), wide, latin)},
		"a font of odd widths": {name: "a.pdf", body: "AB",
			data: pdfOf(cid("0 9000000000 500 -5 [1 2] 7"), wide, latin)},
		"only a stamp": {name: "scan.pdf", err: "no text", data: stamped(4)},
		"states saved and not used": {name: "a.pdf", err: "unexpected structure",
			data: packedPDF(strings.Repeat("q ", 1e6) + words)},
		"numbers and no operator": {name: "a.pdf", err: "unpacks to more",
			data: packedPDF(strings.Repeat("1 ", 3e6) + words)},
		"an array without end": {name: "a.pdf", err: "unpacks to more",
			data: packedPDF("[" + strings.Repeat("true ", 3e6))},
		"names that stand for numbers": {name: "a.pdf", err: "unpacks to more",
			data: packedPDF("1 dict begin /x 1 def " +
				strings.Repeat("x ", 3e6))},
		"a stream that unpacks to too much": {name: "a.pdf", err: "unpacks to more",
			data: packedPDF(words + strings.Repeat(" ", 70<<20))},
		"objects packed into memory": {name: "a.pdf", err: "unpacks to more",
			data: ingest.RawPDF(catalog, onePage, plain,
				ingest.Stream("", words), leaf, ingest.Stream("/Type /ObjStm /N 1 /First 5 "+flate,
					ingest.Deflate("7 0 ["+strings.Repeat("1 ", 3e6)+"]")))},
		"nothing after the header": {name: "a.pdf", err: "could not be read as a PDF", data: []byte("%PDF-1.4\n%%EOF")},
	})
}

// TestPicturesAreNoObjects reads a page with a picture whose bytes look like nothing but numbers, and refuses lists of
// objects that call themselves a picture.
func TestPicturesAreNoObjects(t *testing.T) {
	t.Parallel()
	dots := ingest.Deflate("7 0 " + strings.Repeat("0 ", 1500000))
	with := func(entries string) []byte { return pdfOf(plain, words, ingest.Stream(entries+" "+flate, dots)) }
	image := "/Type /XObject /Subtype /Image /Width 2000 /Height 1500 /BitsPerComponent 8 "
	cases := map[string]hostile{
		"a picture": {data: with(image + "/ColorSpace /DeviceGray"), body: "Enough words"},
		"a picture with a palette": {data: with(image + `/ColorSpace [/Indexed /DeviceRGB 1 (>>\)\(%#(a))] ` +
			"/DecodeParms << /Colors 1 >> /ID <00ff>"), body: "Enough words"},
	}
	for what, entries := range map[string]string{
		"objects":               "/Type /ObjStm",
		"both":                  "/Type /ObjStm /Subtype /Image",
		"an escaped type":       "/Type /Obj#53tm /Subtype /Image",
		"a comment":             "/Type /ObjStm % /Subtype /Image\n",
		"a string":              "/Type /ObjStm /X (\n9 0 obj <<) /Subtype /Image",
		"a dictionary inside":   "/Type /ObjStm /X \n9 0 obj << /Subtype /Image >>",
		"a picture in a string": "/Type /ObjStm /X (/Subtype /Image)",
	} {
		cases[what] = hostile{data: with(entries + " /N 1 /First 4"), err: "unpacks to more"}
	}
	for what, c := range cases {
		c.name = "a.pdf"
		cases[what] = c
	}
	readAll(t, cases)
}

// slides makes a PowerPoint file of n slides with the same XML.
func slides(n int, xml string) []byte {
	files := make([][2]string, n)
	for i := range files {
		files[i] = [2]string{fmt.Sprintf("ppt/slides/slide%d.xml", i+1), xml}
	}
	return ingest.Zip(files...)
}

// word makes a Word file of what a body holds.
func word(body string) []byte {
	return ingest.Zip([2]string{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/` +
		`wordprocessingml/2006/main"><w:body>` + body + `</w:body></w:document>`})
}

// TestHostileOfficeFiles reads zip archives that unpack to far more than they are.
func TestHostileOfficeFiles(t *testing.T) {
	t.Parallel()
	para := "<w:p><w:r><w:t>Some words</w:t></w:r></w:p>"
	readAll(t, map[string]hostile{
		"one part too large": {name: "a.docx", err: "unpacks to more", data: word(strings.Repeat(" ", 81<<20))},
		"parts too large as one": {name: "a.pptx", err: "unpacks to more",
			data: slides(3, "<a>"+strings.Repeat(" ", 39<<20)+"</a>")},
		"too many slides":   {name: "a.pptx", err: "more parts", data: slides(2001, "<a/>")},
		"too many elements": {name: "a.docx", err: "more parts", data: word(strings.Repeat("<w:p/>", 4100000))},
		"nesting without end": {name: "a.docx", err: "unexpected structure",
			data: word(strings.Repeat("<w:p>", 2000000))},
		"one tag of attributes": {name: "a.docx", err: "unexpected structure",
			data: word("<w:p" + strings.Repeat(` a=""`, 200000) + "/>" + para)},
		"text in many pieces": {name: "a.docx", body: "abab",
			data: word("<w:p><w:r><w:t>" + strings.Repeat("a<!-- -->b", 300000) + "</w:t></w:r></w:p>")},
		"an entity": {name: "a.docx", err: "unexpected structure", data: ingest.Zip([2]string{"word/document.xml",
			`<!DOCTYPE a [<!ENTITY x "y">]><a/>`})},
		"no zip":    {name: "a.docx", err: "not a readable", data: []byte("PK\x03\x04 and nothing else")},
		"plain one": {name: "a.docx", body: "Some words", data: word(para)},
	})
}

// TestHostileSpreadsheets reads sheets that name far more cells than they have.
func TestHostileSpreadsheets(t *testing.T) {
	t.Parallel()
	good := `<row r="1"><c r="A1" t="inlineStr"><is><t>Some words</t></is></c></row>`
	sheet := func(rows, after string) []byte {
		return ingest.XLSX("", nil, ingest.Tab{Name: "A", Rows: rows, After: after})
	}
	readAll(t, map[string]hostile{
		"rows far apart": {name: "a.xlsx", body: "Some words",
			data: sheet(good+`<row r="999999999"><c><v>1</v></c></row>`, "")},
		"a column that is none": {name: "a.xlsx", body: "Some words",
			data: sheet(good+`<row><c r="ZZZZ2"><v>1</v></c><c r="?"><v>2</v></c><c r=""><v>3</v></c></row>`, "")},
		"rows that are all wide": {name: "a.xlsx", err: "more parts",
			data: sheet(strings.Repeat(`<row><c r="XFD1"><v>1</v></c></row>`, 5000), "")},
		"one merged range over everything": {name: "a.xlsx", body: "Some words",
			data: sheet(good, strings.Repeat(`<mergeCell ref="A1:XFD1048576"/>`, 100000))},
		"a merged range that is none": {name: "a.xlsx", body: "Some words",
			data: sheet(good, `<mergeCell ref="B2:A1"/><mergeCell ref=""/><mergeCell ref="A1"/>`)},
		"a text that is not there": {name: "a.xlsx", body: "Some words",
			data: sheet(good+`<row><c t="s" s="77"><v>12</v></c><c t="s"><v>-1</v></c><c s="-4"><v>x1</v></c></row>`,
				"")},
		"no sheet":      {name: "a.xlsx", err: "no cells", data: ingest.XLSX("", nil)},
		"no workbook":   {name: "a.xlsx", err: "not a readable Excel file", data: ingest.DOCX()},
		"an old file":   {name: "a.xlsx", err: "Old binary formats", data: []byte("\xd0\xcf\x11\xe0 old")},
		"too many rows": {name: "a.csv", err: "more than 10000 rows", data: []byte(strings.Repeat("a,b\n", 10002))},
		"quotes without end": {name: "a.csv", body: "Some words",
			data: []byte("Some words,\"" + strings.Repeat("x\"y,", 200000))},
		"nothing but commas": {name: "a.csv", err: "no cells", data: []byte(strings.Repeat(",", 1000000))},
		"commas over many lines": {name: "a.csv", err: "more parts",
			data: []byte(strings.Repeat(strings.Repeat(",", 1000)+"\n", 5000))},
	})
}

// TestHostileText reads web pages, transcripts and JSON made to be slow or deep.
func TestHostileText(t *testing.T) {
	t.Parallel()
	deep := func(tag string, n int) string { return strings.Repeat(tag, n) }
	long := "# " + deep("x", 1<<20) + "\n"
	readAll(t, map[string]hostile{
		"millions of open tags": {name: "a.html", err: "more parts",
			data: []byte(deep("<div>", 5000000) + "some text")},
		"deep tags": {name: "a.html", body: "some text here", data: []byte(deep("<div>", 100000) + "some text here" +
			deep("</div>", 100000))},
		"end tags of nothing": {name: "a.html", body: "some text here", data: []byte(deep("<div>", 80000) +
			"some text here" + deep("</p>", 80000))},
		"text between end tags": {name: "a.html", body: "abab", data: []byte("<p>" + deep("ab</b>", 1000000))},
		"tables in tables": {name: "a.html", err: "unpacks to more", data: []byte(deep("<table><tr><td>", 170) +
			deep("some words ", 100000))},
		"a script below the deepest tag": {name: "a.html", body: "some text here", data: []byte(deep("<b>", 600) +
			"<script>var x</script>some text here")},
		"a cue without a speaker": {name: "a.vtt", body: "hi hi", data: []byte("WEBVTT\n\n" +
			deep("00:00:01.000 --> 00:00:02.000\nhi\n\n", 60000))},
		"one turn of many lines": {name: "a.txt", body: "more more",
			data: []byte(deep("Ann: hello\nBob: hello\n", 20000) +
				deep("more\n", 70000))},
		"a long heading over many": {name: "a.md", err: "unpacks to more",
			data: []byte(long + deep("## a\nb\n", 1000))},
		"nothing but line ends": {name: "a.txt", err: "more parts", data: []byte("a" + deep("\n", 5000000))},
		"nothing but values":    {name: "a.json", err: "more parts", data: []byte("[" + deep("0,", 5000000) + "0]")},
		"nested lists":          {name: "a.json", err: "not valid JSON", data: []byte(deep("[", 1000000))},
		"turns that are no turns": {name: "a.json", body: "Unknown",
			data: []byte(`{"turns":[1,null,[],{"text":null,"speaker":{}},{"text":{}}],"participants":[3]}`)},
	})
}

// TestDamagedFilesNeverPanic cuts and changes good files in many places. Any answer will do.
func TestDamagedFilesNeverPanic(t *testing.T) {
	good := map[string][]byte{"a.pdf": ingest.NotePDF(true), "a.docx": ingest.DOCX(), "a.pptx": ingest.PPTX(),
		"a.xlsx": ingest.XLSX("<si><t>Plan</t></si>", []string{"yyyy"},
			ingest.Tab{Name: "A", Rows: `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" s="1"><v>46000</v></c>` +
				`</row>`, After: `<mergeCell ref="A1:A2"/>`}),
		"a.csv": []byte("Name;Plan\nAcme;\"a \"\"b\"\"\"\n"),
		"a.txt": []byte(ingest.Call), "a.html": []byte("<h1>A</h1><table><tr><td>b</td></tr></table><ul><li>c"),
		"a.json": []byte(`{"turns":[{"speaker":"A","text":"hello"}],"storage":"<p>x</p>"}`),
		"a.vtt":  []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<v Dana>We renew.\n")}
	for name, data := range good {
		step := max(1, len(data)/150)
		for i := 0; i < len(data); i += step {
			for _, c := range []byte{0, '0', '9', '<', '(', 0xff} {
				bad := append([]byte(nil), data...)
				bad[i] = c
				_, _ = ingest.Bytes(context.Background(), name, bad, "")
			}
			_, _ = ingest.Bytes(context.Background(), name, data[:i], "")
		}
	}
}

// Tests of large files that people have: a long table, a book. They are read whole, whatever the budgets for hostile
// files are.

// Tests of the readers: every format against what the first version's reader returns for the same file
// (testdata/recorded.json).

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
func segMap(s ingest.Segment) map[string]any {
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
	raw, err := os.ReadFile("testdata/parsed.json")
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
		if ingest.KindOf(name) == "Spreadsheet" {
			continue
		}
		w, ok := want[name]
		if !ok {
			t.Fatalf("no golden output for %s", name)
		}
		data, _ := os.ReadFile(p)
		got, err := ingest.Bytes(context.Background(), name, data, "")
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
func compare(t *testing.T, name string, w golden, got ingest.RawDoc) {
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

// read parses a file and fails the test when it cannot.
func read(t *testing.T, name string, data []byte) ingest.RawDoc {
	t.Helper()
	r, err := ingest.Bytes(context.Background(), name, data, "")
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

// Tests of spreadsheets: where the tables of a sheet are, what their columns are called, which column names a row, how
// wide tables and long cells are laid out, and what the numbers of an Excel file stand for.

// TestSheets reads CSV files and compares the page they become, without the lines that rule off a header.
func TestSheets(t *testing.T) {
	long := strings.Repeat("Acme relies on Smart Routing. ", 25)
	cases := map[string]struct{ in, want string }{
		"semicolons and a comma in a cell": {"Name;Paid\nAcme;1,5\n\"Bolt; Co\";2,5\n",
			"| Name | Paid |\n| Acme | 1,5 |\n| Bolt; Co | 2,5 |\n"},
		"a separator that Excel names": {"sep=|\nName|Plan\nAcme|Apex\n", "| Name | Plan |\n| Acme | Apex |\n"},
		"lines that end with a comma": {"Name,Note,\nAlice,,\nBob,likes tea,\n", "| Name | Note |\n| Alice |  |\n" +
			"| Bob | likes tea |\n"},
		"columns named by sizes": {"Product,38,40,42\nBoot,5,4,3\nShoe,1,2,3\n",
			"| Product | 38 | 40 | 42 |\n| Boot | 5 | 4 | 3 |\n| Shoe | 1 | 2 | 3 |\n"},
		"a title, an empty row and a note": {"Accounts of 2026,\n,\nName,Seats\nAcme,5\n,\nAll prices in EUR,\n",
			"Accounts of 2026\n| Name | Seats |\n| Acme | 5 |\nAll prices in EUR\n"},
		"an empty row inside a table": {"Name,Seats\nAcme,5\n,\nBolt,7\n",
			"| Name | Seats |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"two tables": {"Name,Seats\nAcme,5\n\nPartners,\nPartner,Region\nBlue Harbor,EMEA\n",
			"| Name | Seats |\n| Acme | 5 |\nPartners\n| Partner | Region |\n| Blue Harbor | EMEA |\n"},
		"a wider table without a title": {"Name,Seats\nAcme,5\n\nPartner,Region,City\nBlue Harbor,EMEA,Oslo\n",
			"| Name | Seats |\n| Acme | 5 |\nThe next table of this sheet.\n| Partner | Region | City |\n" +
				"| Blue Harbor | EMEA | Oslo |\n"},
		"groups under one header": {"Name,Seats\n\nEMEA,\nAcme,5\nBolt,6\n\nAPAC,\nCore,7\nDune,8\n",
			"| Name | Seats |\nEMEA\n| Name | Seats |\n| Acme | 5 |\n| Bolt | 6 |\nAPAC\n| Name | Seats |\n" +
				"| Core | 7 |\n| Dune | 8 |\n"},
		"no header": {"Acme,5\nBolt,7\n", "| Column 1 | Column 2 |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"years are a header": {"Region,2025,2026\nEMEA,5,6\n",
			"| Region | 2025 | 2026 |\n| EMEA | 5 | 6 |\n"},
		"a counter": {"#,Name,Seats\n1,Acme,5\n2,Bolt,7\n", "| Name | Seats |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"a code before the name": {"Id,Name,Plan\nC-1,Acme,Apex\nC-2,Bolt,Apex\n",
			"| Name | Id | Plan |\n| Acme | C-1 | Apex |\n| Bolt | C-2 | Apex |\n"},
		"codes that name the rows": {"Ticket,Customer\nT-1,Acme\nT-2,Acme\n",
			"| Ticket | Customer |\n| T-1 | Acme |\n| T-2 | Acme |\n"},
		"a date before the name": {"Day,Customer,Paid\n2026-01-02,Acme,5\n2026-01-03,Acme,7\n",
			"| Customer | Day | Paid |\n| Acme | 2026-01-02 | 5 |\n| Acme | 2026-01-03 | 7 |\n"},
		"people by company": {"Company,Contact,Role\nAcme,Ana Ruiz,CTO\nAcme,Ben Lind,Buyer\nBolt,Eva Kim,Buyer\n",
			"| Contact | Company | Role |\n| Ana Ruiz | Acme | CTO |\n| Ben Lind | Acme | Buyer |\n" +
				"| Eva Kim | Bolt | Buyer |\n"},
		"cells that say nothing": {"Name,Plan,Note\nAcme,N/A,a|b\nBolt,Apex,-\n",
			"| Name | Plan | Note |\n| Acme |  | a/b |\n| Bolt | Apex |  |\n"},
		"an unnamed column": {"Name,,Seats\nAcme,Apex,5\n",
			"| Name | Column 2 | Seats |\n| Acme | Apex | 5 |\n"},
		"the header again": {"Name,Plan\nAcme,Apex\nName,Plan\nBolt,Apex\n",
			"| Name | Plan |\n| Acme | Apex |\n| Bolt | Apex |\n"},
		"one column of texts": {"Comment\nIt is slow.\n# We like it\n", "Comment\nIt is slow.\nWe like it\n"},
		"a long cell": {"Name,Plan,Notes\nAcme,Apex,\"" + long + "\n# more\"\nBolt,Apex,short\n",
			"| Name | Plan | Notes |\n| Acme | Apex |  |\n| Bolt | Apex | short |\n### Acme: Notes\n" +
				strings.TrimSpace(long) + "\nmore\n"},
	}
	for what, c := range cases {
		t.Run(what, func(t *testing.T) {
			d := read(t, "a_file.csv", []byte(c.in))
			if got := unruled(d.Body); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
			if d.SourceType != "page" || d.Title != "a file" || d.Meta["format"] != "csv" {
				t.Errorf("%s %q %v", d.SourceType, d.Title, d.Meta)
			}
		})
	}
}

// unruled leaves out the lines that rule off a header.
func unruled(body string) string {
	var out []string
	for _, ln := range strings.Split(body, "\n") {
		if !strings.HasPrefix(ln, "|-") {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// TestExcelNumbers reads what the numbers, texts and other values of cells stand for.
func TestExcelNumbers(t *testing.T) {
	styles := []string{"dd/mm/yyyy", "0.0%", `"$"#,##0.00`, `[$€-407] #,##0`, "[h]:mm", "hh:mm", `0 "days"`,
		"yyyy-mm-dd hh:mm", `[$-409]#,##0`, "[Red]General"}
	cells := []struct{ cell, want string }{
		{`<c s="1"><v>46387</v></c>`, "2026-12-31"}, {`<c s="1"><v>1</v></c>`, "1900-01-01"},
		{`<c s="2"><v>0.075</v></c>`, "7.5%"}, {`<c s="3"><v>-48000.5</v></c>`, "-$48000.5"},
		{`<c s="4"><v>1200</v></c>`, "€1200"}, {`<c s="5"><v>1.5</v></c>`, "36:00"},
		{`<c s="6"><v>0.75</v></c>`, "18:00"}, {`<c s="7"><v>30</v></c>`, "30"},
		{`<c s="8"><v>46387.5</v></c>`, "2026-12-31 12:00"}, {`<c s="9"><v>7</v></c>`, "7"},
		{`<c s="10"><v>7</v></c>`, "7"}, {`<c><v>0.30000000000000004</v></c>`, "0.3"},
		{`<c><v>1.2E5</v></c>`, "120000"}, {`<c t="b"><v>1</v></c>`, "TRUE"}, {`<c t="e"><v>#REF!</v></c>`, ""},
		{`<c t="str"><f>A1</f><v>made</v></c>`, "made"}, {`<c t="d"><v>2026-12-31T00:00:00</v></c>`, "2026-12-31"},
		{`<c t="s"><v>0</v></c>`, "two runs"}, {`<c t="inlineStr"><is><t>in place</t></is></c>`, "in place"},
	}
	rows := `<row r="1"><c r="A1" t="inlineStr"><is><t>Name</t></is></c>` +
		`<c t="inlineStr"><is><t>Value</t></is></c></row>`
	for i, c := range cells {
		rows += fmt.Sprintf(`<row r="%d"><c r="A%d" t="inlineStr"><is><t>thing %c</t></is></c>%s</row>`, i+2, i+2,
			'a'+i, c.cell)
	}
	shared := `<si><r><t xml:space="preserve">two </t></r><r><t>runs</t></r><rPh><t>aside</t></rPh></si>`
	d := read(t, "a.xlsx", ingest.XLSX(shared, styles, ingest.Tab{Name: "Sheet1", Rows: rows}))
	for i, c := range cells {
		if want := fmt.Sprintf("| thing %c | %s |\n", 'a'+i, c.want); !strings.Contains(d.Body, want) {
			t.Errorf("%s is not %q in\n%s", c.cell, want, d.Body)
		}
	}
}

// TestAnExcelFileAsAProgramWritesIt reads the sample file, with merged cells, two header rows, formats and two sheets.
func TestAnExcelFileAsAProgramWritesIt(t *testing.T) {
	data, err := os.ReadFile("../../../data/samples/drop/customer-accounts.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	d := read(t, "customer-accounts.xlsx", data)
	want := `## Customers
Customer accounts at the end of November
| Customer name | Customer ID | Plan | Region | Seats | Discount | Renewal date |
| Northwind Robotics | C-2041 | Summit | EMEA | 320 | 15% | 2027-01-31 |
| Halcyon Freight | C-2042 | Launch | APAC | 85 |  | 2026-12-15 |
| Copperfield Health | C-2057 | Apex | AMER | 1200 | 20% | 2027-03-01 |
| Blue Harbor Logistics | C-2063 | Launch | EMEA | 40 | 5% | 2027-06-30 |
## Contacts
| Contact Person | Customer | Contact Role |
| Priya Nakamura | Northwind Robotics | CTO |
| Ana Ruiz | Northwind Robotics | Buyer |
| Sam Rivera | Halcyon Freight | Operations Lead |
`
	if got := unruled(d.Body); got != want {
		t.Errorf("got\n%s", got)
	}
	if d.Meta["date"] != "2026-11-30" || d.Meta["sheets"] != 2 || d.Title != "customer accounts" {
		t.Errorf("%q %v", d.Title, d.Meta)
	}
}

// TestHiddenSheetsAreLeftOut keeps what somebody hid out of the document and says that it did.
func TestHiddenSheetsAreLeftOut(t *testing.T) {
	row := func(s string) string { return `<row><c t="inlineStr"><is><t>` + s + `</t></is></c></row>` }
	d := read(t, "a.xlsx", ingest.XLSX("", nil, ingest.Tab{Name: "Open", Rows: row("shown")},
		ingest.Tab{Name: "Notes", State: "hidden", Rows: row("secret")}))
	if d.Body != "## Open\nshown\n" && d.Body != "shown\n" || d.Meta["hidden_sheets"] != 1 {
		t.Errorf("%q %v", d.Body, d.Meta)
	}
}

// TestAQuoteThatNeverEndsIsRefused reads a file in which one cell takes in all rows behind it.
func TestAQuoteThatNeverEndsIsRefused(t *testing.T) {
	if d, err := ingest.Bytes(t.Context(), "a.csv", []byte("id,name\n1,\"Ann\n2,Bob\n3,Cy\n"), ""); err == nil {
		t.Errorf("read as %q", d.Body)
	}
	if _, err := ingest.Bytes(t.Context(), "a.csv", []byte("id,size\n1,5\" wide\n2,\"a\nb\"\n"), ""); err != nil {
		t.Error(err)
	}
}

// TestOneTextInManyCellsStaysInTheBudget reads a file of 2 KB whose cells all show one long text.
func TestOneTextInManyCellsStaysInTheBudget(t *testing.T) {
	row := "<row>" + strings.Repeat(`<c t="s"><v>0</v></c>`, 30) + "</row>"
	data := ingest.XLSX("<si><t>"+strings.Repeat("a", 512<<10)+"|</t></si>", nil,
		ingest.Tab{Name: "A", Rows: strings.Repeat(row, 20)})
	ingest.Allow(64)
	defer ingest.Allow(0)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ingest.Bytes(t.Context(), "a.xlsx", data, "")
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; err == nil || mb > 64 {
		t.Errorf("%d MB for %d bytes, %v", mb, len(data), err)
	}
}
