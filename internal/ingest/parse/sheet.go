// Spreadsheets as pages. Each sheet becomes a section and its rows a Markdown table, which is what the readers of facts
// know: the first row names the columns and the first column names what a row is about. What people put around a table
// (a title, a counter, a note, two header rows) is told apart from it here. A wide table is cut into several that
// repeat the first column, so no row is ever cut in the middle, and a cell with a long text is written below as a text.

package parse

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// rowRoom is the longest a row may get, in code points. It is below the size of a passage, so a row stays whole.
	rowRoom = 4000
	// longCell is how long a cell may be before it counts as a text.
	longCell = 600
	// maxRows is how many rows of one file are read, without a first row for each sheet.
	maxRows = 10000
	// alsoRows is the line above the further columns of a wide table.
	alsoRows = "The same rows, further columns."
	// nextTable is the line above a table that follows another and has no title.
	nextTable = "The next table of this sheet."
)

// sheet is a named grid of cells. An empty row stands for one or more empty rows.
type sheet struct {
	name  string
	rows  [][]string
	width int
}

// add appends a row, with its cells cleaned.
func (s *sheet) add(l *limits, row []string) {
	l.made(itemPart * (1 + len(row)))
	out := make([]string, len(row))
	filled := false
	for i, c := range row {
		l.tick(len(c) / 64)
		out[i] = cleanCell(c)
		filled = filled || out[i] != ""
	}
	if !filled {
		out = nil
	}
	s.rows, s.width = append(s.rows, out), max(s.width, len(out))
}

// nothing are the ways to say that a cell has no value.
var nothing = map[string]bool{"-": true, "n/a": true, "#n/a": true, "null": true, "nan": true}

// cleanCell is the text of a cell. Short ones become one line. A cell that only says that it is empty is empty.
func cleanCell(c string) string {
	c = strip(strings.ReplaceAll(c, "|", "/"))
	if nothing[strings.ToLower(c)] {
		return ""
	}
	if utf8.RuneCountInString(c) <= longCell {
		if s := squash(c); s != c {
			return s
		}
	}
	return c
}

// grid is one table of a sheet: the lines above it, its header and its rows.
type grid struct {
	notes  []string
	header []string
	rows   [][]string
}

// sheetsDoc makes a page of the sheets of a file.
func sheetsDoc(l *limits, sheets []sheet, ref, title string, meta map[string]any) (RawDoc, error) {
	var lines []string
	rows := 0
	for _, s := range sheets {
		if rows += max(0, len(s.rows)-1); rows > maxRows {
			return RawDoc{}, unreadable("This file has more than " + strconv.Itoa(maxRows) +
				" rows. Split it and drop the pieces.")
		}
		body := s.lines(l)
		if len(body) == 0 {
			continue
		}
		if s.name != "" && (len(sheets) > 1 || !unnamed.MatchString(s.name)) {
			lines = append(lines, "## "+squash(s.name))
		}
		lines = append(lines, body...)
	}
	if len(lines) == 0 {
		return RawDoc{}, unreadable("This spreadsheet has no cells with text in them.")
	}
	l.written()
	return pageFromLines(l, lines, ref, title, meta), nil
}

// unnamed is the name a program gives a sheet that nobody named.
var unnamed = regexp.MustCompile(`(?i)^(sheet|tabelle|feuil|hoja|foglio|blad|planilha|arkusz|φύλλο)\s?\d*$`)

// lines lays out one sheet: its tables, then its long texts.
func (s *sheet) lines(l *limits) []string {
	var out, texts []string
	for i, g := range s.grids() {
		if i > 0 && len(g.notes) == 0 {
			g.notes = []string{nextTable}
		}
		for _, n := range g.notes {
			out = append(out, "", plainLine(n))
		}
		if len(g.header) == 0 {
			continue
		}
		g.dropCounter()
		g.keyFirst()
		texts = append(texts, g.takeTexts(l)...)
		out = append(out, g.tables(l)...)
	}
	return append(out, texts...)
}

// plainLine is a line of text that does not read as a heading, a table or code.
func plainLine(s string) string {
	return strings.TrimLeft(squash(s), "#|` ")
}

// filled counts the different texts in a row, so that a title merged over all columns counts as one.
func filled(row []string) int {
	first, n := "", 0
	for _, c := range row {
		switch {
		case c == "" || c == first:
		case first == "":
			first, n = c, 1
		default:
			return 2
		}
	}
	return n
}

// firstOf is the first text of a row.
func firstOf(row []string) string {
	for _, c := range row {
		if c != "" {
			return c
		}
	}
	return ""
}

// finder finds the tables of a sheet from its first row to its last.
type finder struct {
	rows  [][]string
	out   []grid
	notes []string
	gap   bool
}

// grids finds the tables of a sheet. A row with one text before a table or after an empty row is a line of text. After
// an empty row, a row that can be a header starts a new table when a line of text stands above it or it is wider than
// the table so far. A row that cannot goes on under the header that holds.
func (s *sheet) grids() []grid {
	f := &finder{rows: s.rows}
	single := !slices.ContainsFunc(s.rows, func(r []string) bool { return filled(r) > 1 })
	for i, row := range s.rows {
		switch n := filled(row); {
		case n == 0:
			f.gap = true
			continue
		case single, n == 1 && (len(f.out) == 0 || f.gap):
			f.notes = append(f.notes, firstOf(row))
			continue
		default:
			f.take(i, row)
		}
		f.gap = false
	}
	if len(f.notes) > 0 {
		f.out = append(f.out, grid{notes: f.notes})
	}
	return f.out
}

// take adds a row to the table it belongs to, or starts one with it.
func (f *finder) take(i int, row []string) {
	var next []string
	if i+1 < len(f.rows) {
		next = f.rows[i+1]
	}
	if len(f.out) == 0 {
		f.open(row, next)
		return
	}
	g := &f.out[len(f.out)-1]
	switch {
	case f.gap && (len(f.notes) > 0 || wider(row, g.header)):
		if dataLike(row, next) {
			f.out = append(f.out, grid{notes: f.notes, header: g.header, rows: [][]string{row}})
			f.notes = nil
			return
		}
		f.open(row, next)
	case len(g.rows) == 0 && twoRows(g.header, row):
		g.header = joined(g.header, row)
	case !slices.Equal(row, g.header):
		g.rows = append(g.rows, row)
	}
}

// open starts a table with its first row, which names the columns unless it already is data.
func (f *finder) open(row, next []string) {
	g := grid{notes: f.notes, header: row}
	if dataLike(row, next) {
		g.header, g.rows = make([]string, len(row)), [][]string{row}
	}
	f.out, f.notes = append(f.out, g), nil
}

// wider tells whether a row has a text where the header has none.
func wider(row, header []string) bool {
	for i, c := range row {
		if c != "" && (i >= len(header) || header[i] == "") {
			return true
		}
	}
	return false
}

var (
	// amount is a cell with nothing but a number, a share or an amount of money.
	amount = regexp.MustCompile(`^[-+(]?[$€£¥]?\d[\d.,' ]*\)?\s?[%$€£¥]?$`)
	// dated is a cell that starts with a date.
	dated = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}|\d{1,2}[./-]\d{1,2}[./-]\d{2,4})\b`)
	// year is a number that often names a column.
	year = regexp.MustCompile(`^(19|20)\d\d$`)
)

// kindOf says whether a cell is a date (d) or a number (n), else it is empty.
func kindOf(c string) string {
	switch {
	case dated.MatchString(c):
		return "d"
	case amount.MatchString(c):
		return "n"
	}
	return ""
}

// steps tells whether a row counts up in even steps behind its first cell, as sizes, weeks and days do that name
// columns.
func steps(row []string) bool {
	if len(row) < 4 || kindOf(row[0]) != "" || row[0] == "" {
		return false
	}
	step, last := 0, 0
	for i, c := range row[1:] {
		n, err := strconv.Atoi(c)
		if err != nil || i > 0 && n <= last || i > 1 && n-last != step {
			return false
		}
		step, last = n-last, n
	}
	return true
}

// dataLike tells whether a row is no header: a column has a number or a date in it and the same in the row below.
func dataLike(row, next []string) bool {
	if steps(row) && !steps(next) {
		return false
	}
	for i, c := range row {
		k := kindOf(c)
		if k != "" && !year.MatchString(c) && (i >= len(next) || next[i] == "" || kindOf(next[i]) == k) {
			return true
		}
	}
	return false
}

// twoRows tells whether the row below a header is a second header row: the first one spans columns, and the second has
// a text in each of them.
func twoRows(header, row []string) bool {
	spans := false
	for i := 1; i < len(header); i++ {
		if header[i] != "" && header[i] == header[i-1] {
			spans = true
			if i >= len(row) || row[i] == "" || row[i-1] == "" || row[i] == row[i-1] {
				return false
			}
		}
	}
	return spans && !slices.ContainsFunc(row, func(c string) bool { return kindOf(c) != "" && !year.MatchString(c) })
}

// joined puts two header rows into one.
func joined(top, low []string) []string {
	out := make([]string, max(len(top), len(low)))
	for i := range out {
		a, b := cellAt(top, i), cellAt(low, i)
		switch {
		case a == b || b == "":
			out[i] = a
		default:
			out[i] = strip(a + " " + b)
		}
	}
	return out
}

// cellAt is a cell of a row, empty when the row is shorter.
func cellAt(row []string, i int) string {
	if i < len(row) {
		return row[i]
	}
	return ""
}

// counters are the names of a column that only counts the rows.
var counters = map[string]bool{"": true, "#": true, "no": true, "no.": true, "nr": true, "nr.": true, "row": true,
	"index": true}

// dropCounter leaves out a first column that only counts the rows.
func (g *grid) dropCounter() {
	if len(g.header) < 3 || len(g.rows) < 2 || !counters[strings.ToLower(g.header[0])] {
		return
	}
	start, err := strconv.Atoi(cellAt(g.rows[0], 0))
	if err != nil {
		return
	}
	for i, r := range g.rows {
		if cellAt(r, 0) != strconv.Itoa(start+i) {
			return
		}
	}
	g.header = g.header[1:]
	for i, r := range g.rows {
		g.rows[i] = r[1:]
	}
}

// code is a cell that is a number or a code and no name, such as C-1001.
var code = regexp.MustCompile(`^[\p{L}\d._/#-]*\d[\p{L}\d._/#-]*$`)

// keyFirst moves the column that names what a row is about to the front.
func (g *grid) keyFirst() {
	to := g.key()
	if to <= 0 {
		return
	}
	g.header = front(g.header, to)
	for i, r := range g.rows {
		g.rows[i] = front(r, to)
	}
}

// key finds the column that names what a row is about. That is the first one, unless it has only codes and another one
// has the names, or it says the same in several rows and another one never does, as in a list of people by company. A
// number or a date names nothing, so then it is the first column with texts.
func (g *grid) key() int {
	coded, measured := g.leads()
	if to := slices.IndexFunc(g.header, nameColumn); coded && to > 0 && g.distinct(to) {
		return to
	}
	if len(g.rows) > 2 && !g.distinct(0) {
		for i := 1; i < len(g.header); i++ {
			if g.distinct(i) && !slices.ContainsFunc(g.rows, func(r []string) bool { return !nameLike(r[i]) }) {
				return i
			}
		}
	}
	if measured {
		return g.firstText()
	}
	return 0
}

// leads tells whether the first column has only codes, numbers and dates, and whether it has no codes either.
func (g *grid) leads() (coded, measured bool) {
	coded, measured = len(g.rows) > 0, len(g.rows) > 0
	for _, r := range g.rows {
		c := cellAt(r, 0)
		value := c == "" || kindOf(c) != ""
		coded = coded && (value || code.MatchString(c))
		measured = measured && value
	}
	return coded, measured
}

// nameColumn tells whether a header says that its column has names.
func nameColumn(h string) bool {
	h = strings.ToLower(h)
	return h == "name" || h == "title" || strings.HasSuffix(h, " name") && !partName[h]
}

// nameLike tells whether a cell can be a name or a code: a few words, and no number or date.
func nameLike(c string) bool {
	return kindOf(c) == "" && utf8.RuneCountInString(c) <= 60 && strings.Count(c, " ") < 6
}

// partName are the columns that hold a part of a name, or the name of something else.
var partName = map[string]bool{"first name": true, "last name": true, "middle name": true, "user name": true,
	"file name": true}

// distinct tells whether every row has its own text in a column.
func (g *grid) distinct(col int) bool {
	seen := map[string]bool{}
	for _, r := range g.rows {
		c := cellAt(r, col)
		if c == "" || seen[c] {
			return false
		}
		seen[c] = true
	}
	return true
}

// firstText is the first column with a text that is no code in every row, -1 when there is none.
func (g *grid) firstText() int {
	for i := range g.header {
		if !slices.ContainsFunc(g.rows, func(r []string) bool {
			c := cellAt(r, i)
			return c == "" || kindOf(c) != "" || code.MatchString(c)
		}) {
			return i
		}
	}
	return -1
}

// front moves one cell of a row to its start.
func front(row []string, i int) []string {
	out := make([]string, 0, max(len(row), 1))
	out = append(out, cellAt(row, i))
	for k, c := range row {
		if k != i {
			out = append(out, c)
		}
	}
	return out
}

// takeTexts takes the long cells out of the rows and gives each as a section named after its row and column.
func (g *grid) takeTexts(l *limits) []string {
	var out []string
	for i, r := range g.rows {
		about := cellAt(r, 0)
		if about == "" || utf8.RuneCountInString(about) > longCell {
			about = "Row " + strconv.Itoa(i+1)
		}
		for k, c := range r {
			if utf8.RuneCountInString(c) <= longCell {
				continue
			}
			l.laidOut(len(about) + len(g.column(k)) + len(c))
			out = append(out, "", "### "+about+": "+g.column(k))
			for _, ln := range splitLines(c) {
				out = append(out, plainLine(ln))
			}
			r[k] = ""
		}
	}
	return out
}

// column names a column, by its place when the header does not.
func (g *grid) column(i int) string {
	if h := cellAt(g.header, i); h != "" {
		return h
	}
	return "Column " + strconv.Itoa(i+1)
}

// tables writes the rows as Markdown, in as many tables as it takes to keep each row short.
func (g *grid) tables(l *limits) []string {
	width, used := g.widths(l)
	if len(used) == 0 {
		return nil
	}
	var out []string
	for i := 1; i < len(used) || i == 1; {
		cols, n := []int{used[0]}, width[used[0]]
		for ; i < len(used) && (len(cols) == 1 || n+width[used[i]] <= rowRoom); i++ {
			cols, n = append(cols, used[i]), n+width[used[i]]
		}
		if len(out) > 0 {
			out = append(out, "", alsoRows)
		}
		out = append(append(out, ""), g.table(l, cols, cols[len(cols)-1] == used[len(cols)-1])...)
		if len(used) == 1 {
			break
		}
	}
	return out
}

// widths is the longest cell of each column with its frame, and the columns that have a cell. The first always counts,
// because it names the rows.
func (g *grid) widths(l *limits) ([]int, []int) {
	var width []int
	has := map[int]bool{0: true}
	for _, r := range g.rows {
		for i, c := range r {
			l.tick(1 + len(c)/64)
			if i >= len(width) {
				width = append(width, utf8.RuneCountInString(g.column(i))+3)
			}
			if c != "" {
				has[i], width[i] = true, max(width[i], utf8.RuneCountInString(c)+3)
			}
		}
	}
	for i := len(width); i < len(g.header); i++ {
		width = append(width, utf8.RuneCountInString(g.header[i])+3)
	}
	var used []int
	for i := range width {
		if has[i] || cellAt(g.header, i) != "" {
			used = append(used, i)
		}
	}
	return width, used
}

// table writes some columns of the rows. first is false for the later parts of a wide table, where a row without any of
// them is left out.
func (g *grid) table(l *limits, cols []int, first bool) []string {
	head := make([]string, len(cols))
	for i, k := range cols {
		head[i] = g.column(k)
	}
	rows := [][]string{head}
	for _, r := range g.rows {
		row, some := make([]string, len(cols)), false
		for i, k := range cols {
			row[i] = cellAt(r, k)
			l.laidOut(len(row[i]))
			some = some || row[i] != "" && (i > 0 || first)
		}
		if some {
			rows = append(rows, row)
		}
	}
	return mdTable(rows)
}
