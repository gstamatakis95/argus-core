// PDF files into pages: running heads and page numbers are dropped, printed lines are joined back into
// paragraphs, larger type becomes headings, and tables found in the layout rendering become Markdown rows. A
// scanned PDF has no text to read and is refused with a reason. There is no OCR here.

package parse

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

var (
	bulletRe   = pyre(`^(?:[•●▪◦‣·*\-–]|\(?\d{1,3}[.)]|\(?[a-zA-Z][.)])\s+`)
	digitsRe   = pyre(`\d+`)
	cellRe     = pyre(`\S+(?: \S+)*`)
	pdfDateRe  = regexp.MustCompile(`^D:(\d{4})(\d{2})(\d{2})`)
	noTitleRe  = regexp.MustCompile(`(?i)^(untitled|document\d*|microsoft word\b.*|.*\.(docx?|pdf|pptx?|rtf|odt))$`)
	sentenceEn = []string{".", "!", "?", ":", ";", "”", "\"", ")"}
)

// furniture finds running heads, footers and page numbers: the same line (digits aside) at the edge of most
// pages.
func furniture(pages [][]string) map[string]bool {
	out := map[string]bool{}
	if len(pages) < 3 {
		return out
	}
	seen := map[string]int{}
	for _, lines := range pages {
		edge := map[string]bool{}
		for i, ln := range lines {
			if i < 2 || i >= len(lines)-2 {
				edge[digitsRe.ReplaceAllString(ln, "#")] = true
			}
		}
		for k := range edge {
			seen[k]++
		}
	}
	for k, n := range seen {
		if float64(n) >= max(3, 0.6*float64(len(pages))) {
			out[k] = true
		}
	}
	return out
}

// hasAnyPrefix tells whether s starts with one of the prefixes.
func hasAnyPrefix(s string, ps ...string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// hasAnySuffix tells whether s ends with one of the suffixes.
func hasAnySuffix(s string, ps ...string) bool {
	for _, p := range ps {
		if strings.HasSuffix(s, p) {
			return true
		}
	}
	return false
}

// hyphenated tells whether a line ends in a word broken by a hyphen that the next line finishes.
func hyphenated(prev, next string) bool {
	r := []rune(prev)
	if len(r) < 2 || r[len(r)-1] != '-' || !unicode.IsLetter(r[len(r)-2]) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(next)
	return next != "" && unicode.IsLower(first)
}

// startsParagraph tells whether a printed line starts a new paragraph rather than continuing the one before.
func startsParagraph(prev, ln string, last, width float64) bool {
	return prev == "" || bulletRe.MatchString(ln) || hasAnyPrefix(ln, "|", "#") || hasAnyPrefix(prev, "|", "#") ||
		(hasAnySuffix(prev, sentenceEn...) && last < 0.75*width) || (last < 0.55*width && !hasAnySuffix(prev, ",", "-"))
}

// Unwrap joins the printed lines of each paragraph back together, so that a sentence is not cut where the page
// happened to wrap it.
func Unwrap(lines []string) []string {
	var full []int
	for _, ln := range lines {
		if n := runeLen(ln); n > 20 {
			full = append(full, n)
		}
	}
	width := 0.0
	if len(full) > 0 {
		sort.Ints(full)
		width = float64(full[int(float64(len(full))*0.9)])
	}
	var out []string
	last := 0.0
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		prev := ""
		if len(out) > 0 {
			prev = out[len(out)-1]
		}
		switch {
		case startsParagraph(prev, ln, last, width):
			out = append(out, ln)
		case hyphenated(prev, ln):
			out[len(out)-1] = strings.TrimSuffix(prev, "-") + ln
		default:
			out[len(out)-1] = prev + " " + ln
		}
		last = float64(runeLen(ln))
	}
	return out
}

// cell is a run of words in a layout line and the column (in code points) where it starts.
type cell struct {
	start int
	text  string
}

// layoutCells finds the cells of a layout line.
func layoutCells(line string) []cell {
	var out []cell
	for _, loc := range cellRe.FindAllStringIndex(line, -1) {
		out = append(out, cell{start: runeLen(line[:loc[0]]), text: line[loc[0]:loc[1]]})
	}
	return out
}

// nearest is the index of the column start nearest to a position, the first on a tie.
func nearest(starts []int, pos int) int {
	best := 0
	for k, s := range starts {
		if abs(s-pos) < abs(starts[best]-pos) {
			best = k
		}
	}
	return best
}

// abs is the absolute value of an int.
func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// tableAt reads the table whose header is line i, returning its rows and the line after it.
func tableAt(lines []string, i int, head []cell) ([][]string, int) {
	starts := make([]int, len(head))
	first := make([]string, len(head))
	for k, c := range head {
		starts[k], first[k] = c.start, c.text
	}
	rows, j, blank := [][]string{first}, i+1, 0
	for ; j < len(lines); j++ {
		cs := layoutCells(lines[j])
		if len(cs) == 0 {
			if blank++; blank > 1 {
				break
			}
			continue
		}
		cols, seen := make([]int, len(cs)), map[int]bool{}
		ok := true
		for n, c := range cs {
			cols[n] = nearest(starts, c.start)
			ok = ok && !seen[cols[n]] && abs(starts[cols[n]]-c.start) <= 3
			seen[cols[n]] = true
		}
		if !ok {
			break
		}
		if len(cs) < max(2, (len(starts)+1)/2) && len(rows) > 1 {
			for n, c := range cs {
				rows[len(rows)-1][cols[n]] = strip(rows[len(rows)-1][cols[n]] + " " + c.text)
			}
		} else {
			row := make([]string, len(starts))
			for n, c := range cs {
				row[cols[n]] = c.text
			}
			rows = append(rows, row)
		}
		blank = 0
	}
	return rows, j
}

// allFilled tells whether every cell of a row holds words.
func allFilled(row []string) bool {
	for _, c := range row {
		if c == "" {
			return false
		}
	}
	return true
}

// PDFTables finds tables in the layout rendering of one page: columns are runs of words set apart by two or more
// spaces, and they line up from row to row. A cell that wraps continues on the next line in its own column.
func PDFTables(layout string) [][][]string {
	lines := strings.Split(strings.ReplaceAll(layout, "\r", "\n"), "\n")
	var tables [][][]string
	for i := 0; i < len(lines); {
		head := layoutCells(lines[i])
		if len(head) < 3 {
			i++
			continue
		}
		rows, j := tableAt(lines, i, head)
		if len(rows) >= 3 || (len(rows) == 2 && allFilled(rows[1])) {
			tables = append(tables, rows)
			i = j
		} else {
			i++
		}
	}
	return tables
}

// tableSpan is where a table sits in the plain lines of a page, and the Markdown rows to put there instead.
type tableSpan struct {
	a, b int
	md   []string
}

// wordCounts counts the words of strings.
func wordCounts(texts ...string) map[string]int {
	out := map[string]int{}
	for _, t := range texts {
		for _, w := range fields(t) {
			out[w]++
		}
	}
	return out
}

// spanEnd consumes lines from a while their words are all still wanted, and reports where it stopped and
// whether every wanted word was found.
func spanEnd(lines []string, a int, want map[string]int) (int, bool) {
	left := map[string]int{}
	for w, n := range want {
		left[w] = n
	}
	b := a
	for ; b < len(lines); b++ {
		words := wordCounts(lines[b])
		short := false
		for w, n := range words {
			short = short || left[w] < n
		}
		if short {
			break
		}
		for w, n := range words {
			left[w] -= n
		}
	}
	for _, n := range left {
		if n > 0 {
			return b, false
		}
	}
	return b, true
}

// FindTables places each table in the plain lines of its page. The plain reader keeps the reading order of
// multi-column pages, the layout reader keeps the columns of a table, so each is used for what it gets right. A
// table that cannot be found word for word is left alone.
func FindTables(lines []string, tables [][][]string) []tableSpan {
	var out []tableSpan
	for _, rows := range tables {
		var all, headWords []string
		for _, r := range rows {
			all = append(all, r...)
		}
		for _, c := range rows[0] {
			if c != "" {
				headWords = append(headWords, c)
			}
		}
		want, head := wordCounts(all...), strings.Join(headWords, " ")
		for a, ln := range lines {
			if ln != head || inSpans(out, a) {
				continue
			}
			if b, ok := spanEnd(lines, a, want); ok {
				out = append(out, tableSpan{a: a, b: b, md: pdfMarkdown(rows)})
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].a < out[j].a || out[i].a == out[j].a && out[i].b < out[j].b
	})
	return out
}

// inSpans tells whether a line is inside a table already placed.
func inSpans(spans []tableSpan, a int) bool {
	for _, s := range spans {
		if s.a <= a && a < s.b {
			return true
		}
	}
	return false
}

// pdfMarkdown renders table rows, with "|" in cells written as "/".
func pdfMarkdown(rows [][]string) []string {
	clean := make([][]string, len(rows))
	for i, r := range rows {
		clean[i] = make([]string, len(r))
		for k, c := range r {
			clean[i][k] = strings.ReplaceAll(c, "|", "/")
		}
	}
	return mdTable(clean)
}

// paragraphs joins printed lines into paragraphs using the gaps between them, and marks lines set in larger
// type as headings.
func paragraphs(lines []pdfLine, bodySize float64, levels map[float64]int) []string {
	var gaps []float64
	for i := 0; i+1 < len(lines); i++ {
		a, b := lines[i], lines[i+1]
		if d := a.y - b.y; a.size == bodySize && b.size == bodySize && d > 0 && d < 4*bodySize {
			gaps = append(gaps, d)
		}
	}
	step := 0.0
	if len(gaps) > 0 {
		sort.Float64s(gaps)
		step = gaps[len(gaps)/4]
	}
	if step == 0 {
		texts := make([]string, len(lines))
		for i, l := range lines {
			texts[i] = l.text
		}
		return Unwrap(texts)
	}
	var out []string
	var prev *pdfLine
	for i := range lines {
		ln := lines[i]
		out = paragraphLine(out, prev, ln, step, levels)
		prev = &lines[i]
	}
	return out
}

// paragraphLine adds one printed line: a heading, the start of a paragraph, or more of the one before.
func paragraphLine(out []string, prev *pdfLine, ln pdfLine, step float64, levels map[float64]int) []string {
	last := len(out) - 1
	if lv, ok := levels[ln.size]; ok && runeLen(ln.text) <= 150 {
		return headingLine(out, prev, ln, lv)
	}
	if prev == nil || prev.size != ln.size || !(prev.y-ln.y > 0 && prev.y-ln.y <= 1.35*step) ||
		bulletRe.MatchString(ln.text) || strings.HasPrefix(out[last], "#") {
		return append(out, ln.text)
	}
	if hyphenated(out[last], ln.text) {
		out[last] = strings.TrimSuffix(out[last], "-") + ln.text
		return out
	}
	out[last] += " " + ln.text
	return out
}

// headingLine adds a line set in heading type: a new heading, or the second line of the one before.
func headingLine(out []string, prev *pdfLine, ln pdfLine, level int) []string {
	last := len(out) - 1
	if prev != nil && prev.size == ln.size && last >= 0 && strings.HasPrefix(out[last], "#") &&
		prev.y-ln.y > 0 && prev.y-ln.y < 1.6*ln.size {
		out[last] += " " + ln.text
		return out
	}
	return append(out, strings.Repeat("#", level)+" "+ln.text)
}

// tableSegments finds the tables of a page laid out without headings.
func tableSegments(body string, start int, heading string) []Segment {
	var out []Segment
	pos, t0, n := start, -1, 0
	var header []string
	for _, line := range strings.Split(string([]rune(body)[start:]), "\n") {
		switch {
		case strings.HasPrefix(line, "|"):
			if t0 < 0 {
				t0, header, n = pos, cells(line), 0
			}
			if !ruleRe.MatchString(line) {
				n++
			}
		case t0 >= 0:
			h := make([]any, len(header))
			for i, c := range header {
				h[i] = c
			}
			out = append(out, Segment{Start: t0, End: pos, Kind: "table", Heading: heading,
				Meta: map[string]any{"header": h, "n_rows": n - 1}})
			t0 = -1
		}
		pos += runeLen(line) + 1
	}
	return out
}

// pdfPages opens a PDF and reads every page, its title and its date.
func pdfPages(data []byte) (pages [][]pdfLine, layouts []string, title, made string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed PDF: %v", r)
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, "", "", err
	}
	for i := 1; i <= r.NumPage(); i++ {
		lines, lay := readPage(r.Page(i))
		pages, layouts = append(pages, lines), append(layouts, lay)
	}
	info := r.Trailer().Key("Info")
	made = firstOf(info.Key("ModDate").Text(), info.Key("CreationDate").Text())
	return pages, layouts, squash(info.Key("Title").Text()), made, nil
}

// PDF reads a PDF file.
func PDF(data []byte, ref, title string) (RawDoc, error) {
	pages, layouts, docTitle, made, err := pdfPages(data)
	if errors.Is(err, pdf.ErrInvalidPassword) {
		return RawDoc{}, unreadable("This PDF is protected with a password. Remove the password and drop it again.")
	}
	if err != nil {
		return RawDoc{}, unreadable("This file could not be read as a PDF (PdfReadError). It may be damaged.")
	}
	if noTitleRe.MatchString(docTitle) {
		docTitle = ""
	}
	total := 0
	for _, p := range pages {
		for _, l := range p {
			total += runeLen(l.text)
		}
	}
	if total < 20 {
		return RawDoc{}, unreadable("This PDF has no text in it. It is probably a scan: only PDFs with selectable " +
			"text can be read (there is no OCR).")
	}
	pages = dropFurniture(pages)
	meta := map[string]any{"pages": len(pages)}
	if m := pdfDateRe.FindStringSubmatch(made); m != nil && m[1] >= "1990" && m[1] <= "2100" {
		meta["date"] = m[1] + "-" + m[2] + "-" + m[3]
	}
	var flat []string
	for _, p := range pages {
		for _, l := range p {
			flat = append(flat, l.text)
		}
	}
	if LooksLikeTranscript(flat) {
		return TranscriptFromLines(flat, ref, firstOf(title, docTitle), meta), nil
	}
	out, marks := pdfBody(pages, layouts)
	for _, ln := range out {
		if strings.HasPrefix(ln, "#") {
			return PageFromLines(out, ref, firstOf(title, docTitle), meta), nil
		}
	}
	return pagedDoc(out, marks, ref, firstOf(title, docTitle, ref), meta), nil
}

// dropFurniture removes running heads and footers from the edges of every page.
func dropFurniture(pages [][]pdfLine) [][]pdfLine {
	texts := make([][]string, len(pages))
	for i, p := range pages {
		for _, l := range p {
			texts[i] = append(texts[i], l.text)
		}
	}
	drop := furniture(texts)
	out := make([][]pdfLine, len(pages))
	for n, p := range pages {
		for i, l := range p {
			if (i < 2 || i >= len(p)-2) && drop[digitsRe.ReplaceAllString(l.text, "#")] {
				continue
			}
			out[n] = append(out[n], l)
		}
	}
	return out
}

// pdfBody lays out every page as lines, with tables as Markdown rows, and notes where each page starts.
func pdfBody(pages [][]pdfLine, layouts []string) ([]string, []int) {
	var order []float64
	sizes := map[float64]int{}
	for _, p := range pages {
		for _, l := range p {
			if _, ok := sizes[l.size]; !ok {
				order = append(order, l.size)
			}
			sizes[l.size] += runeLen(l.text)
		}
	}
	bodySize := order[0]
	for _, z := range order {
		if sizes[z] > sizes[bodySize] {
			bodySize = z
		}
	}
	var big []float64
	for _, z := range order {
		if z >= 1.12*bodySize && bodySize > 0 {
			big = append(big, z)
		}
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(big)))
	levels := map[float64]int{}
	for i, z := range big {
		levels[z] = min(i+1, 4)
	}
	var out []string
	var marks []int
	for n, p := range pages {
		marks = append(marks, len(out))
		texts := make([]string, len(p))
		for i, l := range p {
			texts[i] = l.text
		}
		at := 0
		for _, s := range FindTables(texts, PDFTables(layouts[n])) {
			out = append(out, paragraphs(p[at:s.a], bodySize, levels)...)
			out = append(append(append(out, ""), s.md...), "")
			at = s.b
		}
		out = append(out, paragraphs(p[at:], bodySize, levels)...)
	}
	return out, marks
}

// pagedDoc lays out a PDF with no headings to go by: one section per page, named after the page.
func pagedDoc(out []string, marks []int, ref, title string, meta map[string]any) RawDoc {
	var body textBuf
	segs := []Segment{}
	bounds := append(append([]int{}, marks...), len(out))
	for i, first := range marks {
		n := i + 1
		start := body.mark()
		for _, ln := range out[first:bounds[i+1]] {
			if strip(ln) == "" {
				continue
			}
			if strings.HasPrefix(ln, "|") {
				body.add(strip(ln), "\n")
			} else {
				body.add(squash(ln), "\n")
			}
		}
		if strip(body.since(start)) != "" {
			heading := fmt.Sprintf("Page %d", n)
			segs = append(segs, tableSegments(body.String(), start[0], heading)...)
			segs = append(segs, Segment{Start: start[0], End: body.Len(), Kind: "section", Heading: heading,
				Meta: map[string]any{"page": n}})
		}
	}
	return RawDoc{SourceType: "page", SourceRef: ref, Title: title, Body: body.String(), Segments: segs, Meta: meta}
}
