// Tests of large files that people have: a long table, a book. They are read whole, whatever the budgets for hostile
// files are.

package parse_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
)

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
			raw, err := parse.Bytes(context.Background(), f.name, f.data(), "")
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
		objs = append(objs, parsetest.Stream(flate, parsetest.Deflate(b.String())),
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R "+
				"/Resources << /Font << /F1 3 0 R >> >> >>", len(objs)+1))
		fmt.Fprintf(&kids, "%d 0 R ", len(objs))
	}
	objs[1] = "<< /Type /Pages /Kids [" + kids.String() + "] /Count 1500 >>"
	return parsetest.RawPDF(objs...)
}
