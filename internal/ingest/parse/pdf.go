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
	"time"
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
	word, broken := strings.CutSuffix(prev, "-")
	if r, _ := utf8.DecodeLastRuneInString(word); !broken || !unicode.IsLetter(r) {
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

// unwrap joins the printed lines of each paragraph back together, so that a sentence is not cut where the page
// happened to wrap it.
func unwrap(l *limits, lines []string) []string {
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
		l.tick(1 + len(prev)/64)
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

const (
	// maxColumns is how many columns a table may have.
	maxColumns = 256
	// maxTables is how many tables are looked for on one page, maxTableLines how many lines a page with tables may
	// have.
	maxTables, maxTableLines = 500, 20000
)

// pdfTables finds tables in the layout rendering of one page: columns are runs of words set apart by two or more
// spaces, and they line up from row to row. A cell that wraps continues on the next line in its own column.
func pdfTables(l *limits, layout string) [][][]string {
	lines := strings.Split(strings.ReplaceAll(layout, "\r", "\n"), "\n")
	var tables [][][]string
	for i := 0; i < len(lines) && len(tables) < maxTables; {
		l.tick(1 + len(lines[i])/64)
		head := layoutCells(lines[i])
		if len(head) < 3 || len(head) > maxColumns {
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

// findTables places each table in the plain lines of its page. The plain reader keeps the reading order of
// multi-column pages, the layout reader keeps the columns of a table, so each is used for what it gets right. A
// table that cannot be found word for word is left alone.
func findTables(l *limits, lines []string, tables [][][]string) []tableSpan {
	var out []tableSpan
	if len(lines) > maxTableLines {
		return nil
	}
	for _, rows := range tables {
		l.tick(1 + len(lines))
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
			l.tick(1 + len(want))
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
func paragraphs(l *limits, lines []pdfLine, bodySize float64, levels map[float64]int) []string {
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
		for i, ln := range lines {
			texts[i] = ln.text
		}
		return unwrap(l, texts)
	}
	var out []string
	var prev *pdfLine
	for i := range lines {
		ln := lines[i]
		if n := len(out); n > 0 {
			l.tick(1 + len(out[n-1])/64)
		}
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

// tableSegments finds the tables of a page laid out without headings, in the text that begins at start.
func tableSegments(text string, start int, heading string) []Segment {
	var out []Segment
	pos, t0, n := start, -1, 0
	var header []string
	for _, line := range strings.Split(text, "\n") {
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

// pdfFile is what is read of a PDF: the printed lines and the tables of every page, its title and its date.
type pdfFile struct {
	pages  [][]pdfLine
	tables [][][][]string
	title  string
	made   string
}

// pdfPages opens a PDF and reads every page, its title and its date.
func pdfPages(l *limits, data []byte) (out pdfFile, err error) {
	defer func() {
		if r := recover(); r != nil {
			passStop(r)
			err = fmt.Errorf("malformed PDF: %v", r)
		}
	}()
	guardObjects(l, data)
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return out, err
	}
	w := &pageWalk{l: l}
	w.under(r.Trailer().Key("Root").Key("Pages"), 0)
	for _, pg := range w.pages {
		l.tick(tickEvery)
		lines, layout := readPage(l, pg)
		out.pages, out.tables = append(out.pages, lines), append(out.tables, pdfTables(l, layout))
	}
	info := r.Trailer().Key("Info")
	out.made = firstOf(info.Key("ModDate").Text(), info.Key("CreationDate").Text())
	out.title = squash(info.Key("Title").Text())
	return out, nil
}

const (
	// maxPages is how many pages of a PDF are read.
	maxPages = 10000
	// maxTree is how deep the tree of pages may be, maxBranches how many branches it may have.
	maxTree, maxBranches = 256, 100000
)

// pageWalk lists the pages of a PDF. It counts the pages that are there, because the number a file states can be any.
type pageWalk struct {
	l        *limits
	pages    []pdf.Page
	branches int
}

// under lists the pages below one branch of the tree.
func (w *pageWalk) under(v pdf.Value, depth int) {
	if w.branches++; w.branches > maxBranches {
		refuse(tooParts)
	}
	if depth > maxTree {
		return
	}
	kids := v.Key("Kids")
	for i := 0; i < kids.Len(); i++ {
		w.l.tick(64)
		kid := kids.Index(i)
		switch kid.Key("Type").Name() {
		case "Pages":
			w.under(kid, depth+1)
		case "Page":
			if w.pages = append(w.pages, pdf.Page{V: kid}); len(w.pages) > maxPages {
				refuse(tooParts)
			}
		}
	}
}

// printed counts the characters on pages.
func printed(pages [][]pdfLine) int {
	n := 0
	for _, p := range pages {
		for _, ln := range p {
			n += runeLen(ln.text)
		}
	}
	return n
}

// pdfDay is the day of a PDF date such as D:20240302, empty when it is none a person would write.
func pdfDay(made string) string {
	m := pdfDateRe.FindStringSubmatch(made)
	if m == nil || m[1] < "1990" || m[1] > "2100" {
		return ""
	}
	day := m[1] + "-" + m[2] + "-" + m[3]
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return ""
	}
	return day
}

// readPDF reads a PDF file.
func readPDF(l *limits, data []byte, ref, title string) (RawDoc, error) {
	doc, err := pdfPages(l, data)
	if errors.Is(err, pdf.ErrInvalidPassword) {
		return RawDoc{}, unreadable("This PDF is protected with a password. Remove the password and drop it again.")
	}
	if err != nil {
		return RawDoc{}, unreadable("This file could not be read as a PDF (PdfReadError). It may be damaged.")
	}
	docTitle := doc.title
	if noTitleRe.MatchString(docTitle) {
		docTitle = ""
	}
	pages := dropFurniture(doc.pages)
	if printed(doc.pages) < 20 || printed(pages) == 0 {
		return RawDoc{}, unreadable("This PDF has no text in it. It is probably a scan: only PDFs with selectable " +
			"text can be read (there is no OCR).")
	}
	meta := map[string]any{"pages": len(pages)}
	if day := pdfDay(doc.made); day != "" {
		meta["date"] = day
	}
	var flat []string
	for _, p := range pages {
		for _, l := range p {
			flat = append(flat, l.text)
		}
	}
	if LooksLikeTranscript(flat) {
		return transcriptFromLines(l, flat, ref, firstOf(title, docTitle), meta), nil
	}
	out, marks := pdfBody(l, pages, doc.tables)
	for _, ln := range out {
		if strings.HasPrefix(ln, "#") {
			return pageFromLines(l, out, ref, firstOf(title, docTitle), meta), nil
		}
	}
	return pagedDoc(l, out, marks, ref, firstOf(title, docTitle, ref), meta), nil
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
func pdfBody(l *limits, pages [][]pdfLine, tables [][][][]string) ([]string, []int) {
	var order []float64
	sizes := map[float64]int{}
	bodySize := 0.0
	for _, p := range pages {
		for _, ln := range p {
			if _, ok := sizes[ln.size]; !ok {
				order = append(order, ln.size)
			}
			sizes[ln.size] += runeLen(ln.text)
		}
	}
	if len(order) > 0 {
		bodySize = order[0]
	}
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
		for i, ln := range p {
			texts[i] = ln.text
		}
		at := 0
		for _, s := range findTables(l, texts, tables[n]) {
			out = append(out, paragraphs(l, p[at:s.a], bodySize, levels)...)
			out = append(append(append(out, ""), s.md...), "")
			at = s.b
		}
		out = append(out, paragraphs(l, p[at:], bodySize, levels)...)
	}
	return out, marks
}

// pagedDoc lays out a PDF with no headings to go by: one section per page, named after the page.
func pagedDoc(l *limits, out []string, marks []int, ref, title string, meta map[string]any) RawDoc {
	body := textBuf{l: l}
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
			segs = append(segs, tableSegments(body.since(start), start[0], heading)...)
			segs = append(segs, Segment{Start: start[0], End: body.Len(), Kind: "section", Heading: heading,
				Meta: map[string]any{"page": n}})
		}
	}
	return RawDoc{SourceType: "page", SourceRef: ref, Title: title, Body: body.String(), Segments: segs, Meta: meta}
}
