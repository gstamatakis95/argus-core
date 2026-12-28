// Tests of files made to hurt: small ones that describe enormous ones, nesting without end, and broken ones. Whatever a
// file says, reading it ends soon, with a document or with a reason, and never with a panic.

package parse_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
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
			raw, err := parse.Bytes(context.Background(), c.name, c.data, "")
			if took := time.Since(began); took > soon {
				t.Errorf("took %v", took)
			}
			var bad *parse.Unreadable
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
	return parsetest.RawPDF(append([]string{catalog, onePage, font, parsetest.Stream("", content), leaf}, more...)...)
}

// packedPDF is pdfOf with compressed content.
func packedPDF(content string) []byte {
	return parsetest.RawPDF(catalog, onePage, plain, parsetest.Stream(flate, parsetest.Deflate(content)), leaf)
}

// stamped makes pages that hold nothing but the same stamp.
func stamped(n int) []byte {
	pages := make([][]parsetest.Text, n)
	for i := range pages {
		pages[i] = []parsetest.Text{{X: 72, Y: 40, Size: 9, S: "Scanned with CamScanner"}}
	}
	return parsetest.PDF(pages)
}

// cid is a font of two bytes a character with a W array and a ToUnicode map.
func cid(w string) string {
	return "<< /Type /Font /Subtype /Type0 /BaseFont /A /Encoding /Identity-H /ToUnicode 6 0 R /DescendantFonts " +
		"[<< /Type /Font /Subtype /CIDFontType2 /W [" + w + "] >>] >>"
}

// TestHostilePDFs reads PDFs that state more than they hold.
func TestHostilePDFs(t *testing.T) {
	t.Parallel()
	far := func(a, b parsetest.Text) []byte { return parsetest.PDF([][]parsetest.Text{{a, b}}) }
	first := parsetest.Text{X: 72, Y: 700, Size: 10, S: "hello world this is text"}
	self := func(k int) []byte {
		return pdfOf(plain, words+" /X Do", parsetest.Stream("/Type /XObject /Subtype /Form /Resources "+
			"<< /XObject << /X 6 0 R >> >>", strings.Repeat("/X Do ", k)))
	}
	latin := parsetest.Stream("", "begincmap 1 begincodespacerange <0000> <ffff> endcodespacerange "+
		"1 beginbfrange <0000> <00ff> <0000> endbfrange endcmap")
	wide := strings.ReplaceAll(words, "(Enough words to be read as text)",
		"<"+strings.Repeat("00410042", 20)+">")
	loop := "<< /Type /Pages /Kids [2 0 R 2 0 R 2 0 R] /Count 3 >>"
	readAll(t, map[string]hostile{
		"a page count of its own": {name: "a.pdf", body: "Enough words", data: parsetest.RawPDF(catalog,
			"<< /Type /Pages /Kids [5 0 R] /Count 2147483647 >>", plain, parsetest.Stream("", words), leaf)},
		"pages inside themselves": {name: "a.pdf", err: "more parts", data: parsetest.RawPDF(catalog, loop)},
		"one page a million times": {name: "a.pdf", err: "more parts", data: parsetest.RawPDF(catalog,
			"<< /Type /Pages /Kids ["+strings.Repeat("5 0 R ", 100000)+"] /Count 1 >>", plain,
			parsetest.Stream("", words), leaf)},
		"lines far apart": {name: "a.pdf", body: "second line", data: far(first,
			parsetest.Text{X: 72, Y: -4e12, Size: 1, S: "second line of the text"})},
		"words far apart": {name: "a.pdf", body: "far away", data: far(first,
			parsetest.Text{X: 4e12, Y: 700, Size: 10, S: "words far away"})},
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
			data: parsetest.RawPDF(catalog, onePage, plain,
				parsetest.Stream("", words), leaf, parsetest.Stream("/Type /ObjStm /N 1 /First 5 "+flate,
					parsetest.Deflate("7 0 ["+strings.Repeat("1 ", 3e6)+"]")))},
		"nothing after the header": {name: "a.pdf", err: "could not be read as a PDF", data: []byte("%PDF-1.4\n%%EOF")},
	})
}

// TestPicturesAreNoObjects reads a page with a picture whose bytes look like nothing but numbers, and refuses lists of
// objects that call themselves a picture.
func TestPicturesAreNoObjects(t *testing.T) {
	t.Parallel()
	dots := parsetest.Deflate("7 0 " + strings.Repeat("0 ", 1500000))
	with := func(entries string) []byte { return pdfOf(plain, words, parsetest.Stream(entries+" "+flate, dots)) }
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
	return parsetest.Zip(files...)
}

// word makes a Word file of what a body holds.
func word(body string) []byte {
	return parsetest.Zip([2]string{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/` +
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
		"an entity": {name: "a.docx", err: "unexpected structure", data: parsetest.Zip([2]string{"word/document.xml",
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
		return parsetest.XLSX("", nil, parsetest.Tab{Name: "A", Rows: rows, After: after})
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
		"no sheet":      {name: "a.xlsx", err: "no cells", data: parsetest.XLSX("", nil)},
		"no workbook":   {name: "a.xlsx", err: "not a readable Excel file", data: parsetest.DOCX()},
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
	_, err := parse.Bytes(ctx, "a.txt", []byte(strings.Repeat("some words\n", 10000)), "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

// TestDamagedFilesNeverPanic cuts and changes good files in many places. Any answer will do.
func TestDamagedFilesNeverPanic(t *testing.T) {
	good := map[string][]byte{"a.pdf": parsetest.NotePDF(true), "a.docx": parsetest.DOCX(), "a.pptx": parsetest.PPTX(),
		"a.xlsx": parsetest.XLSX("<si><t>Plan</t></si>", []string{"yyyy"},
			parsetest.Tab{Name: "A", Rows: `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" s="1"><v>46000</v></c>` +
				`</row>`, After: `<mergeCell ref="A1:A2"/>`}),
		"a.csv": []byte("Name;Plan\nAcme;\"a \"\"b\"\"\"\n"),
		"a.txt": []byte(parsetest.Call), "a.html": []byte("<h1>A</h1><table><tr><td>b</td></tr></table><ul><li>c"),
		"a.json": []byte(`{"turns":[{"speaker":"A","text":"hello"}],"storage":"<p>x</p>"}`),
		"a.vtt":  []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<v Dana>We renew.\n")}
	for name, data := range good {
		step := max(1, len(data)/150)
		for i := 0; i < len(data); i += step {
			for _, c := range []byte{0, '0', '9', '<', '(', 0xff} {
				bad := append([]byte(nil), data...)
				bad[i] = c
				_, _ = parse.Bytes(context.Background(), name, bad, "")
			}
			_, _ = parse.Bytes(context.Background(), name, data[:i], "")
		}
	}
}

// TestNULCharactersAreLeftOut reads UTF-16 without a byte-order mark and a stray NUL.
func TestNULCharactersAreLeftOut(t *testing.T) {
	for _, data := range []string{"h\x00e\x00l\x00l\x00o\x00 \x00y\x00o\x00u\x00", "hello\x00 you"} {
		raw, err := parse.Bytes(context.Background(), "a.txt", []byte(data), "")
		if err != nil || raw.Body != "hello you\n" {
			t.Errorf("%q: %q %v", data, raw.Body, err)
		}
	}
}

// TestTheSamePDFReadsTheSameEveryTime reads a font that has several codes for a space, each of another width.
func TestTheSamePDFReadsTheSameEveryTime(t *testing.T) {
	font := cid("1 1 5 2 2 400 3 3 900 4 4 3000")
	spaces := parsetest.Stream("", "begincmap 1 begincodespacerange <0000> <ffff> endcodespacerange "+
		"4 beginbfchar <0004> <0020> <0003> <0020> <0002> <0020> <0001> <0020> endbfchar "+
		"1 beginbfrange <0041> <005a> <0041> endbfrange endcmap")
	shown := "BT /F1 10 Tf 0 700 Td " + strings.Repeat("<00410042004300440045> Tj 53 0 Td ", 8) + "ET"
	want := ""
	for i := range 60 {
		raw, err := parse.Bytes(context.Background(), "a.pdf", pdfOf(font, shown, spaces), "")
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
		raw, err := parse.Bytes(context.Background(), "a.pdf", []byte(file), "")
		if err != nil || raw.Meta["date"] != want {
			t.Errorf("%s: %v %v, want %v", made, raw.Meta["date"], err, want)
		}
	}
}
