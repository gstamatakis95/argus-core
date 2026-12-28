// Package parsetest makes small files by hand for tests, so the tests need no office suite: PDFs with one text
// object per line, Office files, and a call transcript. They are the files tests/test_uploads.py
// makes, byte for byte where the format allows.
package parsetest

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"fmt"
	"strings"
)

// Text is one piece of text on a PDF page: where it starts, its type size and the text.
type Text struct {
	X, Y, Size float64
	S          string
}

// note is the account note the PDF and Word fixtures carry: (kind, text) with kind h1, h2 or p.
var note = [][2]string{
	{"h1", "Northwind Robotics account review"},
	{"p", "This note was prepared after the quarterly review with Northwind Robotics and it covers how the " +
		"account uses the product today and what was raised."},
	{"p", "Northwind Robotics relies on Smart Routing. Northwind Robotics operates out of the EMEA territory. " +
		"Priya Nakamura works at Northwind Robotics."},
	{"h2", "Open tickets"},
	{"p", "Northwind Robotics opened TCK-9101. The ticket TCK-9102 came in from Northwind Robotics."},
}

// table is the accounts table of the fixtures.
var table = [][]string{{"Customer", "Plan", "Region", "Seats"}, {"Northwind Robotics", "Summit", "EMEA", "320"},
	{"Halcyon Freight", "Launch", "APAC", "85"}}

// Call is a call transcript with time stamps and a turn that wraps over lines.
const Call = `[00:00:03] Dana Agent: Thanks for calling, how can I help?
[00:00:09] Sam Rivera: Hi, this is Sam Rivera from Halcyon Freight. Halcyon Freight relies on Smart Routing.
It has been slow since Monday, mostly in the
mornings.
[00:00:21] Dana Agent: I am sorry about that. Halcyon Freight opened TCK-9200. I can see it here.
[00:00:30] Sam Rivera: Thanks. Halcyon Freight operates out of the APAC territory.
`

// num formats a number as briefly as it can.
func num(f float64) string {
	if f == float64(int64(f)) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%g", f)
}

// PDF makes a PDF with one text object per Text, in Helvetica, uncompressed.
func PDF(pages [][]Text) []byte {
	esc := strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`)
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}
	var kids []string
	for _, lines := range pages {
		parts := make([]string, len(lines))
		for i, t := range lines {
			parts[i] = fmt.Sprintf("BT /F1 %s Tf 1 0 0 1 %s %s Tm (%s) Tj ET", num(t.Size), num(t.X), num(t.Y),
				esc.Replace(t.S))
		}
		stream := strings.Join(parts, "\n")
		objs = append(objs, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
		objs = append(objs, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R "+
			"/Resources << /Font << /F1 3 0 R >> >> >>", len(objs)))
		kids = append(kids, fmt.Sprintf("%d 0 R", len(objs)))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids))
	return RawPDF(objs...)
}

// Stream is a stream object of a PDF with entries of its dictionary beside the length.
func Stream(entries, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", entries, len(data), data)
}

// Deflate compresses text as a PDF stream with FlateDecode holds it.
func Deflate(data string) string {
	var out bytes.Buffer
	z := zlib.NewWriter(&out)
	_, _ = z.Write([]byte(data))
	_ = z.Close()
	return out.String()
}

// RawPDF makes a PDF of objects written by hand, numbered from 1. The first is the catalog.
func RawPDF(objs ...string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return out.Bytes()
}

// Wrap breaks text into lines of at most width characters.
func Wrap(text string, width int) []string {
	var out []string
	cur := ""
	for w := range strings.FieldsSeq(text) {
		if cur != "" && len(cur)+1+len(w) > width {
			out = append(out, cur)
			cur = w
		} else {
			cur = strings.TrimSpace(cur + " " + w)
		}
	}
	return append(out, cur)
}

// NotePDF prints the note on one page, with the accounts table under it when asked.
func NotePDF(withTable bool) []byte {
	var lines []Text
	y := 720.0
	for _, n := range note {
		size := map[string]float64{"h1": 18, "h2": 14, "p": 11}[n[0]]
		if n[0] != "p" {
			y -= 12
		} else {
			y -= 8
		}
		for _, ln := range Wrap(n[1], 62) {
			lines = append(lines, Text{72, y, size, ln})
			y -= 14
		}
	}
	if withTable {
		y -= 10
		for _, row := range table {
			for k, c := range row {
				lines = append(lines, Text{72 + 140*float64(k), y, 11, c})
			}
			y -= 16
		}
	}
	return PDF([][]Text{lines})
}

// Zip packs files into a zip archive.
func Zip(files ...[2]string) []byte {
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, f := range files {
		w, _ := z.Create(f[0])
		_, _ = w.Write([]byte(f[1]))
	}
	_ = z.Close()
	return out.Bytes()
}

// wpara is a Word paragraph in two runs, with an optional style.
func wpara(text, style string) string {
	ppr := ""
	if style != "" {
		ppr = `<w:pPr><w:pStyle w:val="` + style + `"/></w:pPr>`
	}
	half := len(text) / 2
	return `<w:p>` + ppr + `<w:r><w:t xml:space="preserve">` + text[:half] + `</w:t></w:r><w:r>` +
		`<w:t xml:space="preserve">` + text[half:] + `</w:t></w:r></w:p>`
}

// DOCX makes a Word document with the note, the table and a modified date of 2026-09-14.
func DOCX() []byte {
	var body strings.Builder
	for _, n := range note {
		body.WriteString(wpara(n[1], map[string]string{"h1": "Heading1", "h2": "Heading2", "p": ""}[n[0]]))
	}
	body.WriteString("<w:tbl>")
	for _, r := range table {
		body.WriteString("<w:tr>")
		for _, c := range r {
			body.WriteString("<w:tc>" + wpara(c, "") + "</w:tc>")
		}
		body.WriteString("</w:tr>")
	}
	body.WriteString("</w:tbl>")
	w := `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	return Zip([2]string{"word/document.xml", `<?xml version="1.0"?><w:document ` + w + `><w:body>` +
		body.String() + `</w:body></w:document>`},
		[2]string{"docProps/core.xml", `<?xml version="1.0"?><cp:coreProperties xmlns:cp="http://schemas.` +
			`openxmlformats.org/package/2006/metadata/core-properties" xmlns:dcterms="http://purl.org/dc/terms/">` +
			`<dcterms:modified>2026-09-14T10:00:00Z</dcterms:modified></cp:coreProperties>`})
}

// PPTX makes one slide with a title and a paragraph in two runs.
func PPTX() []byte {
	ns := `xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"`
	slide := `<?xml version="1.0"?><p:sld ` + ns + `><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>Renewal plan` +
		`</a:t></a:r></a:p></p:txBody></p:sp><p:sp><p:nvSpPr><p:nvPr/></p:nvSpPr><p:txBody><a:p><a:r><a:t>` +
		`Northwind Robotics relies on </a:t></a:r><a:r><a:t>Smart Routing.</a:t></a:r></a:p></p:txBody></p:sp>` +
		`</p:spTree></p:cSld></p:sld>`
	return Zip([2]string{"ppt/slides/slide1.xml", slide})
}

// Tab is one sheet of an Excel file: its name, its state, the XML of its rows and what follows them.
type Tab struct {
	Name, State, Rows, After string
}

// XLSX makes an Excel file of sheets. The shared texts are XML. The styles are the codes of number formats, and a cell
// names one by its place in the list, counted from one.
func XLSX(shared string, styles []string, tabs ...Tab) []byte {
	const main = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	const rel = `http://schemas.openxmlformats.org/officeDocument/2006/relationships`
	var book, rels, formats, xfs strings.Builder
	var files [][2]string
	for i, t := range tabs {
		fmt.Fprintf(&book, `<sheet name="%s" sheetId="%d" state="%s" r:id="rId%d"/>`, t.Name, i+1, t.State, i+1)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
		files = append(files, [2]string{fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), `<worksheet ` + main +
			`><sheetData>` + t.Rows + `</sheetData>` + t.After + `</worksheet>`})
	}
	for i, s := range styles {
		fmt.Fprintf(&formats, `<numFmt numFmtId="%d" formatCode="%s"/>`, 164+i, strings.ReplaceAll(s, `"`, "&quot;"))
		fmt.Fprintf(&xfs, `<xf numFmtId="%d"/>`, 164+i)
	}
	return Zip(append(files,
		[2]string{"xl/workbook.xml", `<workbook ` + main + ` xmlns:r="` + rel + `"><sheets>` + book.String() +
			`</sheets></workbook>`},
		[2]string{"xl/_rels/workbook.xml.rels", `<Relationships>` + rels.String() + `</Relationships>`},
		[2]string{"xl/sharedStrings.xml", `<sst ` + main + `>` + shared + `</sst>`},
		[2]string{"xl/styles.xml", `<styleSheet ` + main + `><numFmts>` + formats.String() +
			`</numFmts><cellStyleXfs><xf numFmtId="14"/></cellStyleXfs><cellXfs><xf numFmtId="0"/>` + xfs.String() +
			`</cellXfs></styleSheet>`})...)
}
