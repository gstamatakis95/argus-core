// Word and PowerPoint files: zip archives of XML, read with archive/zip and encoding/xml. Paragraph styles give
// headings and list items, tables become Markdown rows, and each slide is a section under its title.

package parse

import (
	"archive/zip"
	"bytes"
	"cmp"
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
