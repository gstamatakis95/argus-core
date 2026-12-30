// Excel files: a zip archive with one XML part per sheet, one for the texts they share and one for the number formats.
// A sheet can be large, so its cells are read one by one and never as a tree. A date is a number with a format that
// says so, and is written as a day a person can read.

package parse

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// maxSheets is how many sheets of a file are read.
	maxSheets = 500
	// sheetColumns is how many columns a sheet can have.
	sheetColumns = 16384
	// lastDay is the last day Excel counts, the end of the year 9999.
	lastDay = 2958465
)

// eachTag reads XML from start to end. open gets every element as it starts. shut gets its name when it ends, with the
// text since the last tag.
func eachTag(l *limits, data []byte, open func(xml.StartElement), shut func(name, text string)) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	var text strings.Builder
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		l.tick(1)
		switch t := tok.(type) {
		case xml.StartElement:
			text.Reset()
			open(t)
		case xml.EndElement:
			shut(t.Name.Local, text.String())
			text.Reset()
		case xml.CharData:
			text.Write(t)
		}
	}
}

// attrOf is an attribute of an element by its local name, "" when it has none.
func attrOf(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// sheetPart is one sheet as the workbook lists it: its name and the id of its part.
type sheetPart struct {
	name, id string
}

// workbook is what a file says about all of its sheets.
type workbook struct {
	l       *limits
	sheets  []sheetPart
	hidden  int
	targets map[string]string
	shared  []string
	formats []format
	from    time.Time
}

// readXLSX reads an Excel file. Hidden sheets are left out and counted.
func readXLSX(l *limits, data []byte, ref, title string) (RawDoc, error) {
	o, err := office(l, data, "Excel file")
	if err != nil {
		return RawDoc{}, err
	}
	w := &workbook{l: l, targets: map[string]string{}, from: time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)}
	if err := w.open(o); err != nil {
		return RawDoc{}, err
	}
	if len(w.sheets) > maxSheets {
		return RawDoc{}, unreadable(tooParts)
	}
	date, err := coreDate(o)
	if err != nil {
		return RawDoc{}, err
	}
	var sheets []sheet
	for _, p := range w.sheets {
		raw, err := o.raw(w.targets[p.id])
		if err != nil {
			return RawDoc{}, err
		}
		s, err := w.read(p.name, raw)
		if err != nil {
			return RawDoc{}, err
		}
		sheets = append(sheets, s)
	}
	meta := map[string]any{"sheets": len(w.sheets)}
	if w.hidden > 0 {
		meta["hidden_sheets"] = w.hidden
	}
	if date != "" {
		meta["date"] = date
	}
	return sheetsDoc(l, sheets, ref, title, meta)
}

// open reads the parts that all sheets share.
func (w *workbook) open(o *officeFile) error {
	for _, p := range []struct {
		name string
		read func([]byte) error
	}{{"xl/workbook.xml", w.readSheets}, {"xl/_rels/workbook.xml.rels", w.readTargets},
		{"xl/sharedStrings.xml", w.readShared}, {"xl/styles.xml", w.readFormats}} {
		raw, err := o.raw(p.name)
		if err != nil {
			return err
		}
		if raw == nil && p.name == "xl/workbook.xml" {
			return unreadable("This is not a readable Excel file (.xlsx).")
		}
		if err := p.read(raw); err != nil {
			return err
		}
	}
	return nil
}

// closed ignores the end of an element.
func closed(string, string) {}

// readSheets lists the sheets that are not hidden, in the order of their tabs.
func (w *workbook) readSheets(raw []byte) error {
	return eachTag(w.l, raw, func(t xml.StartElement) {
		switch t.Name.Local {
		case "workbookPr":
			if on := attrOf(t, "date1904"); on == "1" || on == "true" {
				w.from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
			}
		case "sheet":
			if state := attrOf(t, "state"); state == "hidden" || state == "veryHidden" {
				w.hidden++
				return
			}
			w.l.made(itemPart)
			w.sheets = append(w.sheets, sheetPart{attrOf(t, "name"), attrOf(t, "id")})
		}
	}, closed)
}

// readTargets finds the part of each sheet.
func (w *workbook) readTargets(raw []byte) error {
	return eachTag(w.l, raw, func(t xml.StartElement) {
		if t.Name.Local != "Relationship" {
			return
		}
		w.l.made(itemPart)
		to := attrOf(t, "Target")
		if !strings.HasPrefix(to, "/") {
			to = path.Join("xl", to)
		}
		w.targets[attrOf(t, "Id")] = strings.TrimPrefix(to, "/")
	}, closed)
}

// readShared reads the texts that cells point to. How a word is pronounced is no part of the text.
func (w *workbook) readShared(raw []byte) error {
	var b strings.Builder
	aside := false
	return eachTag(w.l, raw, func(t xml.StartElement) {
		aside = aside || t.Name.Local == "rPh"
	}, func(name, text string) {
		switch {
		case name == "rPh":
			aside = false
		case name == "t" && !aside:
			b.WriteString(text)
		case name == "si":
			w.l.made(itemPart)
			w.shared = append(w.shared, strings.ReplaceAll(unescaped(b.String()), "|", "/"))
			b.Reset()
		}
	})
}

// escaped is a character that Excel writes by its number, such as _x000D_ for the end of a line.
var escaped = regexp.MustCompile(`_x([0-9A-Fa-f]{4})_`)

// unescaped is a text with the characters that Excel wrote by their numbers.
func unescaped(s string) string {
	if !strings.Contains(s, "_x") {
		return s
	}
	return escaped.ReplaceAllStringFunc(s, func(e string) string {
		n, _ := strconv.ParseUint(e[2:6], 16, 16)
		return string(rune(n))
	})
}

// format is how a cell shows its number.
type format struct {
	kind   formatKind
	symbol string
}

// formatKind is what the number of a cell stands for.
type formatKind int

const (
	plainNumber formatKind = iota
	percent
	money
	day
	duration
	minuteClock
)

var (
	// quotedPart is what a number format shows as written, and the parts that name a language, a color or a condition.
	quotedPart = regexp.MustCompile(`"[^"]*"|\\.|_.|\*.|\[[^\]]*\]`)
	// elapsed is a format that counts hours, minutes or seconds past a day.
	elapsed = regexp.MustCompile(`(?i)\[(h+|m+|s+)\]`)
	// located is the part of a format that names a language and before it the sign of a currency, if it has one.
	located = regexp.MustCompile(`\[\$([^\]-]*)[^\]]*\]`)
	// currency is the sign of a currency.
	currency = regexp.MustCompile(`[$€£¥]`)
)

// formatOf reads the code of a number format.
func formatOf(code string) format {
	bare := strings.ToLower(quotedPart.ReplaceAllString(code, ""))
	sign := currency.FindString(located.ReplaceAllString(code, "$1"))
	switch {
	case elapsed.MatchString(code):
		return format{kind: duration}
	case strings.Contains(bare, "general"):
		return format{}
	case strings.Contains(bare, "s") && !strings.ContainsAny(bare, "ydh"):
		return format{kind: minuteClock}
	case strings.ContainsAny(bare, "ymdhs"):
		return format{kind: day}
	case strings.Contains(bare, "%"):
		return format{kind: percent}
	case sign != "":
		return format{money, sign}
	}
	return format{}
}

// builtIn is a number format that a file names only by its number.
func builtIn(id int) format {
	switch {
	case id == 46:
		return format{kind: duration}
	case id == 45, id == 47:
		return format{kind: minuteClock}
	case id >= 14 && id <= 22, id >= 27 && id <= 36, id >= 50 && id <= 58:
		return format{kind: day}
	case id == 9, id == 10:
		return format{kind: percent}
	}
	return format{}
}

// readFormats finds the number format of each cell style.
func (w *workbook) readFormats(raw []byte) error {
	own := map[int]format{}
	in := false
	return eachTag(w.l, raw, func(t xml.StartElement) {
		switch t.Name.Local {
		case "numFmt":
			w.l.made(itemPart)
			id, _ := strconv.Atoi(attrOf(t, "numFmtId"))
			own[id] = formatOf(attrOf(t, "formatCode"))
		case "cellXfs":
			in = true
		case "xf":
			if !in {
				return
			}
			w.l.made(itemPart)
			id, _ := strconv.Atoi(attrOf(t, "numFmtId"))
			f, ok := own[id]
			if !ok {
				f = builtIn(id)
			}
			w.formats = append(w.formats, f)
		}
	}, func(name, _ string) {
		if name == "cellXfs" {
			in = false
		}
	})
}

// merge is a range of cells shown as one, with rows and columns counted from zero.
type merge struct {
	top, left, bottom, right int
}

// cellReader reads the cells of one sheet. rows says which row of the sheet each row that was kept is.
type cellReader struct {
	w     *workbook
	out   sheet
	rows  []int
	row   []string
	at    int
	col   int
	kind  string
	style int
	value string
	text  strings.Builder
	aside bool
	spans []merge
}

// read reads one sheet. A merged range gives its value to each of its cells, because that is what it means.
func (w *workbook) read(name string, raw []byte) (sheet, error) {
	c := &cellReader{w: w, out: sheet{name: name}, at: -1}
	if err := eachTag(w.l, raw, c.start, c.end); err != nil {
		return sheet{}, err
	}
	for _, m := range c.spans {
		c.spread(m)
	}
	return c.out, nil
}

// place reads a cell's name such as "C7" as a row and a column, -1 for what it does not say.
func place(ref string) (row, col int) {
	n := 0
	for n < len(ref) && ref[n] >= 'A' && ref[n] <= 'Z' && n < 4 {
		col = col*26 + int(ref[n]-'A') + 1
		n++
	}
	row, err := strconv.Atoi(ref[n:])
	if err != nil {
		row = 0
	}
	return row - 1, col - 1
}

// start opens a row, a cell or a merged range.
func (c *cellReader) start(t xml.StartElement) {
	switch t.Name.Local {
	case "row":
		c.row, c.col = nil, -1
		c.at++
		if n, err := strconv.Atoi(attrOf(t, "r")); err == nil {
			c.at = max(c.at, n-1)
		}
	case "c":
		_, col := place(attrOf(t, "r"))
		if col < 0 {
			col = c.col + 1
		}
		c.col, c.kind, c.value = col, attrOf(t, "t"), ""
		c.style, _ = strconv.Atoi(attrOf(t, "s"))
		c.text.Reset()
	case "rPh":
		c.aside = true
	case "mergeCell":
		c.w.l.made(itemPart)
		from, to, _ := strings.Cut(attrOf(t, "ref"), ":")
		top, left := place(from)
		bottom, right := place(to)
		c.spans = append(c.spans, merge{top, left, bottom, right})
	}
}

// end closes what start opened.
func (c *cellReader) end(name, text string) {
	switch name {
	case "v":
		c.value = text
	case "t":
		if !c.aside {
			c.text.WriteString(text)
		}
	case "rPh":
		c.aside = false
	case "c":
		c.put(c.shown())
	case "row":
		if len(c.row) == 0 {
			return
		}
		if k := len(c.rows); k > 0 && c.at > c.rows[k-1]+1 {
			c.out.add(c.w.l, nil)
			c.rows = append(c.rows, c.at-1)
		}
		c.out.add(c.w.l, c.row)
		c.rows = append(c.rows, c.at)
	}
}

// put sets a cell of the open row.
func (c *cellReader) put(text string) {
	if text == "" || c.col >= sheetColumns {
		return
	}
	if gap := c.col + 1 - len(c.row); gap > 0 {
		c.w.l.made(itemPart * gap)
		c.row = append(c.row, make([]string, gap)...)
	}
	c.row[c.col] = text
}

// spread gives the value of a merged range to its cells in the rows that were read.
func (c *cellReader) spread(m merge) {
	i, ok := slices.BinarySearch(c.rows, m.top)
	if !ok || m.left < 0 || m.left >= len(c.out.rows[i]) {
		return
	}
	text := c.out.rows[i][m.left]
	if text == "" {
		return
	}
	for ; i < len(c.rows) && c.rows[i] <= m.bottom; i++ {
		if len(c.out.rows[i]) == 0 {
			continue
		}
		c.row = c.out.rows[i]
		for c.col = m.left; c.col <= m.right && c.col < c.out.width; c.col++ {
			c.w.l.tick(1)
			if c.col >= len(c.row) || c.row[c.col] == "" {
				c.put(text)
			}
		}
		c.out.rows[i] = c.row
	}
}

// shown is the text of the open cell. The value of a formula is the one that was saved with it. An error is none.
func (c *cellReader) shown() string {
	switch c.kind {
	case "s":
		if n, err := strconv.Atoi(strip(c.value)); err == nil && n >= 0 && n < len(c.w.shared) {
			return c.w.shared[n]
		}
		return ""
	case "inlineStr":
		return unescaped(c.text.String())
	case "str":
		return unescaped(c.value)
	case "d":
		return strings.TrimSuffix(c.value, "T00:00:00")
	case "b":
		return map[string]string{"0": "FALSE", "1": "TRUE"}[c.value]
	case "e":
		return ""
	}
	var f format
	if c.style >= 0 && c.style < len(c.w.formats) {
		f = c.w.formats[c.style]
	}
	return c.w.number(c.value, f)
}

// whole is a number as a program writes one that counts or names something. Its digits all matter.
var whole = regexp.MustCompile(`^-?\d+$`)

// number writes a number the way its format means it.
func (w *workbook) number(value string, f format) string {
	x, err := strconv.ParseFloat(strip(value), 64)
	if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
		return value
	}
	switch {
	case f.kind == percent:
		return decimal(x*100) + "%"
	case f.kind == money && x < 0:
		return "-" + f.symbol + decimal(-x)
	case f.kind == money:
		return f.symbol + decimal(x)
	case f.kind != plainNumber && x >= 0 && x <= lastDay:
		return w.timed(x, f.kind)
	case whole.MatchString(strip(value)):
		return strip(value)
	}
	return decimal(x)
}

// timed writes the days since the start of the calendar as a format of times means them.
func (w *workbook) timed(x float64, kind formatKind) string {
	switch kind {
	case duration:
		minutes := int(math.Round(x * 24 * 60))
		return strconv.Itoa(minutes/60) + ":" + twoDigits(minutes%60)
	case minuteClock:
		seconds := int(math.Round(x * 24 * 60 * 60))
		return twoDigits(seconds/60) + ":" + twoDigits(seconds%60)
	}
	return w.moment(x)
}

// twoDigits writes a number with at least two digits.
func twoDigits(n int) string {
	return strconv.Itoa(n/10) + strconv.Itoa(n%10)
}

// decimal writes a number with the 15 digits Excel keeps, so 0.1 + 0.2 is 0.3.
func decimal(x float64) string {
	y, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'g', 15, 64), 64)
	return strconv.FormatFloat(y, 'f', -1, 64)
}

// moment writes the days since the start of the file's calendar as a day, a time, or both. Excel counts a 29 February
// 1900 that never was, so the days before it are one off. Seconds are left out.
func (w *workbook) moment(x float64) string {
	days, part := math.Modf(x)
	minutes := int(math.Round(part*24*60*60)) / 60
	clock := time.Duration(minutes) * time.Minute
	if days == 0 && minutes > 0 {
		return w.from.Add(clock).Format("15:04")
	}
	if days == 60 && w.from.Year() == 1899 {
		return strings.TrimSpace("1900-02-29 " + strings.TrimPrefix(w.from.Add(clock).Format("15:04"), "00:00"))
	}
	if days < 60 && w.from.Year() == 1899 {
		days++
	}
	at := w.from.AddDate(0, 0, int(days)).Add(clock)
	if minutes == 0 {
		return at.Format(time.DateOnly)
	}
	return at.Format("2006-01-02 15:04")
}
