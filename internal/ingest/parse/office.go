// Word and PowerPoint files: zip archives of XML, read with archive/zip and encoding/xml. Paragraph styles give
// headings and list items, tables become Markdown rows, and each slide is a section under its title.

package parse

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	nsW  = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsA  = "http://schemas.openxmlformats.org/drawingml/2006/main"
	nsP  = "http://schemas.openxmlformats.org/presentationml/2006/main"
	nsDC = "http://purl.org/dc/terms/"
)

// MaxXML is the most one part of an Office file may unpack to; a zip bomb stops here.
const MaxXML = 80 * 1024 * 1024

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
func (n *xnode) attr(space, local string) (string, bool) {
	for _, a := range n.attrs {
		if a.Name.Space == space && a.Name.Local == local {
			return a.Value, true
		}
	}
	return "", false
}

// iter lists the element and its descendants in document order, as ElementTree's iter does.
func (n *xnode) iter(out []*xnode) []*xnode {
	out = append(out, n)
	for _, c := range n.children {
		out = c.iter(out)
	}
	return out
}

// iterTag lists the element and descendants with a name.
func (n *xnode) iterTag(space, local string) []*xnode {
	var out []*xnode
	for _, x := range n.iter(nil) {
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
func parseXML(data []byte) (*xnode, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []*xnode
	var root *xnode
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
			n := &xnode{space: t.Name.Space, local: t.Name.Local, attrs: t.Attr}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.children = append(p.children, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if k := len(stack); k > 0 && len(stack[k-1].children) == 0 {
				stack[k-1].text += string(t)
			}
		}
	}
	if root == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return root, nil
}

// zipXML reads one part of an Office file, nil when it is missing.
func zipXML(z *zip.Reader, name string) (*xnode, error) {
	var f *zip.File
	for _, x := range z.File {
		if x.Name == name {
			f = x
			break
		}
	}
	if f == nil {
		return nil, nil
	}
	if f.UncompressedSize64 > MaxXML {
		return nil, unreadable("This file unpacks to more than the reader accepts.")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, MaxXML+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxXML {
		return nil, unreadable("This file unpacks to more than the reader accepts.")
	}
	head := raw[:min(len(raw), 2048)]
	if bytes.Contains(head, []byte("<!DOCTYPE")) || bytes.Contains(head, []byte("<!ENTITY")) {
		return nil, unreadable("This file has an unexpected structure and was not read.")
	}
	return parseXML(raw)
}

// office opens an Office file as a zip archive.
func office(data []byte, what string) (*zip.Reader, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, unreadable("This is not a readable " + what + ". Old binary formats (.doc, .ppt) are not " +
			"supported: save it as .docx, .pptx or PDF.")
	}
	return z, nil
}

var dayRe = pyre(`^\d{4}-\d{2}-\d{2}`)

// coreDate is the day the file was last modified (or created), from its core properties.
func coreDate(z *zip.Reader) (string, error) {
	core, err := zipXML(z, "docProps/core.xml")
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
func wText(el *xnode) string {
	var b strings.Builder
	for _, n := range el.iter(nil) {
		switch {
		case n.is(nsW, "t"):
			b.WriteString(n.text)
		case n.is(nsW, "tab"), n.is(nsW, "br"), n.is(nsW, "cr"):
			b.WriteString(" ")
		}
	}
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

var headingStyle = pyre(`(?i)^heading\s*(\d)`)

// docxParagraph lays out one Word paragraph.
func docxParagraph(el *xnode) []string {
	text := wText(el)
	if text == "" {
		return []string{""}
	}
	ppr := el.find(nsW, "pPr")
	sval := ""
	if ppr != nil {
		if st := ppr.find(nsW, "pStyle"); st != nil {
			sval, _ = st.attr(nsW, "val")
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
func docxTable(el *xnode) []string {
	var rows [][]string
	for _, tr := range el.findAll(nsW, "tr") {
		var row []string
		for _, c := range tr.findAll(nsW, "tc") {
			row = append(row, strings.ReplaceAll(wText(c), "|", "/"))
		}
		rows = append(rows, row)
	}
	if rows = nonEmptyRows(rows); len(rows) == 0 {
		return nil
	}
	return append(append([]string{""}, mdTable(rows)...), "")
}

// DOCX reads a Word document.
func DOCX(data []byte, ref, title string) (RawDoc, error) {
	z, err := office(data, "Word document")
	if err != nil {
		return RawDoc{}, err
	}
	doc, err := zipXML(z, "word/document.xml")
	if err != nil {
		return RawDoc{}, err
	}
	if doc == nil {
		return RawDoc{}, unreadable("This is not a readable Word document (.docx).")
	}
	date, err := coreDate(z)
	if err != nil {
		return RawDoc{}, err
	}
	var lines []string
	if body := doc.find(nsW, "body"); body != nil {
		for _, el := range body.children {
			switch {
			case el.is(nsW, "p"):
				lines = append(lines, docxParagraph(el)...)
			case el.is(nsW, "tbl"):
				lines = append(lines, docxTable(el)...)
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
	if LooksLikeTranscript(lines) {
		return TranscriptFromLines(lines, ref, title, meta), nil
	}
	return PageFromLines(lines, ref, title, meta), nil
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

var slideName = regexp.MustCompile(`^ppt/slides/slide\d+\.xml$`)

// slideNumber is the number in a slide's part name.
func slideNumber(name string) int {
	nums := regexp.MustCompile(`\d+`).FindAllString(name, -1)
	n, _ := strconv.Atoi(nums[len(nums)-1])
	return n
}

// aText is the words of a DrawingML element.
func aText(el *xnode) string {
	var b strings.Builder
	for _, t := range el.iterTag(nsA, "t") {
		b.WriteString(t.text)
	}
	return squash(b.String())
}

// slideLines lays out one slide: its title as a "##" heading, then its paragraphs and tables.
func slideLines(s *xnode, i int) []string {
	head, rest := slideShapes(s)
	rest = append(rest, slideTables(s)...)
	if head == "" && len(rest) == 0 {
		return nil
	}
	return append([]string{"", "## " + firstOf(head, "Slide "+strconv.Itoa(i))}, rest...)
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
func slideShapes(s *xnode) (string, []string) {
	head := ""
	var rest []string
	for _, sp := range s.iterTag(nsP, "sp") {
		ph := placeholder(sp)
		var paras []string
		for _, p := range sp.iterTag(nsA, "p") {
			if t := aText(p); t != "" {
				paras = append(paras, t)
			}
		}
		typ := ""
		if ph != nil {
			typ, _ = ph.attr("", "type")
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
func slideTables(s *xnode) []string {
	var rest []string
	for _, tbl := range s.iterTag(nsA, "tbl") {
		var rows [][]string
		for _, tr := range tbl.findAll(nsA, "tr") {
			var row []string
			for _, c := range tr.findAll(nsA, "tc") {
				row = append(row, strings.ReplaceAll(aText(c), "|", "/"))
			}
			rows = append(rows, row)
		}
		if rows = nonEmptyRows(rows); len(rows) > 0 {
			rest = append(append(append(rest, ""), mdTable(rows)...), "")
		}
	}
	return rest
}

// PPTX reads a PowerPoint file.
func PPTX(data []byte, ref, title string) (RawDoc, error) {
	z, err := office(data, "PowerPoint file")
	if err != nil {
		return RawDoc{}, err
	}
	var names []string
	for _, f := range z.File {
		if slideName.MatchString(f.Name) {
			names = append(names, f.Name)
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return slideNumber(names[i]) < slideNumber(names[j]) })
	var lines []string
	for i, n := range names {
		s, err := zipXML(z, n)
		if err != nil {
			return RawDoc{}, err
		}
		if s != nil {
			lines = append(lines, slideLines(s, i+1)...)
		}
	}
	date, err := coreDate(z)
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
	return PageFromLines(lines, ref, title, meta), nil
}
