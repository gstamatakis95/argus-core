// Parse turns sources into text: transcripts, pages, PDF, Word, PowerPoint, spreadsheets, Markdown, plain
// text, HTML, subtitles and JSON exports. Every file becomes a RawDoc with one canonical body and segments that carry
// offsets into it. Offsets count Unicode code points.

package ingest

import (
	"archive/zip"
	"bytes"
	"cmp"
	"compress/zlib"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"golang.org/x/net/html"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Segment is a span of the body: a speaker turn, a page section or a table. Start and End count code points.
type Segment struct {
	Start   int            `json:"start"`
	End     int            `json:"end"`
	Kind    string         `json:"kind"`
	Speaker string         `json:"speaker,omitempty"`
	Role    string         `json:"role,omitempty"`
	Heading string         `json:"heading,omitempty"`
	TStart  string         `json:"t_start,omitempty"`
	Meta    map[string]any `json:"meta"`
}

// RawDoc is one source before it is stored: its kind (transcript or page), stable reference, title, body,
// segments and metadata.
type RawDoc struct {
	SourceType string         `json:"source_type"`
	SourceRef  string         `json:"source_ref"`
	Title      string         `json:"title"`
	Body       string         `json:"body"`
	Segments   []Segment      `json:"segments"`
	Meta       map[string]any `json:"meta"`
	// Line and Rank are where the source came in, for one of a queue that keeps an order (ports/stream).
	Line string `json:"-"`
	Rank string `json:"-"`
}

// Unreadable is a file that cannot be turned into text. The message is written for the person who dropped it.
type Unreadable struct {
	Msg string
}

// Error returns the message.
func (u *Unreadable) Error() string {
	return u.Msg
}

// Unwrap is the kind of refusal it is.
func (u *Unreadable) Unwrap() error { return fault.ErrInvalid }

// unreadable builds an Unreadable error.
func unreadable(msg string) error {
	return &Unreadable{Msg: msg}
}

// parseIsSpace tells whether a character is whitespace, the four separators below the space included.
func parseIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// fields splits a text at whitespace.
func fields(s string) []string {
	return strings.FieldsFunc(s, parseIsSpace)
}

// strip cuts the whitespace at both ends.
func strip(s string) string {
	return strings.TrimFunc(s, parseIsSpace)
}

// rstrip cuts the whitespace at the end.
func rstrip(s string) string {
	return strings.TrimRightFunc(s, parseIsSpace)
}

// lstrip cuts the whitespace at the start.
func lstrip(s string) string {
	return strings.TrimLeftFunc(s, parseIsSpace)
}

// squash collapses every run of whitespace (no-break spaces included) to one space and trims the ends.
// It writes word by word: a list of the words of a long text takes many times the memory of the text.
func squash(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for word := range strings.FieldsFuncSeq(s, parseIsSpace) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(word)
	}
	return b.String()
}

// splitLines splits a text at every kind of line break Unicode has, and leaves the breaks out.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			start = i + n
		case '\r':
			out = append(out, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				n++
			}
			start = i + n
		}
		i += n
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// textBuf builds a body and knows its length in code points and in bytes.
type textBuf struct {
	b strings.Builder
	n int
	l *limits
}

// add appends text.
func (t *textBuf) add(parts ...string) {
	for _, s := range parts {
		t.l.wrote(len(s))
		t.b.WriteString(s)
		t.n += utf8.RuneCountInString(s)
	}
}

// Len is the length in code points.
func (t *textBuf) Len() int {
	return t.n
}

// mark is a position of the buffer, in code points and in bytes.
func (t *textBuf) mark() [2]int {
	return [2]int{t.n, t.b.Len()}
}

// since returns the text written after a mark.
func (t *textBuf) since(m [2]int) string {
	return t.b.String()[m[1]:]
}

// String returns the body.
func (t *textBuf) String() string {
	return t.b.String()
}

// unicodeRE compiles a pattern whose \w, \d and \s mean the letters, digits and whitespace of Unicode, where Go's mean
// ASCII only.
func unicodeRE(p string) *regexp.Regexp {
	const word, digit, space = `\p{L}\p{N}_`, `\p{Nd}`, `\t-\r\x{1c}-\x{20}\x{85}\p{Z}`
	var b strings.Builder
	inClass := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\\' && i+1 < len(p):
			cls := map[byte]string{'w': word, 'd': digit, 's': space}[p[i+1]]
			neg := map[byte]string{'W': word, 'D': digit, 'S': space}[p[i+1]]
			switch {
			case neg != "" && !inClass:
				b.WriteString("[^" + neg + "]")
			case cls != "" && inClass:
				b.WriteString(cls)
			case cls != "":
				b.WriteString("[" + cls + "]")
			default:
				b.WriteString(p[i : i+2])
			}
			i++
			continue
		case c == '[' && !inClass:
			inClass = true
		case c == ']' && inClass:
			inClass = false
		}
		b.WriteByte(c)
	}
	return regexp.MustCompile(b.String())
}

// or returns the first value that says something, else the last.
func or(vals ...any) any {
	for _, v := range vals {
		if basic.Present(v) {
			return v
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return vals[len(vals)-1]
}

// parseOptStr is a string value, or "" for None.
func parseOptStr(v any) string {
	if v == nil {
		return ""
	}
	return basic.Show(v)
}

// ToUnicode CMaps. A font's ToUnicode map goes before its encoding whenever there is one. The codespace ranges also say
// how many bytes each character code takes, which the glyph widths need.

// cmapRange is a bfrange entry: codes lo to hi map to dst (a string to count up from, or an array of strings).
type cmapRange struct {
	lo, hi string
	dst    pdf.Value
}

// toUnicode is a parsed ToUnicode CMap.
type toUnicode struct {
	spaces [4][][2]string
	chars  map[string]string
	ranges []cmapRange
	l      *limits
}

// readToUnicode parses a ToUnicode stream, nil when it cannot be read. scratch is any dictionary, lent to the
// interpreter for the resource dictionaries the CMap program opens.
func readToUnicode(l *limits, strm, scratch pdf.Value) (m *toUnicode) {
	defer func() {
		if r := recover(); r != nil {
			passStop(r)
			m = nil
		}
	}()
	m = &toUnicode{chars: map[string]string{}, l: l}
	pdf.Interpret(strm, func(stk *pdf.Stack, op string) {
		l.tick(1)
		switch op {
		case "findresource":
			stk.Pop()
			stk.Pop()
			stk.Push(scratch)
		case "defineresource":
			stk.Pop()
			v := stk.Pop()
			stk.Pop()
			stk.Push(v)
		case "endcodespacerange":
			for stk.Len() >= 2 {
				hi, lo := stk.Pop().RawString(), stk.Pop().RawString()
				if len(lo) > 0 && len(lo) == len(hi) && len(lo) <= 4 {
					m.spaces[len(lo)-1] = append(m.spaces[len(lo)-1], [2]string{lo, hi})
				}
			}
		case "endbfchar":
			for stk.Len() >= 2 {
				repl, orig := stk.Pop().RawString(), stk.Pop().RawString()
				m.chars[orig] = utf16BE(repl)
			}
		case "endbfrange":
			for stk.Len() >= 3 {
				dst, hi, lo := stk.Pop(), stk.Pop().RawString(), stk.Pop().RawString()
				m.ranges = append(m.ranges, cmapRange{lo: lo, hi: hi, dst: dst})
			}
		case "begincodespacerange", "beginbfchar", "beginbfrange":
			stk.Pop()
		}
	})
	return m
}

// utf16BE decodes a big-endian UTF-16 string.
func utf16BE(s string) string {
	u := make([]uint16, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		u = append(u, uint16(s[i])<<8|uint16(s[i+1]))
	}
	return string(utf16.Decode(u))
}

// beUint reads a big-endian number.
func beUint(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n<<8 | int(s[i])
	}
	return n
}

// codeLen is how many bytes the code at the start of raw takes.
func (m *toUnicode) codeLen(raw string, fallback int) int {
	for n := 1; n <= 4 && n <= len(raw); n++ {
		for _, sp := range m.spaces[n-1] {
			if sp[0] <= raw[:n] && raw[:n] <= sp[1] {
				return n
			}
		}
	}
	return min(fallback, len(raw))
}

// lookup maps one code to text.
func (m *toUnicode) lookup(code string) (string, bool) {
	if s, ok := m.chars[code]; ok {
		return s, true
	}
	for _, r := range m.ranges {
		if len(r.lo) != len(code) || code < r.lo || code > r.hi {
			continue
		}
		off := beUint(code) - beUint(r.lo)
		if r.dst.Kind() == pdf.Array {
			return utf16BE(r.dst.Index(off).RawString()), true
		}
		s := []byte(r.dst.RawString())
		carry := off
		for i := len(s) - 1; i >= 0 && carry > 0; i-- {
			sum := int(s[i]) + carry&0xff
			s[i] = byte(sum)
			carry = carry>>8 + sum>>8
		}
		return utf16BE(string(s)), true
	}
	return "", false
}

// decode splits raw into codes and maps each to text, codes the map lacks fall back to the font's encoding.
func (m *toUnicode) decode(raw string, fallback int, char func(code string) string) (string, []int) {
	var text []byte
	var codes []int
	ranges := len(m.spaces[0]) + len(m.spaces[1]) + len(m.spaces[2]) + len(m.spaces[3])
	for len(raw) > 0 {
		m.l.tick(1 + (len(m.ranges)+ranges)/8)
		n := m.codeLen(raw, fallback)
		code := raw[:n]
		raw = raw[n:]
		codes = append(codes, beUint(code))
		s, ok := m.lookup(code)
		if !ok {
			s = char(code)
		}
		m.l.wrote(len(s))
		text = append(text, s...)
	}
	return string(text), codes
}

// codeOf finds the code that maps to a text, for single-character entries: the lowest one, so that every reading of a
// file finds the same.
func (m *toUnicode) codeOf(text string) (int, bool) {
	if m == nil {
		return 0, false
	}
	low, found := 0, false
	for code, s := range m.chars {
		if n := beUint(code); s == text && (!found || n < low) {
			low, found = n, true
		}
	}
	if found {
		return low, true
	}
	for _, r := range m.ranges {
		if r.dst.Kind() != pdf.String {
			continue
		}
		start, want := []rune(utf16BE(r.dst.RawString())), []rune(text)
		if len(start) != 1 || len(want) != 1 {
			continue
		}
		if want[0] >= start[0] && int(want[0]-start[0]) <= beUint(r.hi)-beUint(r.lo) {
			return beUint(r.lo) + int(want[0]-start[0]), true
		}
	}
	return 0, false
}

// CSV and TSV files. The character between the columns is found by looking at the first lines, because programs write
// commas, semicolons and tabs under the same extension.

// sniffed is how many lines are looked at to find the character between the columns.
const sniffed = 30

// sepLine is the first line with which Excel names the character between the columns.
var sepLine = regexp.MustCompile(`^(?i)"?sep=(.)"?\r?\n`)

// readCSV reads a file of rows as one sheet.
func readCSV(l *limits, text, ref, title string) (RawDoc, error) {
	comma := rune(0)
	if m := sepLine.FindStringSubmatch(text); m != nil {
		comma, text = []rune(m[1])[0], text[len(m[0]):]
	}
	if comma == 0 || comma == '"' {
		comma = separator(text)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes = comma, -1, true
	var s sheet
	last, open := 0, false
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return RawDoc{}, unreadable("This file could not be read as rows and columns (" + err.Error() + ").")
		}
		line, _ := r.FieldPos(0)
		if line > last+1 {
			s.add(l, nil)
		}
		last, _ = r.FieldPos(len(row) - 1)
		breaks := strings.Count(row[len(row)-1], "\n")
		last, open = last+breaks, breaks > 0
		s.add(l, row)
	}
	if open && !strings.HasSuffix(strings.TrimSpace(text), `"`) && strings.Count(text, `"`)%2 == 1 {
		return RawDoc{}, unreadable("A cell of this file starts with a quote that is never closed, so the rows " +
			"behind it cannot be told apart. Close it and drop the file again.")
	}
	return sheetsDoc(l, []sheet{s}, ref, title, nil)
}

// separator finds the character between the columns: the one that cuts the most of the first lines into the same number
// of columns as the first line it is in, and of those the one that makes the most columns.
func separator(text string) rune {
	best, most := ',', 0
	for _, c := range ",;\t|" {
		counts := counted(text, c)
		same := 0
		for _, n := range counts {
			if n == counts[0] {
				same++
			}
		}
		if score := same * 1000; same > 0 && score+counts[0] > most {
			best, most = c, score+counts[0]
		}
	}
	return best
}

// counted is how often a character stands outside quotes in each of the first lines that have it.
func counted(text string, c rune) []int {
	var out []int
	n, lines, quoted := 0, 0, false
	for _, r := range text + "\n" {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == c:
			n++
		case r == '\n':
			if n > 0 {
				out = append(out, n)
			}
			n, lines = 0, lines+1
		}
		if lines == sniffed {
			break
		}
	}
	return out
}

// One door for files people hand over: the extension decides the reader, and every reader returns the same
// kind of RawDoc.

// parseKinds maps a file extension to what a person would call the file, in the order the readers are listed.
var parseKinds = []struct{ Suffix, Name string }{
	{".pdf", "PDF"}, {".docx", "Word document"}, {".pptx", "Slides"}, {".xlsx", "Spreadsheet"},
	{".xlsm", "Spreadsheet"}, {".csv", "Spreadsheet"}, {".tsv", "Spreadsheet"}, {".md", "Markdown"},
	{".markdown", "Markdown"}, {".txt", "Text file"}, {".text", "Text file"}, {".html", "Web page"},
	{".htm", "Web page"}, {".xhtml", "Web page"}, {".vtt", "Call transcript"}, {".srt", "Call transcript"},
	{".json", "JSON"}, {".jsonl", "JSON"}, {".ndjson", "JSON"},
}

// Supported lists the extensions the readers know, without their dots.
func Supported() []string {
	out := make([]string, len(parseKinds))
	for i, k := range parseKinds {
		out[i] = k.Suffix[1:]
	}
	return out
}

// KindOf names the kind of a file by its extension, "" when no reader knows it.
func KindOf(name string) string {
	suf := strings.ToLower(suffix(name))
	for _, k := range parseKinds {
		if k.Suffix == suf {
			return k.Name
		}
	}
	return ""
}

// baseName is the last component of a path.
func baseName(name string) string {
	parts := strings.Split(strings.TrimRight(name, "/"), "/")
	return parts[len(parts)-1]
}

// suffix is a file name's extension with its dot.
func suffix(name string) string {
	n := baseName(name)
	i := strings.LastIndex(n, ".")
	if i > 0 && i < len(n)-1 {
		return n[i:]
	}
	return ""
}

// stem is a file name without its extension.
func stem(name string) string {
	n := baseName(name)
	return strings.TrimSuffix(n, suffix(n))
}

// cp1252 holds the characters of Windows-1252 bytes 0x80 to 0x9f. Zero marks a byte the code page leaves out.
var cp1252 = [32]rune{0x20ac, 0, 0x201a, 0x0192, 0x201e, 0x2026, 0x2020, 0x2021, 0x02c6, 0x2030, 0x0160, 0x2039,
	0x0152, 0, 0x017d, 0, 0, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022, 0x2013, 0x2014, 0x02dc, 0x2122, 0x0161, 0x203a,
	0x0153, 0, 0x017e, 0x0178}

// Decode reads text bytes: UTF-16 with a byte-order mark, else UTF-8 (a BOM dropped), else Windows-1252, else
// Latin-1. NUL characters are left out: they are no text, a database refuses them, and UTF-16 without a byte-order mark
// reads as text again without them.
func Decode(data []byte) string {
	return strings.ReplaceAll(decode(data), "\x00", "")
}

// decode is Decode with the NUL characters.
func decode(data []byte) string {
	if len(data) >= 2 && (data[0] == 0xff && data[1] == 0xfe || data[0] == 0xfe && data[1] == 0xff) {
		big := data[0] == 0xfe
		u := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			if big {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			} else {
				u = append(u, uint16(data[i+1])<<8|uint16(data[i]))
			}
		}
		return string(utf16.Decode(u))
	}
	if utf8.Valid(data) {
		return strings.TrimPrefix(string(data), "\ufeff")
	}
	out := make([]rune, len(data))
	for i, b := range data {
		out[i] = rune(b)
		if b >= 0x80 && b < 0xa0 {
			if cp1252[b-0x80] == 0 {
				return latin1(data)
			}
			out[i] = cp1252[b-0x80]
		}
	}
	return string(out)
}

// latin1 reads bytes as ISO-8859-1.
func latin1(data []byte) string {
	out := make([]rune, len(data))
	for i, b := range data {
		out[i] = rune(b)
	}
	return string(out)
}

var titleSep = regexp.MustCompile(`[_\-]+`)

// titleOf makes a title of a file's name without its extension.
func titleOf(st string) string {
	return strip(titleSep.ReplaceAllString(st, " "))
}

// Bytes reads one file that holds one document. A file with several records is refused.
func Bytes(ctx context.Context, name string, data []byte, ref string) (RawDoc, error) {
	raws, err := All(ctx, name, data, ref)
	if err != nil {
		return RawDoc{}, err
	}
	if len(raws) > 1 {
		return RawDoc{}, unreadable(fmt.Sprintf("This file has %d records, and one is asked for here.", len(raws)))
	}
	return raws[0], nil
}

// All reads one file. name decides the format, ref is the stable id of the source (default: the file name). A file
// with many JSON records becomes a document for each, any other file one. A file that is damaged, or that costs more
// time or memory than any real one, is refused with an Unreadable error. Only when ctx ends is that error returned
// instead.
func All(ctx context.Context, name string, data []byte, ref string) ([]RawDoc, error) {
	suf, st := strings.ToLower(suffix(name)), stem(name)
	if ref == "" {
		ref = baseName(name)
	}
	if KindOf(name) == "" {
		what := suf
		if what == "" {
			what = "Files without an extension"
		}
		return nil, unreadable(what + " is not a kind of file the reader knows. It reads " +
			strings.Join(Supported(), ", ") + ".")
	}
	if len(data) == 0 {
		return nil, unreadable("This file is empty.")
	}
	raws, err := guarded(ctx, func(l *limits) ([]RawDoc, error) {
		if slices.Contains(jsonFiles, suf) {
			return readJSON(l, Decode(data), ref, st)
		}
		raw, err := read(l, suf, st, data, ref)
		return []RawDoc{raw}, err
	})
	if err != nil {
		return nil, err
	}
	for i := range raws {
		raw := &raws[i]
		if strip(raw.Body) == "" {
			return nil, unreadable("No text could be read from this file.")
		}
		if raw.Title == "" || raw.Title == raw.SourceRef {
			raw.Title = cmp.Or(titleOf(st), raw.SourceRef)
		}
		meta := map[string]any{}
		maps.Copy(meta, raw.Meta)
		meta["format"] = suf[1:]
		raw.Meta = meta
	}
	return raws, nil
}

// formats are the formats Content reads. text is plain text or Markdown.
var formats = []string{"text", "transcript_json", "vtt", "srt", "transcript_text", "confluence_storage", "json"}

// Content reads text in one of the Formats, inside the same budgets as Bytes.
func Content(ctx context.Context, content, format, ref, title string, meta map[string]any) (RawDoc, error) {
	return guarded(ctx, func(l *limits) (RawDoc, error) {
		switch format {
		case "text":
			return textDoc(l, content, ref, title, meta), nil
		case "transcript_json":
			return transcriptJSONText(l, content, ref)
		case "vtt", "srt":
			return vttsrt(l, content, ref, title, meta), nil
		case "transcript_text":
			return transcriptText(l, content, ref, title, meta), nil
		case "confluence_storage":
			return confluenceStorage(l, content, ref, title, meta), nil
		case "json":
			return recordOf(l, content, ref, title, "", meta)
		}
		return RawDoc{}, unreadable("unknown format '" + format + "' (" + strings.Join(formats, ", ") + ")")
	})
}

// read dispatches to the reader of an extension.
func read(l *limits, suf, st string, data []byte, ref string) (RawDoc, error) {
	switch suf {
	case ".pdf":
		return readPDF(l, data, ref, "")
	case ".docx":
		return readDOCX(l, data, ref, "")
	case ".pptx":
		return readPPTX(l, data, ref, "")
	case ".xlsx", ".xlsm":
		return readXLSX(l, data, ref, titleOf(st))
	}
	text := Decode(data)
	switch suf {
	case ".csv", ".tsv":
		return readCSV(l, text, ref, titleOf(st))
	case ".vtt", ".srt":
		return vttsrt(l, text, ref, st, nil), nil
	case ".html", ".htm", ".xhtml":
		return readHTML(l, text, ref, "")
	}
	return textDoc(l, text, ref, "", map[string]any{}), nil
}

// HTML and Confluence storage format. The tree is built without a schema: tags nest as written (no implied closing), an
// end tag closes the nearest open tag of its name and is ignored when there is none, and void elements never hold
// children.

// nodeKind tells a tag from the kinds of string BeautifulSoup knows.
type nodeKind int

const (
	elemNode nodeKind = iota
	textNode
	commentNode
	doctypeNode
)

// hnode is one node of the tree.
type hnode struct {
	kind     nodeKind
	name     string
	data     string
	parent   *hnode
	children []*hnode
}

var voidTags = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "keygen": true, "link": true, "menuitem": true, "meta": true, "param": true,
	"source": true, "track": true, "wbr": true, "basefont": true, "bgsound": true, "command": true, "frame": true,
	"image": true, "isindex": true, "nextid": true, "spacer": true}

const (
	// maxDepth is how deep elements may lie inside each other. The readers walk the tree by recursion, and a tree as
	// deep as a file can spell would exhaust the stack, which nothing can recover from.
	maxDepth = 512
	// maxTag is the longest single tag or run of text, with room for a picture written into its tag.
	maxTag = 32 << 20
)

// rawTags hold nothing but text, so they may open below maxDepth.
var rawTags = map[string]bool{"script": true, "style": true}

// treeBuilder is the state of parseHTML: the node that is open, how many elements of each name are, those that were not
// opened because they lie too deep, and text not yet written to its node.
type treeBuilder struct {
	l     *limits
	cur   *hnode
	depth int
	open  map[string]int
	over  map[string]int
	text  strings.Builder
}

// parseHTML builds the tree of a document. The root has no name, like BeautifulSoup's "[document]". An element deeper
// than maxDepth is kept empty and what it holds goes to the element around it.
func parseHTML(l *limits, src string) *hnode {
	root := &hnode{kind: elemNode}
	t := &treeBuilder{l: l, cur: root, open: map[string]int{}, over: map[string]int{}}
	z := html.NewTokenizer(strings.NewReader(src))
	z.AllowCDATA(true)
	if l != nil {
		z.SetMaxBuf(maxTag)
	}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			t.flush()
			if errors.Is(z.Err(), html.ErrBufferExceeded) {
				refuse(tooMuch)
			}
			return root
		}
		t.token(tt, z)
	}
}

// token adds one token to the tree.
func (t *treeBuilder) token(tt html.TokenType, z *html.Tokenizer) {
	t.l.tick(1)
	switch tt {
	case html.TextToken:
		t.text.Write(z.Text())
	case html.CommentToken:
		t.child(&hnode{kind: commentNode, data: string(z.Text())})
	case html.DoctypeToken:
		t.child(&hnode{kind: doctypeNode, data: string(z.Text())})
	case html.StartTagToken, html.SelfClosingTagToken:
		name, _ := z.TagName()
		n := &hnode{kind: elemNode, name: string(name)}
		t.child(n)
		if tt == html.StartTagToken && !voidTags[n.name] {
			t.enter(n)
		}
	case html.EndTagToken:
		name, _ := z.TagName()
		t.close(string(name))
	}
}

// flush writes the text read so far as one string. An end tag that closes nothing does not part it.
func (t *treeBuilder) flush() {
	if t.text.Len() == 0 {
		return
	}
	s := t.text.String()
	t.text.Reset()
	t.child(&hnode{kind: textNode, data: s})
}

// child appends a node to the open one.
func (t *treeBuilder) child(n *hnode) {
	t.flush()
	if n.kind == textNode {
		t.l.made(textPart)
	} else {
		t.l.made(nodePart)
	}
	n.parent = t.cur
	t.cur.children = append(t.cur.children, n)
}

// enter opens an element, unless it lies too deep.
func (t *treeBuilder) enter(n *hnode) {
	if t.depth >= maxDepth && !rawTags[n.name] {
		t.l.made(itemPart)
		t.over[n.name]++
		return
	}
	t.cur, t.depth = n, t.depth+1
	t.open[n.name]++
}

// close closes the nearest open element of a name, and what is open inside it. A name that is not open is ignored.
func (t *treeBuilder) close(name string) {
	if t.over[name] > 0 {
		t.over[name]--
		return
	}
	if t.open[name] == 0 {
		return
	}
	t.flush()
	clear(t.over)
	for closed := false; !closed; {
		closed = t.cur.name == name
		t.open[t.cur.name]--
		t.cur, t.depth = t.cur.parent, t.depth-1
	}
}

// skipText holds strings that get_text leaves out.
var skipText = map[string]bool{"script": true, "style": true, "template": true}

// strings lists the text of a subtree in document order, as BeautifulSoup's get_text sees it.
func (n *hnode) strings(out []string) []string {
	for _, c := range n.children {
		switch {
		case c.kind == textNode:
			out = append(out, c.data)
		case c.kind == elemNode && !skipText[c.name]:
			out = c.strings(out)
		}
	}
	return out
}

// textOf is the words of a node on one line.
func (n *hnode) textOf(l *limits) string {
	l.tick(64)
	var parts []string
	for _, s := range n.strings(nil) {
		if s = strip(s); s != "" {
			parts = append(parts, s)
		}
	}
	out := squash(strings.Join(parts, " "))
	l.wrote(len(out) + len(parts))
	return out
}

// findAll lists the descendants (or with shallow, the children) whose name is one of names.
func (n *hnode) findAll(shallow bool, names ...string) []*hnode {
	var out []*hnode
	for _, c := range n.children {
		if c.kind != elemNode {
			continue
		}
		if slices.Contains(names, c.name) {
			out = append(out, c)
		}
		if !shallow {
			out = append(out, c.findAll(false, names...)...)
		}
	}
	return out
}

// remove takes out every element with one of the names, and every comment and doctype.
func (n *hnode) remove(names map[string]bool) {
	kept := n.children[:0]
	for _, c := range n.children {
		if c.kind == commentNode || c.kind == doctypeNode || (c.kind == elemNode && names[c.name]) {
			continue
		}
		if c.kind == elemNode {
			c.remove(names)
		}
		kept = append(kept, c)
	}
	n.children = kept
}

var hTag = regexp.MustCompile(`^h[1-6]$`)

// textParents are the nodes whose loose strings the Confluence reader keeps.
var textParents = map[string]bool{"": true, "div": true, "ac:rich-text-body": true, "body": true}

// storage is the state of the Confluence storage reader.
type storage struct {
	pageBuilder
}

// walk lays out the children of a node.
func (s *storage) walk(n *hnode) {
	for _, c := range n.children {
		if c.kind != elemNode {
			if strip(c.data) != "" && textParents[n.name] {
				s.body.add(squash(c.data), "\n")
			}
			continue
		}
		s.element(c)
	}
}

// element lays out one element.
func (s *storage) element(c *hnode) {
	switch {
	case hTag.MatchString(c.name):
		s.closeSection()
		level, _ := strconv.Atoi(c.name[1:])
		t := c.textOf(s.body.l)
		s.push(level, t)
		s.body.add(strings.Repeat("#", level), " ", t, "\n")
	case c.name == "p":
		if t := c.textOf(s.body.l); t != "" {
			s.body.add(t, "\n")
		}
	case c.name == "ul" || c.name == "ol":
		for _, li := range c.findAll(true, "li") {
			s.body.add("- ", li.textOf(s.body.l), "\n")
		}
	case c.name == "table":
		s.htmlTable(c)
	case c.name == "script" || c.name == "style":
	default:
		s.walk(c)
	}
}

// htmlTable lays out a table as Markdown rows with a table segment.
func (s *storage) htmlTable(c *hnode) {
	var rows [][]string
	for _, tr := range c.findAll(false, "tr") {
		var row []string
		has := false
		for _, cell := range tr.findAll(false, "th", "td") {
			t := cell.textOf(s.body.l)
			row = append(row, t)
			has = has || t != ""
		}
		if has {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return
	}
	t0 := s.body.Len()
	s.body.add("| ", strings.Join(rows[0], " | "), " |\n", "|", strings.Repeat("---|", len(rows[0])), "\n")
	for _, r := range rows[1:] {
		s.body.add("| ", strings.Join(r, " | "), " |\n")
	}
	s.table(t0, rows[0], len(rows)-1)
}

// ConfluenceStorage converts Confluence storage-format XHTML to canonical Markdown with section and table
// segments.
func ConfluenceStorage(src, ref, title string, meta map[string]any) RawDoc {
	return confluenceStorage(nil, src, ref, title, meta)
}

// confluenceStorage is ConfluenceStorage inside the budgets of a file.
func confluenceStorage(l *limits, src, ref, title string, meta map[string]any) RawDoc {
	return storageDoc(l, parseHTML(l, src), ref, title, meta)
}

// storageDoc lays out a parsed tree.
func storageDoc(l *limits, root *hnode, ref, title string, meta map[string]any) RawDoc {
	s := &storage{newPage(l, title)}
	s.walk(root)
	s.closeSection()
	if meta == nil {
		meta = map[string]any{}
	}
	segs := s.segs
	if segs == nil {
		segs = []Segment{}
	}
	return RawDoc{SourceType: "page", SourceRef: ref, Title: cmp.Or(title, ref), Body: s.body.String(),
		Segments: segs, Meta: meta}
}

var dropTags = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true,
	"nav": true, "head": true}

// readHTML reads a web page: the structured reader where it covers the page's words, else every line of text.
func readHTML(l *limits, text, ref, title string) (RawDoc, error) {
	root := parseHTML(l, text)
	root.remove(nil)
	docTitle := ""
	if t := root.findAll(false, "title"); len(t) > 0 {
		docTitle = squash(strings.Join(t[0].strings(nil), ""))
	}
	root.remove(dropTags)
	var plain []string
	total := 0
	for ln := range strings.SplitSeq(strings.Join(root.strings(nil), "\n"), "\n") {
		if ln = squash(ln); ln != "" {
			plain = append(plain, ln)
			total += utf8.RuneCountInString(ln)
		}
	}
	raw := storageDoc(l, reparse(l, root), ref, cmp.Or(title, docTitle, ref), nil)
	if float64(utf8.RuneCountInString(raw.Body)) < 0.6*float64(total) {
		lines := make([]string, 0, 2*len(plain))
		for _, ln := range plain {
			lines = append(lines, ln, "")
		}
		raw = pageFromLines(l, lines, ref, cmp.Or(title, docTitle), nil)
	}
	if strip(raw.Body) == "" {
		return raw, unreadable("This page has no text in it.")
	}
	return raw, nil
}

// reparse serialises a cleaned tree and reads it again, so that joined text nodes are one.
func reparse(l *limits, root *hnode) (out *hnode) {
	var b bytes.Buffer
	root.render(&b)
	l.again(func() { out = parseHTML(l, b.String()) })
	return out
}

// render writes a subtree back as markup.
func (n *hnode) render(b *bytes.Buffer) {
	for _, c := range n.children {
		switch c.kind {
		case textNode:
			if c.parent != nil && skipText[c.parent.name] {
				b.WriteString(c.data)
			} else {
				b.WriteString(html.EscapeString(c.data))
			}
		case elemNode:
			b.WriteString("<" + c.name + ">")
			if voidTags[c.name] {
				continue
			}
			c.render(b)
			b.WriteString("</" + c.name + ">")
		}
	}
}

// JSON files. A transcript ({"turns": [...]}) and a page ({"storage": "<p>..."}) that another system exported are read
// as what they are. Every other object is a record: one document whose fields all stay together (kit/record). A list
// of objects, or one object after the other as in JSON Lines, is a document for each.

const (
	// mostRecords is how many records a file may have.
	mostRecords = 10_000
	noFields    = "This JSON has no records: a record is an object with named fields, like {\"host\": \"web-1\"}."
)

// jsonFiles are the extensions of JSON files.
var jsonFiles = []string{".json", ".jsonl", ".ndjson"}

// readJSON reads the documents of a JSON file.
func readJSON(l *limits, text, ref, st string) ([]RawDoc, error) {
	l.made(itemPart * jsonValues(text))
	objects, err := objectsIn(text)
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	out := make([]RawDoc, 0, len(objects))
	for i, raw := range objects {
		one, err := document(l, raw, ref, st)
		if err != nil && len(objects) > 1 {
			return nil, unreadable(fmt.Sprintf("Record %d: %s", i+1, err.Error()))
		}
		if err != nil {
			return nil, err
		}
		if len(objects) > 1 {
			one.SourceRef = ownRef(one, ref, i+1, refs)
		}
		out = append(out, one)
	}
	return out, nil
}

// ownRef gives a document of a file with several a reference of its own: the one that it has already, else that of the
// file with its id or its place. A second one with the same gets a number.
func ownRef(one RawDoc, file string, place int, taken map[string]bool) string {
	name := one.SourceRef
	if _, isRecord := record.Of(one.Meta); isRecord || name == file {
		name = file + "#" + cmp.Or(parseOptStr(one.Meta["id"]), fmt.Sprint(place))
	}
	free := name
	for n := 2; taken[free]; n++ {
		free = fmt.Sprintf("%s (%d)", name, n)
	}
	taken[free] = true
	return free
}

// objectsIn finds the objects of a JSON text: the values that follow one another, and the items of a list. An object
// with nothing but one list of objects, such as {"alerts": [...]}, counts as that list.
func objectsIn(text string) ([]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	var out []json.RawMessage
	for {
		var v json.RawMessage
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			rest := strings.TrimLeft(text[min(int(dec.InputOffset()), len(text)):], " \t\r\n")
			line := 1 + strings.Count(text[:len(text)-len(rest)], "\n")
			return nil, unreadable(fmt.Sprintf("This is not valid JSON (line %d: %s).", line, err.Error()))
		}
		out = append(out, unwrapped(v)...)
	}
	for _, v := range out {
		if !isObject(v) {
			return nil, unreadable(noFields)
		}
	}
	if len(out) == 0 {
		return nil, unreadable(noFields)
	}
	if len(out) > mostRecords {
		return nil, unreadable(fmt.Sprintf("This file has %d records, and at most %d are read from one file. Split it "+
			"and drop the pieces, or load it with argus load.", len(out), mostRecords))
	}
	return out, nil
}

// isObject tells whether a JSON value is an object.
func isObject(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) > 0 && v[0] == '{'
}

// unwrapped are the items of a list, else the value itself.
func unwrapped(v json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	if json.Unmarshal(v, &items) == nil {
		return items
	}
	var only map[string]json.RawMessage
	if json.Unmarshal(v, &only) != nil || len(only) != 1 {
		return []json.RawMessage{v}
	}
	for name, inner := range only {
		if name != "turns" && json.Unmarshal(inner, &items) == nil && len(items) > 0 && isObject(items[0]) {
			return items
		}
	}
	return []json.RawMessage{v}
}

// document reads one object as a transcript, a page or a record.
func document(l *limits, raw json.RawMessage, ref, st string) (RawDoc, error) {
	var d map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	page, isText := d["storage"].(string)
	isPage := d["source_type"] == "page" || isText && strings.Contains(page, "<")
	_, isTalk := d["turns"].([]any)
	if !isPage && !isTalk {
		return recordOf(l, string(raw), ref, "", titleOf(st), nil)
	}
	return exported(l, raw, isPage, basic.Show(d["id"]), ref, st)
}

// exported reads one object as the page or the transcript that another system wrote. id is its id with all digits.
func exported(l *limits, raw json.RawMessage, isPage bool, id, ref, st string) (RawDoc, error) {
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return RawDoc{}, unreadable("This is not valid JSON (" + err.Error() + ").")
	}
	if basic.Present(d["id"]) {
		ref = id
	}
	if !isPage {
		return transcriptJSON(l, d, ref), nil
	}
	body, ok := d["storage"]
	if !ok {
		body = parseOptStr(d["body"])
	}
	meta := map[string]any{}
	for k, x := range d {
		if k != "storage" && k != "body" && k != "title" {
			meta[k] = x
		}
	}
	title, has := d["title"]
	if !has {
		title = st
	}
	return confluenceStorage(l, basic.Show(body), ref, parseOptStr(title), meta), nil
}

// recordOf reads one object as a record from a source of some name.
func recordOf(l *limits, content, ref, title, from string, meta map[string]any) (RawDoc, error) {
	if !isObject(json.RawMessage(content)) {
		return RawDoc{}, unreadable(noFields)
	}
	fields, err := record.Flatten(json.RawMessage(content))
	if err != nil {
		return RawDoc{}, unreadable("This record cannot be read (" + err.Error() + ").")
	}
	if len(fields) == 0 {
		return RawDoc{}, unreadable("This record is empty.")
	}
	l.made(itemPart * len(fields))
	return asRecord(l, fields, ref, title, from, meta), nil
}

// Record is the document of a record with some fields, from a source of some name. A title, an id or a date that is
// given wins over what the fields say.
func Record(fields []record.Field, ref, title, from string, meta map[string]any) RawDoc {
	return asRecord(nil, fields, ref, title, from, meta)
}

// asRecord is Record inside the budgets of a file.
func asRecord(l *limits, fields []record.Field, ref, title, from string, meta map[string]any) RawDoc {
	body, parts, about := record.Layout(fields)
	l.wrote(len(body))
	out := map[string]any{}
	maps.Copy(out, meta)
	about.From = from
	id := record.ID(fields)
	for k, v := range map[string]string{"date": record.When(fields), "id": id} {
		if _, given := out[k]; !given && v != "" {
			out[k] = v
		}
	}
	out[record.Meta] = about.Value()
	raw := RawDoc{SourceType: "page", SourceRef: ref, Title: cmp.Or(title, record.Title(fields), id), Body: body,
		Meta: out}
	for _, p := range parts {
		raw.Segments = append(raw.Segments, partSegment(p))
	}
	return raw
}

// partSegment is a part of a record as a segment: the lines of the fields, or prose under its path.
func partSegment(p record.Part) Segment {
	if p.Prose == "" {
		return Segment{Start: p.Start, End: p.End, Kind: record.Kind, Meta: map[string]any{}}
	}
	return Segment{Start: p.Start, End: p.End, Kind: "section", Heading: p.Prose, Meta: map[string]any{}}
}

// What reading one file may cost. A small file can describe an enormous one, so every reader spends from a budget:
// time, text produced and things made. A reader that runs out stops at once with a reason for the person who dropped
// the file. The budgets are far above what real files need, and a process with little memory sets smaller ones
// (read_memory_mb). Of the files that take much memory a process reads one at a time.

const (
	// maxTime is the longest one file may take to read.
	maxTime = 2 * time.Minute
	// fullMemory is the budget in MB that maxText and maxParts are made for, about the most one file takes.
	fullMemory = 3000
	// heavyShare is the part of a budget after which a file counts as one that takes much memory.
	heavyShare = 20
	// maxText is how many bytes of text the reader may produce, counted at every step that copies text.
	maxText = 256 << 20
	// maxParts is the budget for the things made of one file, each of which counts for about the memory it takes.
	// What bounds how many there can be is mostly the size of the file, so this is far above large real ones.
	maxParts = 20_000_000
	// textPart is what a text of a web page counts for. Pages have one in every gap between two elements.
	textPart = 1
	// nodePart is what an element of a web page counts for, and a run of text in a PDF.
	nodePart = 2
	// itemPart is what an element of an Office file, a line, a turn or a JSON value counts for, and an element of a
	// web page that lies too deep to be one of a page that somebody made.
	itemPart = 5
	// segmentPart is what a segment counts for.
	segmentPart = 20
	// tickEvery is how many steps pass between two looks at the clock.
	tickEvery = 4096
)

// The reasons a file over a budget is refused for.
const (
	tooLong  = "This file took too long to read. It may be damaged. Split it or save it again and drop it again."
	tooMuch  = "This file unpacks to more than the reader accepts."
	tooOdd   = "This file has an unexpected structure and was not read."
	tooParts = "This file has more parts than the reader accepts. Split it and drop the pieces."
)

// limits is what is left of the budgets of one file. A nil one never ends.
type limits struct {
	ctx      context.Context
	steps    int
	text     int
	parts    int
	maxText  int
	maxParts int
	ahead    int // bytes that were put together and are not yet counted as text
	heavy    bool
}

// heavy is the turn of the one file with much in it that the process reads.
var heavy = make(chan struct{}, 1)

// allowed is the memory in MB that reading one file may take. Zero is the full budget.
var allowed atomic.Int64

// Allow sets about how much memory in MB the process may take to read one file, from 64 to 3000, which is also what
// zero stands for.
func Allow(mb int) { allowed.Store(int64(mb)) }

// memory is the budget in MB that holds.
func memory() int {
	mb := int(allowed.Load())
	if mb == 0 {
		return fullMemory
	}
	return min(max(mb, 64), fullMemory)
}

// newLimits makes the budgets of one file, smaller than the full ones when the process has less memory for it.
func newLimits(ctx context.Context) *limits {
	mb := memory()
	return &limits{ctx: ctx, maxText: maxText / fullMemory * mb, maxParts: maxParts / fullMemory * mb}
}

// weigh waits for the turn of a file that turns out to take much memory. It keeps the turn until it was read.
func (l *limits) weigh() {
	if l.heavy || l.text < maxText/heavyShare && l.parts < maxParts/heavyShare {
		return
	}
	select {
	case heavy <- struct{}{}:
		l.heavy = true
	case <-l.ctx.Done():
		panic(stop{l.ctx.Err()})
	}
}

// done gives the turn to the next file.
func (l *limits) done() {
	if l.heavy {
		<-heavy
	}
}

// stop is the panic that ends a reader whose budget is spent. guarded turns it into an error.
type stop struct {
	err error
}

// refuse ends the reading with a reason.
func refuse(msg string) {
	panic(stop{unreadable(msg)})
}

// passStop lets a stop through a recover that is meant for the faults of a file.
func passStop(r any) {
	if s, ok := r.(stop); ok {
		panic(s)
	}
}

// tick counts n steps of work and ends the reading when its time is up.
func (l *limits) tick(n int) {
	if l == nil {
		return
	}
	if l.steps += n; l.steps < tickEvery {
		return
	}
	l.steps = 0
	if err := l.ctx.Err(); err != nil {
		panic(stop{err})
	}
}

// wrote counts n bytes of text produced.
func (l *limits) wrote(n int) {
	if l == nil {
		return
	}
	if l.text += n; l.text > l.maxText {
		refuse(tooMuch)
	}
	l.weigh()
	l.tick(1 + n/64)
}

// laidOut counts n bytes that a reader puts together before it writes them, so that a small file which repeats a long
// text ends here. written starts that count anew.
func (l *limits) laidOut(n int) {
	if l == nil {
		return
	}
	if l.ahead += n; l.text+l.ahead > l.maxText {
		refuse(tooMuch)
	}
	l.tick(1 + n/64)
}

// written forgets what was put together, because it is counted as text from here on.
func (l *limits) written() {
	if l != nil {
		l.ahead = 0
	}
}

// made counts n things made.
func (l *limits) made(n int) {
	if l == nil {
		return
	}
	if l.parts += n; l.parts > l.maxParts {
		refuse(tooParts)
	}
	l.weigh()
	l.tick(n)
}

// again runs a step that makes what was made before once more, in place of it, so that it is not counted twice.
func (l *limits) again(step func()) {
	if l == nil {
		step()
		return
	}
	was := l.parts
	l.parts = 0
	step()
	l.parts = was
}

// guarded runs a reader inside its budgets. A reader that fails in a way nobody foresaw refuses the file too. When the
// caller's own context ended, its error is returned, because then the file is not to blame.
func guarded[T any](ctx context.Context, fn func(l *limits) (T, error)) (out T, err error) {
	own, cancel := context.WithTimeout(ctx, maxTime)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			var none T
			out, err = none, reasonOf(ctx, r)
		}
	}()
	l := newLimits(own)
	defer l.done()
	return fn(l)
}

// reasonOf is the error behind a panic of a reader.
func reasonOf(ctx context.Context, r any) error {
	s, ok := r.(stop)
	switch {
	case !ok:
		slog.WarnContext(ctx, "a reader failed on a file", "err", r)
		return unreadable(tooOdd)
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(s.err, context.DeadlineExceeded):
		return unreadable(tooLong)
	}
	return s.err
}

// Word and PowerPoint files: zip archives of XML, read with archive/zip and encoding/xml. Paragraph styles give
// headings and list items, tables become Markdown rows, and each slide is a section under its title.

const (
	nsW  = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsA  = "http://schemas.openxmlformats.org/drawingml/2006/main"
	nsP  = "http://schemas.openxmlformats.org/presentationml/2006/main"
	nsDC = "http://purl.org/dc/terms/"
)

const (
	// maxXML is the most the parts read of one Office file may unpack to together. A zip bomb stops here.
	maxXML = 80 * 1024 * 1024
	// maxNesting is how deep elements may lie inside each other.
	maxNesting = 1000
	// maxAttrs is how many attributes one element may have.
	maxAttrs = 1 << 16
	// maxSlides is how many slides are read.
	maxSlides = 2000
)

// xnode is one XML element as ElementTree sees it: its name, attributes, the text before its first child, and
// its children.
type xnode struct {
	space, local string
	attrs        []xml.Attr
	text         string
	children     []*xnode
}

// is tells whether the element has a namespace and local name.
func (n *xnode) is(space, local string) bool {
	return n.space == space && n.local == local
}

// attr returns an attribute by local name and namespace ("" for none).
func (n *xnode) attr(space, local string) string {
	for _, a := range n.attrs {
		if a.Name.Space == space && a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// asked keeps the attributes a reader asks for, the first of each: the style of a paragraph and the type of a
// placeholder. Word writes many more on every element, and they are not worth their memory.
func asked(all []xml.Attr) []xml.Attr {
	var out []xml.Attr
	var val, typ bool
	for _, a := range all {
		switch {
		case !val && a.Name.Space == nsW && a.Name.Local == "val":
			val = true
		case !typ && a.Name.Space == "" && a.Name.Local == "type":
			typ = true
		default:
			continue
		}
		out = append(out, a)
	}
	return out
}

// iter lists the element and its descendants in document order, as ElementTree's iter does.
func (n *xnode) iter(out []*xnode) []*xnode {
	out = append(out, n)
	for _, c := range n.children {
		out = c.iter(out)
	}
	return out
}

// iterTag lists an element and its descendants with a name.
func iterTag(l *limits, n *xnode, space, local string) []*xnode {
	var out []*xnode
	all := n.iter(nil)
	l.tick(len(all))
	for _, x := range all {
		if x.is(space, local) {
			out = append(out, x)
		}
	}
	return out
}

// find returns the first child with a name, or nil.
func (n *xnode) find(space, local string) *xnode {
	for _, c := range n.children {
		if c.is(space, local) {
			return c
		}
	}
	return nil
}

// findAll lists the children with a name.
func (n *xnode) findAll(space, local string) []*xnode {
	var out []*xnode
	for _, c := range n.children {
		if c.is(space, local) {
			out = append(out, c)
		}
	}
	return out
}

// parseXML builds the element tree of a document.
func parseXML(l *limits, data []byte) (*xnode, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	b := &xmlTree{l: l}
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(b.stack) >= maxNesting {
				return nil, unreadable(tooOdd)
			}
			b.start(t)
		case xml.EndElement:
			b.settle()
			b.stack = b.stack[:len(b.stack)-1]
		case xml.CharData:
			if b.leaf() != nil {
				b.text.Write(t)
			}
		}
	}
	if b.root == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return b.root, nil
}

// xmlTree makes the element tree while a document is read. The stack are the elements that are open.
type xmlTree struct {
	l     *limits
	root  *xnode
	stack []*xnode
	text  strings.Builder
}

// leaf is the innermost open element while it has no children, nil otherwise.
func (b *xmlTree) leaf() *xnode {
	if k := len(b.stack); k > 0 && len(b.stack[k-1].children) == 0 {
		return b.stack[k-1]
	}
	return nil
}

// settle gives a leaf the text that was read since the last tag.
func (b *xmlTree) settle() {
	if n := b.leaf(); n != nil {
		n.text = b.text.String()
	}
	b.text.Reset()
}

// start opens an element.
func (b *xmlTree) start(t xml.StartElement) {
	b.l.made(itemPart)
	b.l.tick(len(t.Attr))
	b.settle()
	n := &xnode{space: t.Name.Space, local: t.Name.Local, attrs: asked(t.Attr)}
	if k := len(b.stack); k > 0 {
		b.stack[k-1].children = append(b.stack[k-1].children, n)
	} else {
		b.root = n
	}
	b.stack = append(b.stack, n)
}

// crowded tells whether one tag of a document has more attributes than maxAttrs. The decoder reads a whole tag before
// it returns it, so this is looked at first.
func crowded(data []byte) bool {
	for len(data) > 0 {
		tag := data
		if i := bytes.IndexByte(data[1:], '<'); i >= 0 {
			tag = data[:i+1]
		}
		if len(tag) > maxAttrs && bytes.Count(tag, []byte("=")) > maxAttrs {
			return true
		}
		data = data[len(tag):]
	}
	return false
}

// officeFile is an open Office file: its parts by name and how much they may still unpack to.
type officeFile struct {
	l     *limits
	names []string
	parts map[string]*zip.File
	left  int64
}

// raw reads the bytes of one part of an Office file, nil when it is missing.
func (o *officeFile) raw(name string) ([]byte, error) {
	f := o.parts[name]
	if f == nil {
		return nil, nil
	}
	if f.UncompressedSize64 > uint64(o.left) {
		return nil, unreadable(tooMuch)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, o.left+1))
	if err != nil {
		return nil, err
	}
	if o.left -= int64(len(raw)); o.left < 0 {
		return nil, unreadable(tooMuch)
	}
	head := raw[:min(len(raw), 2048)]
	if bytes.Contains(head, []byte("<!DOCTYPE")) || bytes.Contains(head, []byte("<!ENTITY")) || crowded(raw) {
		return nil, unreadable(tooOdd)
	}
	return raw, nil
}

// part reads one part of an Office file as a tree of elements, nil when it is missing.
func (o *officeFile) part(name string) (*xnode, error) {
	raw, err := o.raw(name)
	if err != nil || raw == nil {
		return nil, err
	}
	return parseXML(o.l, raw)
}

// office opens an Office file as a zip archive.
func office(l *limits, data []byte, what string) (*officeFile, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, unreadable("This is not a readable " + what + ". Old binary formats (.doc, .ppt, .xls) are " +
			"not supported, and neither are files with a password: save it as .docx, .pptx, .xlsx or PDF.")
	}
	o := &officeFile{l: l, parts: make(map[string]*zip.File, len(z.File)), left: maxXML}
	for _, f := range z.File {
		if o.parts[f.Name] == nil {
			o.parts[f.Name] = f
			o.names = append(o.names, f.Name)
		}
	}
	return o, nil
}

var dayRe = unicodeRE(`^\d{4}-\d{2}-\d{2}`)

// coreDate is the day the file was last modified (or created), from its core properties.
func coreDate(o *officeFile) (string, error) {
	core, err := o.part("docProps/core.xml")
	if err != nil || core == nil {
		return "", err
	}
	for _, tag := range []string{"modified", "created"} {
		if el := core.find(nsDC, tag); el != nil && el.text != "" && dayRe.MatchString(el.text) {
			return string([]rune(el.text)[:10]), nil
		}
	}
	return "", nil
}

// wText is the words of a Word element: its text runs, with tabs and breaks as spaces.
func wText(l *limits, el *xnode) string {
	var b strings.Builder
	all := el.iter(nil)
	l.tick(len(all))
	for _, n := range all {
		switch {
		case n.is(nsW, "t"):
			b.WriteString(n.text)
		case n.is(nsW, "tab"), n.is(nsW, "br"), n.is(nsW, "cr"):
			b.WriteString(" ")
		}
	}
	l.wrote(b.Len())
	return squash(b.String())
}

// mdTable renders rows as Markdown table lines.
func mdTable(rows [][]string) []string {
	out := []string{"| " + strings.Join(rows[0], " | ") + " |", "|" + strings.Repeat("---|", len(rows[0]))}
	for _, r := range rows[1:] {
		out = append(out, "| "+strings.Join(r, " | ")+" |")
	}
	return out
}

// nonEmptyRows keeps the rows with at least one filled cell.
func nonEmptyRows(rows [][]string) [][]string {
	var out [][]string
	for _, r := range rows {
		for _, c := range r {
			if c != "" {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

var headingStyle = unicodeRE(`(?i)^heading\s*(\d)`)

// docxParagraph lays out one Word paragraph.
func docxParagraph(l *limits, el *xnode) []string {
	text := wText(l, el)
	if text == "" {
		return []string{""}
	}
	ppr := el.find(nsW, "pPr")
	sval := ""
	if ppr != nil {
		if st := ppr.find(nsW, "pStyle"); st != nil {
			sval = st.attr(nsW, "val")
		}
	}
	hm := headingStyle.FindStringSubmatch(sval)
	switch {
	case hm != nil || strings.ToLower(sval) == "title":
		level := 1
		if hm != nil {
			level, _ = strconv.Atoi(hm[1])
		}
		return []string{"", strings.Repeat("#", level) + " " + text}
	case (ppr != nil && ppr.find(nsW, "numPr") != nil) || strings.HasPrefix(strings.ToLower(sval), "list"):
		return []string{"- " + text}
	}
	return []string{"", text}
}

// docxTable lays out one Word table.
func docxTable(l *limits, el *xnode) []string {
	var rows [][]string
	for _, tr := range el.findAll(nsW, "tr") {
		var row []string
		for _, c := range tr.findAll(nsW, "tc") {
			row = append(row, strings.ReplaceAll(wText(l, c), "|", "/"))
		}
		rows = append(rows, row)
	}
	if rows = nonEmptyRows(rows); len(rows) == 0 {
		return nil
	}
	return append(append([]string{""}, mdTable(rows)...), "")
}

// readDOCX reads a Word document.
func readDOCX(l *limits, data []byte, ref, title string) (RawDoc, error) {
	o, err := office(l, data, "Word document")
	if err != nil {
		return RawDoc{}, err
	}
	doc, err := o.part("word/document.xml")
	if err != nil {
		return RawDoc{}, err
	}
	if doc == nil {
		return RawDoc{}, unreadable("This is not a readable Word document (.docx).")
	}
	date, err := coreDate(o)
	if err != nil {
		return RawDoc{}, err
	}
	var lines []string
	if body := doc.find(nsW, "body"); body != nil {
		for _, el := range body.children {
			switch {
			case el.is(nsW, "p"):
				lines = append(lines, docxParagraph(l, el)...)
			case el.is(nsW, "tbl"):
				lines = append(lines, docxTable(l, el)...)
			}
		}
	}
	if !anyText(lines) {
		return RawDoc{}, unreadable("This Word document has no text in it.")
	}
	meta := map[string]any{}
	if date != "" {
		meta["date"] = date
	}
	if looksLikeTranscript(lines) {
		return transcriptFromLines(l, lines, ref, title, meta), nil
	}
	return pageFromLines(l, lines, ref, title, meta), nil
}

// anyText tells whether any line holds words.
func anyText(lines []string) bool {
	for _, ln := range lines {
		if strip(ln) != "" {
			return true
		}
	}
	return false
}

var (
	slideName = regexp.MustCompile(`^ppt/slides/slide\d+\.xml$`)
	numberRe  = regexp.MustCompile(`\d+`)
)

// slideNumber is the number in a slide's part name.
func slideNumber(name string) int {
	nums := numberRe.FindAllString(name, -1)
	n, _ := strconv.Atoi(nums[len(nums)-1])
	return n
}

// aText is the words of a DrawingML element.
func aText(l *limits, el *xnode) string {
	var b strings.Builder
	for _, t := range iterTag(l, el, nsA, "t") {
		b.WriteString(t.text)
	}
	l.wrote(b.Len())
	return squash(b.String())
}

// slideLines lays out one slide: its title as a "##" heading, then its paragraphs and tables.
func slideLines(l *limits, s *xnode, i int) []string {
	head, rest := slideShapes(l, s)
	rest = append(rest, slideTables(l, s)...)
	if head == "" && len(rest) == 0 {
		return nil
	}
	return append([]string{"", "## " + cmp.Or(head, "Slide "+strconv.Itoa(i))}, rest...)
}

// placeholder returns the placeholder of a shape, or nil.
func placeholder(sp *xnode) *xnode {
	if nv := sp.find(nsP, "nvSpPr"); nv != nil {
		if pr := nv.find(nsP, "nvPr"); pr != nil {
			return pr.find(nsP, "ph")
		}
	}
	return nil
}

// slideShapes reads a slide's title and the paragraphs of its other shapes.
func slideShapes(l *limits, s *xnode) (string, []string) {
	head := ""
	var rest []string
	for _, sp := range iterTag(l, s, nsP, "sp") {
		ph := placeholder(sp)
		var paras []string
		for _, p := range iterTag(l, sp, nsA, "p") {
			if t := aText(l, p); t != "" {
				paras = append(paras, t)
			}
		}
		typ := ""
		if ph != nil {
			typ = ph.attr("", "type")
		}
		if ph != nil && (typ == "title" || typ == "ctrTitle") && len(paras) > 0 && head == "" {
			head = strings.Join(paras, " ")
		} else {
			rest = append(rest, paras...)
		}
	}
	return head, rest
}

// slideTables reads a slide's tables as Markdown rows.
func slideTables(l *limits, s *xnode) []string {
	var rest []string
	for _, tbl := range iterTag(l, s, nsA, "tbl") {
		var rows [][]string
		for _, tr := range tbl.findAll(nsA, "tr") {
			var row []string
			for _, c := range tr.findAll(nsA, "tc") {
				row = append(row, strings.ReplaceAll(aText(l, c), "|", "/"))
			}
			rows = append(rows, row)
		}
		if rows = nonEmptyRows(rows); len(rows) > 0 {
			rest = append(append(append(rest, ""), mdTable(rows)...), "")
		}
	}
	return rest
}

// readPPTX reads a PowerPoint file.
func readPPTX(l *limits, data []byte, ref, title string) (RawDoc, error) {
	o, err := office(l, data, "PowerPoint file")
	if err != nil {
		return RawDoc{}, err
	}
	var names []string
	for _, n := range o.names {
		if slideName.MatchString(n) {
			names = append(names, n)
		}
	}
	if len(names) > maxSlides {
		return RawDoc{}, unreadable(tooParts)
	}
	sort.SliceStable(names, func(i, j int) bool { return slideNumber(names[i]) < slideNumber(names[j]) })
	var lines []string
	for i, n := range names {
		s, err := o.part(n)
		if err != nil {
			return RawDoc{}, err
		}
		if s != nil {
			lines = append(lines, slideLines(l, s, i+1)...)
		}
	}
	date, err := coreDate(o)
	if err != nil {
		return RawDoc{}, err
	}
	if !anyText(lines) {
		return RawDoc{}, unreadable("These slides have no text in them.")
	}
	meta := map[string]any{"slides": len(names)}
	if date != "" {
		meta["date"] = date
	}
	return pageFromLines(l, lines, ref, title, meta), nil
}

// Pages out of Markdown-shaped lines: Markdown and plain text, and what the Office and PDF readers emit. "#"
// headings open sections, runs of "|" lines are tables, fenced code is kept as written.

var (
	headRe = unicodeRE(`^(#{1,6})\s+(.*\S)\s*$`)
	ruleRe = unicodeRE(`^\|[\s|:-]+\|?$`)
)

// pageBuilder lays out a page: the body, its segments and the heading path that names the current section.
type pageBuilder struct {
	body     textBuf
	segs     []Segment
	path     []heading
	secStart [2]int
	title    string
}

// newPage starts a page inside the budgets of its file.
func newPage(l *limits, title string) pageBuilder {
	return pageBuilder{body: textBuf{l: l}, title: title}
}

// segment appends a segment under the current heading, whose words it repeats.
func (p *pageBuilder) segment(s Segment) {
	s.Heading = p.headingPath()
	p.body.l.made(segmentPart)
	p.body.l.wrote(len(s.Heading))
	p.segs = append(p.segs, s)
}

// heading is one level of the heading path.
type heading struct {
	level int
	text  string
}

// headingPath names the current section, "Top > Sub", or the title outside any heading.
func (p *pageBuilder) headingPath() string {
	parts := make([]string, len(p.path))
	for i, h := range p.path {
		parts[i] = h.text
	}
	return cmp.Or(strings.Join(parts, " > "), p.title)
}

// push opens a heading at a level, closing the deeper or equal ones.
func (p *pageBuilder) push(level int, text string) {
	for len(p.path) > 0 && p.path[len(p.path)-1].level >= level {
		p.path = p.path[:len(p.path)-1]
	}
	p.path = append(p.path, heading{level, text})
}

// closeSection ends the current section when it holds words.
func (p *pageBuilder) closeSection() {
	if strip(p.body.since(p.secStart)) != "" {
		p.segment(Segment{Start: p.secStart[0], End: p.body.Len(), Kind: "section", Meta: map[string]any{}})
	}
	p.secStart = p.body.mark()
}

// table appends a table segment.
func (p *pageBuilder) table(start int, header []string, nRows int) {
	h := make([]any, len(header))
	for i, c := range header {
		h[i] = c
	}
	p.segment(Segment{Start: start, End: p.body.Len(), Kind: "table",
		Meta: map[string]any{"header": h, "n_rows": nRows}})
}

// cells splits a "| a | b |" line into squashed cells.
func cells(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i, c := range parts {
		parts[i] = squash(c)
	}
	return parts
}

// pageLines is the state of pageFromLines between lines.
type pageLines struct {
	pageBuilder
	tableStart int
	header     []string
	nRows      int
	fenced     bool
}

// closeTable ends the open table, if any.
func (p *pageLines) closeTable() {
	if p.tableStart >= 0 {
		p.table(p.tableStart, p.header, max(0, p.nRows-1))
		p.tableStart = -1
	}
}

// line lays out one line.
func (p *pageLines) line(raw string) {
	line := rstrip(raw)
	if strings.HasPrefix(lstrip(line), "```") {
		p.fenced = !p.fenced
		return
	}
	if strip(line) == "" {
		p.closeTable()
		return
	}
	if !p.fenced {
		if m := headRe.FindStringSubmatch(line); m != nil {
			p.closeTable()
			p.closeSection()
			level := len(m[1])
			p.push(level, squash(strings.Trim(m[2], "# ")))
			p.body.add(strings.Repeat("#", level), " ", p.path[len(p.path)-1].text, "\n")
			return
		}
		if strings.HasPrefix(lstrip(line), "|") {
			line = strip(line)
			if p.tableStart < 0 {
				p.tableStart, p.nRows, p.header = p.body.Len(), 0, cells(line)
			}
			if !ruleRe.MatchString(line) {
				p.nRows++
			}
			p.body.add(line, "\n")
			return
		}
	}
	p.closeTable()
	if !p.fenced {
		line = squash(line)
	}
	p.body.add(line, "\n")
}

// pageFromLines builds a page out of Markdown-shaped lines. Blank lines are dropped, so every offset points at
// words. With no title, the first top heading names the page, else the reference.
func pageFromLines(l *limits, lines []string, ref, title string, meta map[string]any) RawDoc {
	p := &pageLines{pageBuilder: newPage(l, title), tableStart: -1}
	for _, raw := range lines {
		l.tick(1 + len(raw)/64)
		p.line(raw)
	}
	p.closeTable()
	p.closeSection()
	if title == "" {
		for _, s := range p.segs {
			if h, _, _ := strings.Cut(s.Heading, " > "); s.Kind == "section" && h != "" {
				title = h
				break
			}
		}
		title = cmp.Or(title, ref)
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return RawDoc{SourceType: "page", SourceRef: ref, Title: title, Body: p.body.String(), Segments: p.segs,
		Meta: meta}
}

// textDoc reads plain text: a transcript when it looks like one, else a page.
func textDoc(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * (strings.Count(text, "\n") + strings.Count(text, "\r")))
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	if looksLikeTranscript(lines) {
		return transcriptFromLines(l, lines, ref, title, meta)
	}
	return pageFromLines(l, lines, ref, title, meta)
}

// PDF files into pages: running heads and page numbers are dropped, printed lines are joined back into
// paragraphs, larger type becomes headings, and tables found in the layout rendering become Markdown rows. A
// scanned PDF has no text to read and is refused with a reason. There is no OCR here.

var (
	bulletRe   = unicodeRE(`^(?:[•●▪◦‣·*\-–]|\(?\d{1,3}[.)]|\(?[a-zA-Z][.)])\s+`)
	digitsRe   = unicodeRE(`\d+`)
	cellRe     = unicodeRE(`\S+(?: \S+)*`)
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
		(textutil.HasAnySuffix(prev, sentenceEn...) && last < 0.75*width) ||
		(last < 0.55*width && !textutil.HasAnySuffix(prev, ",", "-"))
}

// unwrap joins the printed lines of each paragraph back together, so that a sentence is not cut where the page
// happened to wrap it.
func unwrap(l *limits, lines []string) []string {
	var full []int
	for _, ln := range lines {
		if n := utf8.RuneCountInString(ln); n > 20 {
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
		last = float64(utf8.RuneCountInString(ln))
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
		out = append(out, cell{start: utf8.RuneCountInString(line[:loc[0]]), text: line[loc[0]:loc[1]]})
	}
	return out
}

// nearest is the index of the column start nearest to a position, the first on a tie.
func nearest(starts []int, pos int) int {
	best := 0
	for k, s := range starts {
		if basic.Abs(s-pos) < basic.Abs(starts[best]-pos) {
			best = k
		}
	}
	return best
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
			ok = ok && !seen[cols[n]] && basic.Abs(starts[cols[n]]-c.start) <= 3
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
	return !slices.Contains(row, "")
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
	maps.Copy(left, want)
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
	if lv, ok := levels[ln.size]; ok && utf8.RuneCountInString(ln.text) <= 150 {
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
	for line := range strings.SplitSeq(text, "\n") {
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
		pos += utf8.RuneCountInString(line) + 1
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
	out.made = cmp.Or(info.Key("ModDate").Text(), info.Key("CreationDate").Text())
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
			n += utf8.RuneCountInString(ln.text)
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
	if looksLikeTranscript(flat) {
		return transcriptFromLines(l, flat, ref, cmp.Or(title, docTitle), meta), nil
	}
	out, marks := pdfBody(l, pages, doc.tables)
	for _, ln := range out {
		if strings.HasPrefix(ln, "#") {
			return pageFromLines(l, out, ref, cmp.Or(title, docTitle), meta), nil
		}
	}
	return pagedDoc(l, out, marks, ref, cmp.Or(title, docTitle, ref), meta), nil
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
			sizes[ln.size] += utf8.RuneCountInString(ln.text)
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

// Looking at the streams of a PDF before the PDF library reads them. The library keeps every operand it meets until an
// operator takes them, and it reads whole object streams into memory, so a compressed stream of a few kilobytes that
// holds nothing but numbers can fill the memory of the process. These checks read a stream without keeping it.

const (
	// maxStream is the most one content stream may unpack to.
	maxStream = 64 << 20
	// maxCMap is the most a map from codes to text may unpack to. A full one of 65,536 codes takes about 1 MB.
	maxCMap = 4 << 20
	// maxOperands is how many operands may stand in a row without an operator that uses them.
	maxOperands = 1 << 20
	// maxToken is the longest single string, name or number.
	maxToken = 256 << 20
	// maxNested is how many compressions may lie inside each other.
	maxNested = 4
)

// The places operandScan can be in.
const (
	inWords = iota
	inString
	inHex
	inName
	inComment
)

// operandScan counts the operands of a stream that no operator has used yet.
type operandScan struct {
	place int
	depth int
	skip  bool
	count int
	token int
	word  []byte
	names bool
}

// held are the words that leave something on the stack of operands instead of using what is there.
var held = map[string]bool{"null": true, "true": true, "false": true, "dict": true, "currentdict": true,
	"begin": true, "end": true, "def": true, "pop": true}

// next looks at one byte.
func (o *operandScan) next(c byte) {
	if o.token++; o.token > maxToken {
		refuse(tooMuch)
	}
	switch o.place {
	case inString:
		o.inString(c)
	case inHex:
		if c == '>' || c == '<' && o.token == 1 {
			o.enter(inWords)
		}
	case inComment:
		if c == '\n' || c == '\r' {
			o.enter(inWords)
		}
	case inName:
		if endsWord(c) {
			o.enter(inWords)
			o.inWords(c)
		}
	default:
		o.inWords(c)
	}
}

// enter goes to another place, where a new token starts.
func (o *operandScan) enter(place int) {
	o.place, o.token = place, 0
}

// inString looks at a byte of a string in brackets.
func (o *operandScan) inString(c byte) {
	switch {
	case o.skip:
		o.skip = false
	case c == '\\':
		o.skip = true
	case c == '(':
		o.depth++
	case c == ')':
		if o.depth--; o.depth == 0 {
			o.enter(inWords)
		}
	}
}

// inWords looks at a byte outside strings, names and comments.
func (o *operandScan) inWords(c byte) {
	if !endsWord(c) {
		if len(o.word) < 16 {
			o.word = append(o.word, c)
		}
		return
	}
	o.endWord()
	switch c {
	case '(':
		o.depth = 1
		o.enter(inString)
	case '<':
		o.enter(inHex)
	case '/':
		o.enter(inName)
	case '%':
		o.enter(inComment)
		return
	case '[':
	default:
		return
	}
	o.add()
}

// endWord ends a number or a keyword. An operator uses every operand before it, unless the stream gives names a meaning
// of their own, because then any word may stand for an operand.
func (o *operandScan) endWord() {
	o.token = 0
	if len(o.word) == 0 {
		return
	}
	w := string(o.word)
	o.word = o.word[:0]
	o.names = o.names || w == "def"
	if o.names || held[w] || bytes.IndexByte([]byte("+-.0123456789"), w[0]) >= 0 {
		o.add()
		return
	}
	o.count = 0
}

// add counts one operand.
func (o *operandScan) add() {
	if o.count++; o.count > maxOperands {
		refuse(tooMuch)
	}
}

// endsWord tells whether a byte is white space or a delimiter of PDF.
func endsWord(c byte) bool {
	return bytes.IndexByte([]byte("\x00\t\n\f\r ()<>[]{}/%"), c) >= 0
}

// scanStream reads a stream to its end and refuses the file when it is larger than most, or holds more operands in a
// row than any page needs. A stream that breaks off is left for the library to judge.
func scanStream(l *limits, r io.Reader, most int64) {
	var o operandScan
	buf := make([]byte, 32<<10)
	for size := int64(0); ; {
		n, err := r.Read(buf)
		for _, c := range buf[:n] {
			o.next(c)
		}
		if size += int64(n); size > most {
			refuse(tooMuch)
		}
		l.tick(1 + n/64)
		if err != nil {
			return
		}
	}
}

// guardStream checks a stream, or each of an array of streams, before it is interpreted.
func guardStream(l *limits, v pdf.Value, most int64) {
	if v.Kind() != pdf.Array {
		scanStream(l, v.Reader(), most)
		return
	}
	for i := 0; i < v.Len(); i++ {
		scanStream(l, v.Index(i).Reader(), most)
	}
}

// guardObjects checks the compressed streams of a file that begin like a list of objects, which the library reads
// before anyone can ask it not to. Pictures are passed over, and fonts begin otherwise.
func guardObjects(l *limits, data []byte) {
	key := []byte("stream")
	for at := 0; ; {
		i := bytes.Index(data[at:], key)
		if i < 0 {
			return
		}
		before := data[max(0, at+i-maxHeader) : at+i]
		at += i + len(key)
		body := data[at:]
		if len(body) > 0 && body[0] == '\r' {
			body = body[1:]
		}
		if len(body) > 0 && body[0] == '\n' {
			body = body[1:]
		}
		l.tick(8)
		if packed(body) && !picture(before) {
			l.tick(tickEvery / 8)
			guardPacked(l, bytes.NewReader(body), 1)
		}
	}
}

// maxHeader is how far before a stream the start of its object is looked for.
const maxHeader = 16 << 10

// objStart is the start of an object on a line of its own, up to where its dictionary opens.
var objStart = regexp.MustCompile(`[\r\n][ \t]*\d+\s+\d+\s+$`)

// picture tells whether a stream is a picture, from what stands before it in the file. The library never reads one as a
// list of objects, whatever its bytes are. The claim is believed only when the dictionary can be read in one way: one
// dictionary that begins on a line after its object's number and ends right before the stream. Anything else might be
// the inside of a string or a comment of another dictionary, made to hide a list of objects.
func picture(before []byte) bool {
	i := bytes.LastIndex(before, []byte("obj"))
	if i < 0 || !objStart.Match(before[max(0, i-64):i]) {
		return false
	}
	names, ok := namesOf(bytes.TrimSpace(before[i+len("obj"):]))
	return ok && bytes.Contains(names, []byte("/Subtype/Image/")) && !bytes.Contains(names, []byte("/ObjStm/"))
}

// namesOf lists the names in one dictionary, each after a slash and with one more slash at the end. It gives up on a
// dictionary with a comment, an escape outside a string, or brackets that do not match.
func namesOf(dict []byte) ([]byte, bool) {
	if !bytes.HasPrefix(dict, []byte("<<")) {
		return nil, false
	}
	var names []byte
	depth := 0
	for i := 0; i < len(dict); i++ {
		switch c := dict[i]; c {
		case '(':
			n := stringEnd(dict[i:])
			if n < 0 {
				return nil, false
			}
			i += n
		case ')', '%', '#', '\\':
			return nil, false
		case '<', '>':
			if i+1 < len(dict) && dict[i+1] == c {
				depth += map[byte]int{'<': 1, '>': -1}[c]
				i++
			}
			if depth == 0 {
				return append(names, '/'), i == len(dict)-1
			}
		case '/':
			n := bytes.IndexFunc(dict[i+1:], func(r rune) bool { return r < 0x80 && endsWord(byte(r)) })
			if n < 0 || bytes.IndexByte(dict[i:i+1+n], '#') >= 0 {
				return nil, false
			}
			names = append(names, dict[i:i+1+n]...)
			i += n
		}
	}
	return nil, false
}

// stringEnd is where the string that begins a text ends, -1 when it does not.
func stringEnd(b []byte) int {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// guardPacked unpacks one compressed stream as far as it takes to see what it is, and checks it when it is objects.
func guardPacked(l *limits, r io.Reader, depth int) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(z, head)
	head = head[:n]
	rest := io.MultiReader(bytes.NewReader(head), z)
	first := bytes.TrimLeft(head, "\x00\t\n\f\r ")
	switch {
	case packed(head) && depth >= maxNested:
		refuse(tooOdd)
	case packed(head):
		guardPacked(l, rest, depth+1)
	case n > 0 && (len(first) == 0 || bytes.IndexByte([]byte("+-.%0123456789"), first[0]) >= 0):
		scanStream(l, rest, 1<<40)
	}
}

// packed tells whether bytes begin like a zlib stream.
func packed(b []byte) bool {
	return len(b) > 1 && b[0]&0x0f == 8 && b[0]>>4 <= 7 && (int(b[0])<<8|int(b[1]))%31 == 0
}

// Reading the text of PDF pages. github.com/ledongthuc/pdf (BSD) parses the file, its fonts and their encodings, the
// content streams are interpreted here: a new line when the text moves down by more than most of a line, a space when
// it jumps right by more than a space, and every printed line with where it sits on the page and how large its type is.
// A second, layout rendering places each run of text in a fixed-width column by its x position, which is what finds the
// columns of tables.

// pdfLine is one printed line: its text, its height on the page and the size of its type.
type pdfLine struct {
	text string
	y    float64
	size float64
}

// pdfRun is one shown string in device space, for the layout rendering.
type pdfRun struct {
	text     string
	x, y, w  float64
	fontSize float64
}

// mat is a PDF matrix [a b c d e f].
type mat [6]float64

var identity = mat{1, 0, 0, 1, 0, 0}

// mul is m × n.
func (m mat) mul(n mat) mat {
	return mat{m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3], m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5]}
}

// fontInfo is what the reader needs of a font: how to decode it and how wide its glyphs are.
type fontInfo struct {
	enc     pdf.TextEncoding
	cmap    *toUnicode
	twoByte bool
	width   func(code int) float64
	space   float64
	l       *limits
	byByte  bool
	known   map[string]string
}

// maxKnown is how many decoded codes a font remembers.
const maxKnown = 1 << 16

// char decodes one code by the encoding of the font and remembers it: an encoding may list every difference it has for
// every character.
func (f *fontInfo) char(code string) string {
	s, ok := f.known[code]
	if ok {
		return s
	}
	f.l.tick(64)
	if f.enc != nil {
		s = f.enc.Decode(code)
	}
	if f.known == nil || len(f.known) >= maxKnown {
		f.known = map[string]string{}
	}
	f.known[code] = s
	return s
}

// helvetica holds the widths of Helvetica for codes 32 to 126, for standard fonts that state none.
var helvetica = [95]float64{278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278, 556,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556, 1015, 667, 667, 722, 722, 667, 611,
	778, 722, 278, 500, 667, 556, 833, 722, 778, 667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278,
	278, 469, 556, 333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556, 556, 556, 333,
	500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584}

// standardWidth is the width of a glyph of a standard font that states no widths.
func standardWidth(base string, code int) float64 {
	switch {
	case strings.Contains(base, "Courier"):
		return 600
	case strings.Contains(base, "Helvetica") || strings.Contains(base, "Arial"):
		if code >= 32 && code <= 126 {
			return helvetica[code-32]
		}
		return 556
	}
	return 500
}

// loadFont reads a font dictionary.
func loadFont(l *limits, v pdf.Value) *fontInfo {
	l.tick(tickEvery / 8)
	tu := v.Key("ToUnicode")
	if tu.Kind() == pdf.Stream {
		guardStream(l, tu, maxCMap)
	}
	f := pdf.Font{V: v}
	fi := &fontInfo{enc: f.Encoder(), l: l, byByte: v.Key("Encoding").Kind() == pdf.Dict}
	if tu.Kind() == pdf.Stream {
		fi.cmap = readToUnicode(l, tu, v)
	}
	if v.Key("Subtype").Name() == "Type0" {
		fi.twoByte = true
		fi.width = cidWidths(v.Key("DescendantFonts").Index(0))
	} else {
		base, widths, first := f.BaseFont(), v.Key("Widths"), f.FirstChar()
		scale := 1.0
		if fm := v.Key("FontMatrix"); v.Key("Subtype").Name() == "Type3" && fm.Len() == 6 {
			scale = fm.Index(0).Float64() * 1000
		}
		fi.width = func(code int) float64 {
			if widths.Kind() == pdf.Array {
				if code >= first && code-first < widths.Len() {
					if w := widths.Index(code-first).Float64() * scale; w > 0 {
						return w
					}
				}
				return 500
			}
			return standardWidth(base, code)
		}
	}
	fi.space = fi.width(32)
	if c, ok := fi.cmap.codeOf(" "); ok {
		fi.space = fi.width(c)
	}
	if fi.space <= 0 {
		fi.space = 250
	}
	return fi
}

// maxWidths is how many widths of a CID font are read. A font has at most 65,536 glyphs.
const maxWidths = 1 << 16

// cidWidths reads the W array of a CID font: c [w1 w2 ...] and c1 c2 w entries, DW for the rest and for what comes
// after maxWidths of them.
func cidWidths(d pdf.Value) func(int) float64 {
	dw := 1000.0
	if x := d.Key("DW"); x.Kind() == pdf.Integer || x.Kind() == pdf.Real {
		dw = x.Float64()
	}
	ws := map[int]float64{}
	w, left := d.Key("W"), maxWidths
	for i := 0; i+1 < w.Len() && left > 0; {
		c := int(w.Index(i).Int64())
		if next := w.Index(i + 1); next.Kind() == pdf.Array {
			for k := 0; k < next.Len() && left > 0; k, left = k+1, left-1 {
				ws[c+k] = next.Index(k).Float64()
			}
			left--
			i += 2
			continue
		}
		if i+2 >= w.Len() {
			break
		}
		hi, v := int(w.Index(i+1).Int64()), w.Index(i+2).Float64()
		for k := c; k <= hi && left > 0; k, left = k+1, left-1 {
			ws[k] = v
		}
		left--
		i += 3
	}
	return func(code int) float64 {
		if v, ok := ws[code]; ok {
			return v
		}
		return dw
	}
}

const (
	// maxGap is the most blank lines one gap of the layout becomes, maxIndent the most columns one run is moved right.
	maxGap, maxIndent = 100, 2000
	// maxLayout is the largest layout of one page. A larger one is no page with tables on it.
	maxLayout = 2 << 20
)

// within is a distance as a whole number from 0 to most.
func within(f float64, most int) int {
	switch {
	case f >= float64(most):
		return most
	case f > 0:
		return int(f)
	}
	return 0
}

// layoutOf renders runs in fixed-width columns, top to bottom, with blank lines for large vertical gaps.
func layoutOf(runs []pdfRun) string {
	if len(runs) == 0 {
		return ""
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].y > runs[j].y })
	minX, totalW, totalN := math.Inf(1), 0.0, 0
	for _, r := range runs {
		minX = math.Min(minX, r.x)
		if r.w > 0 {
			totalW += r.w
			totalN += utf8.RuneCountInString(r.text)
		}
	}
	cw := 5.0
	if totalN > 0 && totalW > 0 {
		cw = totalW / float64(totalN)
	}
	var rows [][]pdfRun
	for _, r := range runs {
		k := len(rows) - 1
		if k >= 0 && math.Abs(rows[k][0].y-r.y) <= 0.3*math.Min(rows[k][0].fontSize, r.fontSize) {
			rows[k] = append(rows[k], r)
			continue
		}
		rows = append(rows, []pdfRun{r})
	}
	var b bytes.Buffer
	for i, row := range rows {
		if i > 0 {
			fs := math.Max(row[0].fontSize, 1)
			for k := within((rows[i-1][0].y-row[0].y)/(1.2*fs), maxGap); k > 1; k-- {
				b.WriteString("\n")
			}
			b.WriteString("\n")
		}
		b.WriteString(layoutRow(row, minX, cw))
		if b.Len() > maxLayout {
			return ""
		}
	}
	return b.String()
}

// layoutRow renders one row: each run at the column its x position names, set apart from the run before it by
// at least two spaces when the gap between them is wide.
func layoutRow(row []pdfRun, minX, cw float64) string {
	sort.SliceStable(row, func(i, j int) bool { return row[i].x < row[j].x })
	var line []rune
	end := 0.0
	for _, r := range row {
		col := within(math.Round((r.x-minX)/cw), maxIndent)
		want := col
		if len(line) > 0 {
			gap := r.x - end
			switch {
			case gap <= 0.15*r.fontSize:
				want = 0
			case gap > 1.5*cw:
				want = max(col, len(line)+2)
			default:
				want = max(col, len(line)+1)
			}
		}
		for len(line) < want {
			line = append(line, ' ')
		}
		line = append(line, []rune(r.text)...)
		end = r.x + r.w
	}
	return strings.TrimRight(string(line), " ")
}

// The content-stream interpreter. Its plain text follows the steps of pypdf's extract_text, which the layout rules were
// tuned on: after every positioning operator and every shown string the text matrix is compared with where it was at
// the last check, a vertical move of more than 0.8 of the type size ends the line, a horizontal move past the shown
// text plus a space adds a space. pypdf does not advance the text matrix as glyphs are shown, and neither does this
// check. The layout runs follow the true text matrix.

// gstate is the graphics and text state the reader follows.
type gstate struct {
	ctm                mat
	font               *fontInfo
	fs, tc, tw, th, tl float64
	resources          pdf.Value
	fonts              map[string]*fontInfo
	formDepth          int
}

// pageReader reads the text of one page.
type pageReader struct {
	g       gstate
	tm, tlm mat
	ptm     mat
	stack   []gstate
	text    strings.Builder
	outLast byte
	tmPrev  mat
	cmPrev  mat
	strW    float64
	strH    float64
	memoTm  mat
	memoCm  mat
	out     strings.Builder
	sink    *lineSink
	runs    *[]pdfRun
	extra   mat
}

const (
	// maxForms is how many forms one page may draw. A form can draw itself, and more than once.
	maxForms = 10000
	// maxSaved is how many graphics states may be saved at once.
	maxSaved = 10000
)

// lineSink collects printed lines from the visitor, shared by a page and the forms it draws, with what the page may
// still cost.
type lineSink struct {
	l       *limits
	forms   int
	cur     strings.Builder
	posSet  bool
	curY    float64
	curSize float64
	lines   []pdfLine
}

// lastChar is the last character of everything output so far plus the pending text, 0 when there is none.
func (p *pageReader) lastChar() byte {
	if t := p.text.String(); t != "" {
		return t[len(t)-1]
	}
	return p.outLast
}

// visit receives flushed text and cuts it into printed lines.
func (p *pageReader) visit(text string) {
	k := p.sink
	for i, part := range strings.Split(text, "\n") {
		if i > 0 {
			k.flushLine()
		}
		if strip(part) != "" && !k.posSet {
			k.posSet = true
			k.curY = p.memoTm[5]*p.memoCm[3] + p.memoCm[5]
			scale := math.Abs(p.memoTm[3])
			if scale == 0 {
				scale = math.Abs(p.memoTm[0])
			}
			if scale == 0 {
				scale = 1
			}
			k.curSize = math.Round(p.g.fs*scale*10) / 10
		}
		k.cur.WriteString(part)
	}
}

// flushLine ends the current printed line.
func (k *lineSink) flushLine() {
	if t := squash(k.cur.String()); t != "" {
		k.l.made(nodePart)
		k.lines = append(k.lines, pdfLine{text: t, y: k.curY, size: k.curSize})
	}
	k.cur.Reset()
	k.posSet = false
}

// output moves text to the output and the visitor.
func (p *pageReader) output(text string) {
	if text != "" {
		p.outLast = text[len(text)-1]
	}
	p.sink.l.wrote(len(text))
	p.out.WriteString(text)
	p.visit(text)
}

// flushText outputs the pending text and remembers where the next text starts.
func (p *pageReader) flushText() {
	p.output(p.text.String())
	p.text.Reset()
	p.memoTm, p.memoCm = p.ptm, p.g.ctm
}

// scales returns the horizontal and vertical scale of a matrix.
func scales(m mat) (float64, float64) {
	return math.Hypot(m[0], m[1]), math.Hypot(m[2], m[3])
}

// check compares the text position with the last check: a new line, a space, or nothing.
func (p *pageReader) check(strW float64) {
	prev, m := p.tmPrev.mul(p.cmPrev), p.ptm.mul(p.g.ctm)
	dx, dy := m[4]-prev[4], m[5]-prev[5]
	spx, spy := scales(prev)
	_, sy := scales(m)
	last := p.lastChar()
	space := 250.0
	if p.g.font != nil {
		space = p.g.font.space
	}
	switch {
	case last == 0:
	case math.Abs(dy) > 0.8*math.Min(p.strH*spy, p.g.fs*sy):
		if last != '\n' {
			p.output(p.text.String() + "\n")
			p.text.Reset()
		}
	case dx >= (p.g.fs*space/1000+strW)*spx && last != ' ':
		p.text.WriteString(" ")
	}
	p.tmPrev, p.cmPrev = p.ptm, p.g.ctm
	if p.text.Len() == 0 {
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
	}
}

// moved finishes a positioning operator: the shown widths are handed to the check and start again.
func (p *pageReader) moved() {
	w := p.strW
	p.strW = 0
	p.check(w)
}

// font returns the font of a resource name.
func (p *pageReader) font(name string) *fontInfo {
	if f, ok := p.g.fonts[name]; ok {
		return f
	}
	v := p.g.resources.Key("Font").Key(name)
	var f *fontInfo
	if v.Kind() == pdf.Dict {
		f = loadFont(p.sink.l, v)
	}
	p.g.fonts[name] = f
	return f
}

// decode splits a shown string into character codes and its text.
func (f *fontInfo) decode(raw string) (string, []int) {
	per := 1
	if f.twoByte {
		per = 2
	}
	if f.cmap != nil {
		return f.cmap.decode(raw, per, f.char)
	}
	var codes []int
	for i := 0; i+per <= len(raw); i += per {
		c := int(raw[i])
		if per == 2 {
			c = c<<8 | int(raw[i+1])
		}
		codes = append(codes, c)
	}
	if per == 2 && !f.byByte {
		return f.enc.Decode(raw), codes
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if d := f.char(raw[i : i+1]); d != "\ufffd" || per == 2 {
			b.WriteString(d)
		} else {
			b.WriteRune(rune(raw[i]))
		}
	}
	return b.String(), codes
}

// show handles one shown string.
func (p *pageReader) show(raw string) {
	f := p.g.font
	if f == nil {
		return
	}
	text, codes := f.decode(raw)
	glyphs, adv := 0.0, 0.0
	for _, c := range codes {
		w := f.width(c)
		glyphs += w / 1000 * p.g.fs
		a := w/1000*p.g.fs + p.g.tc
		if !f.twoByte && c == 32 {
			a += p.g.tw
		}
		adv += a * p.g.th
	}
	m := p.tm.mul(p.g.ctm).mul(p.extra)
	if strip(text) != "" {
		sx, sy := scales(m)
		p.sink.l.made(nodePart)
		*p.runs = append(*p.runs, pdfRun{text: text, x: m[4], y: m[5], w: adv * sx, fontSize: p.g.fs * sy})
	}
	p.tm = mat{1, 0, 0, 1, adv, 0}.mul(p.tm)
	p.text.WriteString(text)
	p.strW += glyphs
	p.strH = p.g.fs
	p.check(0)
}

// nums reads the operands of an operator as numbers.
func nums(args []pdf.Value) []float64 {
	out := make([]float64, len(args))
	for i, a := range args {
		out[i] = a.Float64()
	}
	return out
}

// translate moves both text matrices.
func (p *pageReader) translate(tx, ty float64) {
	p.tlm = mat{1, 0, 0, 1, tx, ty}.mul(p.tlm)
	p.tm = p.tlm
	p.ptm = mat{1, 0, 0, 1, tx, ty}.mul(p.ptm)
}

// textOp handles the text-showing and text-positioning operators, it reports whether it knew the operator.
func (p *pageReader) textOp(op string, args []pdf.Value) bool {
	return p.moveOp(op, nums(args)) || p.showOp(op, args)
}

// moveOp handles the text-object and text-positioning operators.
func (p *pageReader) moveOp(op string, n []float64) bool {
	switch {
	case op == "BT":
		p.tm, p.tlm, p.ptm = identity, identity, identity
		p.flushText()
	case op == "ET":
		p.flushText()
	case (op == "Td" || op == "TD") && len(n) == 2:
		if op == "TD" {
			p.g.tl = -n[1]
		}
		p.translate(n[0], n[1])
		p.moved()
	case op == "Tm" && len(n) == 6:
		p.tm, p.tlm, p.ptm = mat(n), mat(n), mat(n)
		p.moved()
	case op == "T*":
		p.nextLine()
	default:
		return false
	}
	return true
}

// showOp handles the text-showing operators.
func (p *pageReader) showOp(op string, args []pdf.Value) bool {
	switch {
	case op == "Tj" && len(args) == 1:
		p.show(args[0].RawString())
	case op == "'" && len(args) == 1:
		p.nextLine()
		p.show(args[0].RawString())
	case op == "\"" && len(args) == 3:
		p.g.tw, p.g.tc = args[0].Float64(), args[1].Float64()
		p.nextLine()
		p.show(args[2].RawString())
	case op == "TJ" && len(args) == 1:
		p.showArray(args[0])
	default:
		return false
	}
	return true
}

// nextLine moves to the start of the next line.
func (p *pageReader) nextLine() {
	p.translate(0, -p.g.tl)
	p.moved()
}

// showArray handles TJ: strings, and numbers that move the text back (or forward far enough to be a space).
func (p *pageReader) showArray(a pdf.Value) {
	space := 250.0
	if p.g.font != nil {
		space = p.g.font.space
	}
	for i := 0; i < a.Len(); i++ {
		p.sink.l.tick(1)
		x := a.Index(i)
		if x.Kind() == pdf.String {
			p.show(x.RawString())
			continue
		}
		v := x.Float64()
		p.tm = mat{1, 0, 0, 1, -v / 1000 * p.g.fs * p.g.th, 0}.mul(p.tm)
		if t := p.text.String(); math.Abs(v) >= 0.95*space && t != "" && !strings.HasSuffix(t, " ") {
			p.text.WriteString(" ")
			p.strW += space / 1000 * p.g.fs
			p.strH = p.g.fs
			p.check(0)
		}
	}
}

// stateOp handles the state operators, it reports whether it knew the operator.
func (p *pageReader) stateOp(op string, args []pdf.Value) bool {
	n := nums(args)
	return p.graphicsOp(op, n) || p.textStateOp(op, args, n)
}

// graphicsOp handles saving, restoring and transforming the graphics state.
func (p *pageReader) graphicsOp(op string, n []float64) bool {
	switch {
	case op == "q":
		if len(p.stack) >= maxSaved {
			refuse(tooOdd)
		}
		p.stack = append(p.stack, p.g)
	case op == "Q":
		if k := len(p.stack); k > 0 {
			p.g, p.stack = p.stack[k-1], p.stack[:k-1]
		}
	case op == "cm" && len(n) == 6:
		p.output(p.text.String())
		p.text.Reset()
		p.g.ctm = mat(n).mul(p.g.ctm)
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
	default:
		return false
	}
	return true
}

// textStateOp handles the text state operators.
func (p *pageReader) textStateOp(op string, args []pdf.Value, n []float64) bool {
	switch {
	case op == "Tc" && len(n) == 1:
		p.g.tc = n[0]
	case op == "Tw" && len(n) == 1:
		p.g.tw = n[0]
	case op == "Tz" && len(n) == 1:
		p.g.th = n[0] / 100
	case op == "TL" && len(n) == 1:
		p.g.tl = n[0]
	case op == "Tf" && len(args) == 2:
		if p.text.Len() > 0 {
			p.output(p.text.String())
		}
		p.text.Reset()
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
		p.g.font, p.g.fs = p.font(args[0].Name()), n[1]
	default:
		return false
	}
	return true
}

// run interprets a content stream.
func (p *pageReader) run(strm pdf.Value) {
	guardStream(p.sink.l, strm, maxStream)
	pdf.Interpret(strm, func(stk *pdf.Stack, op string) {
		p.sink.l.tick(1 + stk.Len())
		args := make([]pdf.Value, stk.Len())
		for i := len(args) - 1; i >= 0; i-- {
			args[i] = stk.Pop()
		}
		if p.stateOp(op, args) || p.textOp(op, args) {
			return
		}
		if op == "Do" && len(args) == 1 {
			p.form(args[0].Name())
		}
	})
}

// form reads the text of a form XObject: on a line of its own, read by a fresh reader whose lines go to the same
// visitor, and then handed to the visitor once more as one piece of text.
func (p *pageReader) form(name string) {
	x := p.g.resources.Key("XObject").Key(name)
	if x.Key("Subtype").Name() != "Form" || p.g.formDepth >= 8 {
		return
	}
	if p.sink.forms++; p.sink.forms > maxForms {
		refuse(tooOdd)
	}
	p.output(p.text.String())
	if p.outLast != '\n' && p.outLast != 0 {
		p.output("\n")
	}
	extra := identity
	if m := x.Key("Matrix"); m.Len() == 6 {
		for i := range extra {
			extra[i] = m.Index(i).Float64()
		}
	}
	sub := newReader(p.g.resources, p.sink, p.runs, extra.mul(p.g.ctm).mul(p.extra))
	sub.g.formDepth = p.g.formDepth + 1
	if r := x.Key("Resources"); r.Kind() == pdf.Dict {
		sub.g.resources = r
	}
	attempt(func() { sub.run(x) })
	if sub.text.Len() > 0 {
		sub.output(sub.text.String())
	}
	p.output(sub.out.String())
	p.text.Reset()
	p.memoTm, p.memoCm = p.ptm, p.g.ctm
}

// attempt runs a reader and keeps what it read before a fault in the file. A budget that is spent ends it all.
func attempt(fn func()) {
	defer func() { passStop(recover()) }()
	fn()
}

// newReader starts a reader with fresh text state.
func newReader(res pdf.Value, sink *lineSink, runs *[]pdfRun, extra mat) *pageReader {
	return &pageReader{g: gstate{ctm: identity, th: 1, resources: res, fonts: map[string]*fontInfo{}},
		tm: identity, tlm: identity, ptm: identity, tmPrev: identity, cmPrev: identity, memoTm: identity,
		memoCm: identity, sink: sink, runs: runs, extra: extra}
}

// readPage returns the printed lines of a page and its layout rendering. A page whose content cannot be
// interpreted keeps what was read before the fault.
func readPage(l *limits, pg pdf.Page) (lines []pdfLine, layout string) {
	var runs []pdfRun
	p := newReader(pg.Resources(), &lineSink{l: l}, &runs, identity)
	attempt(func() {
		if c := pg.V.Key("Contents"); !c.IsNull() {
			p.run(c)
		}
	})
	if p.text.Len() > 0 {
		p.output(p.text.String())
	}
	p.sink.flushLine()
	return p.sink.lines, layoutOf(runs)
}

// Spreadsheets as pages. Each sheet becomes a section and its rows a Markdown table, which is what the readers of facts
// know: the first row names the columns and the first column names what a row is about. What people put around a table
// (a title, a counter, a note, two header rows) is told apart from it here. A wide table is cut into several that
// repeat the first column, so no row is ever cut in the middle, and a cell with a long text is written below as a text.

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
	// parseDated is a cell that starts with a date.
	parseDated = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}|\d{1,2}[./-]\d{1,2}[./-]\d{2,4})\b`)
	// year is a number that often names a column.
	year = regexp.MustCompile(`^(19|20)\d\d$`)
)

// kindOf says whether a cell is a date (d) or a number (n), else it is empty.
func kindOf(c string) string {
	switch {
	case parseDated.MatchString(c):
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

// Transcripts: JSON exports, WebVTT and SRT subtitles, and plain speaker-labelled text. Each turn becomes a
// "turn" segment over the words its speaker said.

var (
	cueRe     = unicodeRE(`(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})\s*-->\s*(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})`)
	voiceRe   = unicodeRE(`(?s)^<v\s+([^>]+)>(.*?)(?:</v>)?$`)
	speakerRe = unicodeRE(`(?s)^([A-Z][\w .'\-()]{0,48}?):\s+(.*)$`)
	blockRe   = unicodeRE(`\n\s*\n`)
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	stampRe   = unicodeRE(`^\s*[\[(]?\d{1,2}:\d{2}(?::\d{2})?(?:[.,]\d+)?[\])]?\s*[-–]?\s*`)
	nameRe    = unicodeRE(`^[A-Z][\w.'\-]*(?: (?:[A-Z(][\w.'\-()]*|de|van|von|der|la|bin|al)){0,3}$`)
)

// turn is one speaker's turn before it is laid out: speaker, text, role and start time as given.
type turn struct {
	Speaker any
	Text    any
	Role    any
	T       any
}

// turnList collects turns. What continues a turn is joined to it only when the next one starts, so a turn of many lines
// is copied once.
type turnList struct {
	l     *limits
	turns []turn
	rest  []string
}

// add starts a turn.
func (t *turnList) add(x turn) {
	t.join()
	t.l.made(itemPart)
	t.turns = append(t.turns, x)
}

// more continues the last turn.
func (t *turnList) more(words string) {
	t.l.tick(1)
	t.rest = append(t.rest, words)
}

// join gives the last turn what continued it.
func (t *turnList) join() {
	if len(t.rest) > 0 {
		last := &t.turns[len(t.turns)-1]
		last.Text = basic.Show(last.Text) + " " + strings.Join(t.rest, " ")
		t.rest = nil
	}
}

// all returns the turns.
func (t *turnList) all() []turn {
	t.join()
	return t.turns
}

// inLine returns the turns with the words of each on one line, for a source that breaks lines only to fit them.
func (t *turnList) inLine() []turn {
	out := t.all()
	for i := range out {
		out[i].Text = squash(basic.Show(out[i].Text))
	}
	return out
}

// buildTranscript lays turns out as "Speaker: words", one below the other, with a segment over the words of each. The
// words stay exactly as they are given, line breaks included.
func buildTranscript(l *limits, ref, title string, turns []turn, meta map[string]any) RawDoc {
	roles := map[string]any{}
	if ps, ok := meta["participants"].([]any); ok {
		for _, p := range ps {
			if d, ok := p.(map[string]any); ok {
				roles[basic.Show(d["name"])] = d["role"]
			}
		}
	}
	body := textBuf{l: l}
	segs := []Segment{}
	for _, t := range turns {
		text := ""
		if t.Text != nil {
			text = basic.Show(t.Text)
		}
		if strip(text) == "" {
			continue
		}
		speaker := strip(basic.Show(or(t.Speaker, "Unknown")))
		prefix := speaker + ": "
		start := body.Len() + utf8.RuneCountInString(prefix)
		body.add(prefix, text, "\n")
		l.made(segmentPart)
		segs = append(segs, Segment{Start: start, End: start + utf8.RuneCountInString(text), Kind: "turn",
			Speaker: speaker,
			Role:    parseOptStr(or(t.Role, roles[speaker])), TStart: parseOptStr(t.T), Meta: map[string]any{}})
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return RawDoc{SourceType: "transcript", SourceRef: ref, Title: title, Body: body.String(), Segments: segs,
		Meta: meta}
}

// TranscriptJSON reads a transcript export: {"id", "title", "turns": [{"speaker", "text", "role", "t"}], ...}.
// Everything but the turns and the title is kept as metadata.
func TranscriptJSON(d map[string]any, ref string) RawDoc {
	return transcriptJSON(nil, d, ref)
}

// transcriptJSON is TranscriptJSON inside the budgets of a file.
func transcriptJSON(l *limits, d map[string]any, ref string) RawDoc {
	meta := map[string]any{}
	for k, v := range d {
		if k != "turns" && k != "title" {
			meta[k] = v
		}
	}
	var turns []turn
	if ts, ok := d["turns"].([]any); ok {
		for _, x := range ts {
			if t, ok := x.(map[string]any); ok {
				turns = append(turns, turn{Speaker: t["speaker"], Text: textOf(t), Role: t["role"], T: t["t"]})
			}
		}
	}
	if ref == "" {
		ref = parseOptStr(d["id"])
	}
	title, ok := d["title"]
	if !ok {
		title = cmp.Or(ref, "transcript")
	}
	return buildTranscript(l, ref, parseOptStr(title), turns, meta)
}

// textOf is a turn's text, empty when the turn has none.
func textOf(t map[string]any) any {
	v, ok := t["text"]
	if !ok {
		return ""
	}
	if v == nil {
		return "None"
	}
	return v
}

// transcriptJSONText is TranscriptJSONText inside the budgets of a file.
func transcriptJSONText(l *limits, data, ref string) (RawDoc, error) {
	l.made(itemPart * jsonValues(data))
	var d map[string]any
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return RawDoc{}, err
	}
	return transcriptJSON(l, d, ref), nil
}

// jsonValues counts the places in a JSON text where a value of a list or an object can start.
func jsonValues(data string) int {
	n, quoted := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ',' || c == '[' || c == '{'):
			n++
		}
	}
	return n
}

// VTTSRT reads WebVTT and SRT, which share the cue shape. Speakers come from <v Name> tags or a "Name:" prefix,
// and a cue with no new speaker continues the turn before it.
func VTTSRT(text, ref, title string, meta map[string]any) RawDoc {
	return vttsrt(nil, text, ref, title, meta)
}

// vttsrt is VTTSRT inside the budgets of a file.
func vttsrt(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * strings.Count(text, "\n"))
	t := &turnList{l: l}
	for _, block := range blockRe.Split(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		l.tick(1 + len(block)/64)
		t0, payload, ok := cue(block)
		if !ok {
			continue
		}
		speaker, said := "", tagRe.ReplaceAllString(payload, "")
		m := voiceRe.FindStringSubmatch(payload)
		if m == nil {
			m = speakerRe.FindStringSubmatch(payload)
		}
		if m != nil {
			speaker, said = strip(m[1]), strip(m[2])
		}
		if n := len(t.turns); n > 0 && (m == nil || speaker == t.turns[n-1].Speaker) {
			t.more(said)
			continue
		}
		if m == nil {
			speaker = "Unknown"
		}
		t.add(turn{Speaker: speaker, T: t0, Text: said})
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}

// cue reads the start time and the words of one subtitle, ok is false for a block that is none.
func cue(block string) (start, words string, ok bool) {
	var lines []string
	for ln := range strings.SplitSeq(strip(block), "\n") {
		if strip(ln) != "" {
			lines = append(lines, ln)
		}
	}
	for i, ln := range lines {
		if m := cueRe.FindStringSubmatch(ln); m != nil {
			return m[1], strip(strings.Join(lines[i+1:], " ")), true
		}
	}
	return "", "", false
}

// TranscriptText reads "Name: words" lines, a line with no speaker continues the turn before it.
func TranscriptText(text, ref, title string, meta map[string]any) RawDoc {
	return transcriptText(nil, text, ref, title, meta)
}

// transcriptText is TranscriptText inside the budgets of a file.
func transcriptText(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * (strings.Count(text, "\n") + strings.Count(text, "\r")))
	t := &turnList{l: l}
	for _, ln := range splitLines(text) {
		l.tick(1 + len(ln)/64)
		s := strip(ln)
		m := speakerRe.FindStringSubmatch(s)
		switch {
		case m != nil:
			t.add(turn{Speaker: strip(m[1]), Text: m[2]})
		case s != "" && len(t.turns) > 0:
			t.more(s)
		case s != "":
			t.add(turn{Speaker: "Unknown", Text: s})
		}
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}

// looksLikeTranscript tells speaker-labelled lines ("Dana: hello") apart from prose: at least two people who
// each speak more than once, with enough of the lines theirs.
func looksLikeTranscript(lines []string) bool {
	var full []string
	for _, ln := range lines {
		if strip(ln) != "" {
			full = append(full, ln)
		}
	}
	who := map[string]int{}
	for _, ln := range full {
		m := speakerRe.FindStringSubmatch(stampRe.ReplaceAllString(strip(ln), ""))
		if m != nil && nameRe.MatchString(strip(m[1])) {
			who[strip(m[1])]++
		}
	}
	people, turns := 0, 0
	for _, n := range who {
		if n >= 2 {
			people++
			turns += n
		}
	}
	return people >= 2 && turns >= 4 && float64(turns) >= 0.3*float64(len(full))
}

// transcriptFromLines reads speaker-labelled lines with optional time stamps ("[00:00:09] Sam: hi").
func transcriptFromLines(l *limits, lines []string, ref, title string, meta map[string]any) RawDoc {
	t := &turnList{l: l}
	for _, ln := range lines {
		l.tick(1 + len(ln)/64)
		s := strip(ln)
		if s == "" {
			continue
		}
		loc := stampRe.FindStringIndex(s)
		rest := s
		if loc != nil {
			rest = s[loc[1]:]
		}
		m := speakerRe.FindStringSubmatch(rest)
		switch {
		case m != nil && nameRe.MatchString(strip(m[1])):
			var at any
			if loc != nil {
				at = strings.Trim(s[:loc[1]], " []()-–")
			}
			t.add(turn{Speaker: strip(m[1]), Text: m[2], T: at})
		case len(t.turns) > 0:
			t.more(rest)
		default:
			t.add(turn{Speaker: "Unknown", Text: rest})
		}
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}

// Excel files: a zip archive with one XML part per sheet, one for the texts they share and one for the number formats.
// A sheet can be large, so its cells are read one by one and never as a tree. A date is a number with a format that
// says so, and is written as a day a person can read.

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
