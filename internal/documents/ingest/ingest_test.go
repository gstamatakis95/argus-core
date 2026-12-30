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
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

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

// TestTheCallerCanEndAReading checks that the end of the caller's context is no fault of the file.
func TestTheCallerCanEndAReading(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ingest.Bytes(ctx, "a.txt", []byte(strings.Repeat("some words\n", 10000)), "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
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

// TestNULCharactersAreLeftOut reads UTF-16 without a byte-order mark and a stray NUL.
func TestNULCharactersAreLeftOut(t *testing.T) {
	for _, data := range []string{"h\x00e\x00l\x00l\x00o\x00 \x00y\x00o\x00u\x00", "hello\x00 you"} {
		raw, err := ingest.Bytes(context.Background(), "a.txt", []byte(data), "")
		if err != nil || raw.Body != "hello you\n" {
			t.Errorf("%q: %q %v", data, raw.Body, err)
		}
	}
}

// TestTheSamePDFReadsTheSameEveryTime reads a font that has several codes for a space, each of another width.
func TestTheSamePDFReadsTheSameEveryTime(t *testing.T) {
	font := cid("1 1 5 2 2 400 3 3 900 4 4 3000")
	spaces := ingest.Stream("", "begincmap 1 begincodespacerange <0000> <ffff> endcodespacerange "+
		"4 beginbfchar <0004> <0020> <0003> <0020> <0002> <0020> <0001> <0020> endbfchar "+
		"1 beginbfrange <0041> <005a> <0041> endbfrange endcmap")
	shown := "BT /F1 10 Tf 0 700 Td " + strings.Repeat("<00410042004300440045> Tj 53 0 Td ", 8) + "ET"
	want := ""
	for i := range 60 {
		raw, err := ingest.Bytes(context.Background(), "a.pdf", pdfOf(font, shown, spaces), "")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = raw.Body
		}
		if raw.Body != want {
			t.Fatalf("read %d gives %q, the first gave %q", i, raw.Body, want)
		}
	}
}

// TestAPDFDateIsADay leaves out a date that no calendar has.
func TestAPDFDateIsADay(t *testing.T) {
	for made, want := range map[string]any{"D:20240302": "2024-03-02", "D:20240000": nil, "D:20240231": nil} {
		file := strings.Replace(string(pdfOf(plain, words, "<< /ModDate ("+made+") >>")), "/Root 1 0 R",
			"/Root 1 0 R /Info 6 0 R", 1)
		raw, err := ingest.Bytes(context.Background(), "a.pdf", []byte(file), "")
		if err != nil || raw.Meta["date"] != want {
			t.Errorf("%s: %v %v, want %v", made, raw.Meta["date"], err, want)
		}
	}
}

// Tests of large files that people have: a long table, a book. They are read whole, whatever the budgets for hostile
// files are.

// largeFile is a large file, made when it is read, and words from its end.
type largeFile struct {
	name string
	data func() []byte
	body string
}

// large are the files, each near the most that uploads.max_mb or maxXML lets through.
func large() map[string]largeFile {
	return map[string]largeFile{
		"a web page with one table of 40 MB":    {name: "a.html", data: longPage, body: "| last row |"},
		"a Word table of 10,000 rows":           {name: "a.docx", data: longTable, body: "cell 9999.7 |"},
		"a book of 1,500 pages, glyph by glyph": {name: "a.pdf", data: longBook, body: "Page 1499"},
	}
}

// TestLargeFilesAreRead reads each of them to its end. A reader is one goroutine, so there is nothing for the race
// detector to find, and with it these files take longer than maxTime.
func TestLargeFilesAreRead(t *testing.T) {
	if racing {
		t.Skip("large files are read without the race detector")
	}
	t.Parallel()
	for what, f := range large() {
		t.Run(what, func(t *testing.T) {
			raw, err := ingest.Bytes(context.Background(), f.name, f.data(), "")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(raw.Body, f.body) {
				t.Errorf("%q is not in the %d bytes that were read", f.body, len(raw.Body))
			}
		})
	}
}

// longPage is a web page of one table with short cells, 40 MB of it.
func longPage() []byte {
	var b strings.Builder
	b.WriteString("<html><body><h1>Export</h1><table>\n")
	for i := 0; b.Len() < 40<<20; i++ {
		fmt.Fprintf(&b, "<tr>\n<td>%d</td>\n<td>open</td>\n<td>Dana</td>\n<td>12</td>\n</tr>\n", i)
	}
	b.WriteString("<tr><td>last row</td><td>x</td></tr></table></body></html>")
	return []byte(b.String())
}

// longTable is a Word table of 10,000 rows of 8 cells, with the markup Word writes around each.
func longTable() []byte {
	var b strings.Builder
	b.WriteString("<w:tbl>")
	for i := range 10000 {
		b.WriteString(`<w:tr w:rsidR="00A1" w:rsidTr="00B2">`)
		for k := range 8 {
			fmt.Fprintf(&b, `<w:tc><w:tcPr><w:tcW w:w="1200" w:type="dxa"/><w:shd w:val="clear" w:color="auto" `+
				`w:fill="auto"/></w:tcPr><w:p w:rsidR="00A1" w:rsidRDefault="00A1" w:rsidP="00C3"><w:pPr>`+
				`<w:spacing w:after="0" w:line="240"/><w:jc w:val="left"/><w:rPr><w:rFonts w:ascii="Arial" `+
				`w:hAnsi="Arial" w:cs="Arial"/><w:sz w:val="18"/></w:rPr></w:pPr><w:r w:rsidRPr="00D4"><w:rPr>`+
				`<w:rFonts w:ascii="Arial" w:hAnsi="Arial" w:cs="Arial"/><w:sz w:val="18"/></w:rPr>`+
				`<w:t>cell %d.%d</w:t></w:r></w:p></w:tc>`, i, k)
		}
		b.WriteString("</w:tr>")
	}
	b.WriteString("</w:tbl>")
	return word(b.String())
}

// longBook is a PDF that places every glyph by itself, as some printers write it: 1,500 pages of 40 lines of 65.
func longBook() []byte {
	objs := []string{catalog, "", plain}
	var kids strings.Builder
	for p := range 1500 {
		var b strings.Builder
		b.WriteString("BT /F1 10 Tf ")
		for ln := range 40 {
			text := fmt.Sprintf("Page %d line %d ", p, ln)
			text += strings.Repeat("some words of a book ", 3)
			for i, c := range text[:65] {
				fmt.Fprintf(&b, "1 0 0 1 %d %d Tm (%c) Tj\n", 60+6*i, 750-16*ln, c)
			}
		}
		b.WriteString("ET")
		objs = append(objs, ingest.Stream(flate, ingest.Deflate(b.String())),
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R "+
				"/Resources << /Font << /F1 3 0 R >> >> >>", len(objs)+1))
		fmt.Fprintf(&kids, "%d 0 R ", len(objs))
	}
	objs[1] = "<< /Type /Pages /Kids [" + kids.String() + "] /Count 1500 >>"
	return ingest.RawPDF(objs...)
}

// Tests of the readers: every format against what the first version's reader returns for the same file
// (testdata/recorded.json was written by the first version's files.parse_bytes over testdata/cases and
// data/samples/drop), and the reading tests of tests/test_uploads.py and tests/test_core.py.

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
	raw, err := ingest.Bytes(context.Background(), "northwind-review.pdf", ingest.NotePDF(true), "")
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
	var table, last ingest.Segment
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
	var pages [][]ingest.Text
	for n := 1; n <= 4; n++ {
		p := []ingest.Text{{X: 72, Y: 760, Size: 11, S: "ACME INTERNAL"}}
		body := ingest.Wrap(strings.Repeat(fmt.Sprintf("Halcyon Freight relies on Smart Routing in region %d. ",
			n), 3), 62)
		for i, ln := range body {
			p = append(p, ingest.Text{X: 72, Y: 700 - 14*float64(i), Size: 11, S: ln})
		}
		pages = append(pages, append(p, ingest.Text{X: 300, Y: 30, Size: 11, S: fmt.Sprintf("Page %d of 4", n)}))
	}
	raw, err := ingest.Bytes(context.Background(), "scan.pdf", ingest.PDF(pages), "")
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
		{"scan.pdf", ingest.PDF([][]ingest.Text{{}}), "no text"},
		{"broken.pdf", []byte("%PDF-1.4 this is not a pdf at all"), "could not be read as a PDF"},
		{"photo.png", []byte("\x89PNG"), "not a kind of file"},
		{"old.docx", []byte("\xd0\xcf\x11\xe0 legacy word"), "Old binary formats"},
		{"empty.txt", nil, "This file is empty."},
	}
	for _, c := range cases {
		_, err := ingest.Bytes(context.Background(), c.name, c.data, "")
		var u *ingest.Unreadable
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
func read(t *testing.T, name string, data []byte) ingest.RawDoc {
	t.Helper()
	r, err := ingest.Bytes(context.Background(), name, data, "")
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

// TestWordSlidesMarkdownHTMLAndText ports test_word_slides_markdown_html_and_text.
func TestWordSlidesMarkdownHTMLAndText(t *testing.T) {
	d := read(t, "Northwind review.docx", ingest.DOCX())
	expect(t, strings.HasPrefix(d.Body, "# Northwind Robotics account review\n"), "docx %q", d.Body)
	expect(t, strings.Contains(d.Body, "## Open tickets\n"), "docx %q", d.Body)
	expect(t, d.Meta["date"] == "2026-09-14", "docx date %v", d.Meta)
	expect(t, strings.Contains(d.Body, "| Halcyon Freight | Launch | APAC | 85 |"), "docx %q", d.Body)
	expect(t, strings.Contains(d.Body, "Northwind Robotics relies on Smart Routing."), "docx %q", d.Body)
	s := read(t, "deck.pptx", ingest.PPTX())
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
	checkCall(t, read(t, "call-halcyon.txt", []byte(ingest.Call)))
	j := read(t, "c.json", []byte(`{"id": "call-9", "title": "Call nine", "turns": [{"speaker": "A", "text": "Hi."}]}`))
	expect(t, j.SourceRef == "call-9", "json ref %q", j.SourceRef)
}

// checkCall checks the transcript read from a text file.
func checkCall(t *testing.T, call ingest.RawDoc) {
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
	raw := ingest.TranscriptText("Agent: Hello there.\nDana: We use Bulk Export. Reach me at dana@acme.com.", "call-9",
		"", nil)
	span := func(r ingest.RawDoc, s ingest.Segment) string { return string([]rune(r.Body)[s.Start:s.End]) }
	if len(raw.Segments) != 2 || raw.Segments[0].Speaker != "Agent" || raw.Segments[1].Speaker != "Dana" ||
		!strings.Contains(span(raw, raw.Segments[1]), "Bulk Export") ||
		!strings.Contains(span(raw, raw.Segments[0]), "Hello") {
		t.Fatalf("transcript %+v", raw.Segments)
	}
	page := ingest.ConfluenceStorage("<h1>Plans</h1><p>The Summit plan costs $900.</p><table><tr><th>Plan</th>"+
		"<th>Price</th></tr><tr><td>Summit</td><td>$900</td></tr></table>", "p1", "Plans", nil)
	hasTable := false
	for _, s := range page.Segments {
		hasTable = hasTable || s.Kind == "table"
	}
	if !strings.Contains(page.Body, "| Summit | $900 |") || !hasTable {
		t.Fatalf("page %q", page.Body)
	}
	vtt := ingest.VTTSRT("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<v Dana>We renew in March.\n", "v1", "", nil)
	if vtt.Segments[0].Speaker != "Dana" || !strings.Contains(vtt.Body, "renew") {
		t.Fatalf("vtt %+v", vtt)
	}
}

// TestOffsetsCountCodePoints checks that offsets count characters, not bytes, as the first version's do.
func TestOffsetsCountCodePoints(t *testing.T) {
	raw := ingest.TranscriptText("Zoë: Ça va très bien.\nAnn: ok", "c", "", nil)
	if s := raw.Segments[0]; s.Start != 5 || string([]rune(raw.Body)[s.Start:s.End]) != "Ça va très bien." {
		t.Fatalf("segment %+v of %q", s, raw.Body)
	}
}

// TestJSONTranscriptKeepsWords checks that the words of an exported transcript stay as they are, and that the segments
// still point at them.
func TestJSONTranscriptKeepsWords(t *testing.T) {
	said := []string{" Two  spaces,\n\nand a break. ", "é\tFine.\n"}
	raw := ingest.TranscriptJSON(map[string]any{"turns": []any{map[string]any{"speaker": "Ann", "text": said[0]},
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

// TestAWideSheetIsCutByColumns checks that no row is longer than a passage, that every part repeats the column that
// names the rows, and that no cell is lost.
func TestAWideSheetIsCutByColumns(t *testing.T) {
	head, one := []string{"Site"}, []string{"Oslo Yard"}
	for i := range 400 {
		head, one = append(head, fmt.Sprintf("Field number %d", i)), append(one, fmt.Sprintf("value of %d", i))
	}
	d := read(t, "wide.csv", []byte(strings.Join(head, ",")+"\n"+strings.Join(one, ",")+"\n"))
	rows := 0
	for _, ln := range strings.Split(d.Body, "\n") {
		if len(ln) > 4100 {
			t.Errorf("a line of %d characters", len(ln))
		}
		if strings.HasPrefix(ln, "| Oslo Yard | ") {
			rows++
		}
	}
	tables := 0
	for _, s := range d.Segments {
		if s.Kind == "table" {
			tables++
		}
	}
	if rows < 2 || tables != rows {
		t.Errorf("%d rows in %d tables", rows, tables)
	}
	for i := range 400 {
		if !strings.Contains(d.Body, fmt.Sprintf("| value of %d |", i)) {
			t.Fatalf("value %d is lost", i)
		}
	}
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

// TestCellsReadAsExcelShowsThem reads long ids, times with seconds, the day that never was and a text with
// a line break.
func TestCellsReadAsExcelShowsThem(t *testing.T) {
	styles := []string{"yyyy-mm-dd hh:mm:ss", "mm:ss", "yyyy-mm-dd"}
	cells := []struct{ cell, want, why string }{
		{`<c><v>1234567890123456789</v></c>`, "1234567890123456789", "an id of 19 digits that a program wrote"},
		{`<c><v>9007199254740993</v></c>`, "9007199254740993", "an id of 16 digits"},
		{`<c s="1"><v>45657.9999</v></c>`, "2024-12-31 23:59", "31 December 2024 23:59:51"},
		{`<c s="2"><v>0.00104166</v></c>`, "01:30", "one and a half minutes as mm:ss"},
		{`<c s="3"><v>59</v></c>`, "1900-02-28", "day 59"},
		{`<c s="3"><v>60</v></c>`, "1900-02-29", "day 60, which Excel shows as 29 February 1900"},
		{`<c t="s"><v>0</v></c>`, "line one line two", "a text with a line break as Excel writes it"},
	}
	rows := `<row r="1"><c r="A1" t="inlineStr"><is><t>Name</t></is></c>` +
		`<c t="inlineStr"><is><t>Value</t></is></c></row>`
	for i, c := range cells {
		rows += fmt.Sprintf(`<row r="%d"><c r="A%d" t="inlineStr"><is><t>thing %c</t></is></c>%s</row>`, i+2, i+2,
			'a'+i, c.cell)
	}
	shared := "<si><t>line one_x000D_\nline two</t></si>"
	d, err := ingest.Bytes(t.Context(), "a.xlsx", ingest.XLSX(shared, styles, ingest.Tab{Name: "Sheet1",
		Rows: rows}), "")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(d.Body, "\n")
	for i, c := range cells {
		if got := lines[i+2]; got != fmt.Sprintf("| thing %c | %s |", 'a'+i, c.want) {
			t.Errorf("%s: got %s, want %s", c.why, got, c.want)
		}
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

// TestEveryDocumentOfAFileHasItsOwnReference reads calls and a page out of one list, so that none replaces another.
func TestEveryDocumentOfAFileHasItsOwnReference(t *testing.T) {
	raws, err := ingest.All(t.Context(), "calls.json", []byte(`[{"turns":[{"speaker":"Ann","text":"We ship."}]},
		{"turns":[{"speaker":"Bob","text":"The budget is 40k."}]},{"id":7,"turns":[{"speaker":"Cy","text":"Yes."}]},
		{"id":7,"turns":[{"speaker":"Di","text":"No."}]},{"source_type":"page","storage":"<p>Third</p>"}]`), "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range raws {
		if seen[r.SourceRef] {
			t.Errorf("two have the reference %q", r.SourceRef)
		}
		seen[r.SourceRef] = true
	}
	if len(raws) != 5 || !seen["7"] {
		t.Errorf("references %v", seen)
	}
}
