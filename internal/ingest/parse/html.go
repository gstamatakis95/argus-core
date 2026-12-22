// HTML and Confluence storage format. The tree is built the way Python's html.parser builds it under
// BeautifulSoup: tags nest as written (no implied closing), an end tag closes the nearest open tag of its name and
// is ignored when there is none, and void elements never hold children.

package parse

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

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
	out := strings.Join(fields(strings.Join(parts, " ")), " ")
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
		for _, name := range names {
			if c.name == name {
				out = append(out, c)
				break
			}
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
				s.body.add(strings.Join(fields(c.data), " "), "\n")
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
	return RawDoc{SourceType: "page", SourceRef: ref, Title: firstOf(title, ref), Body: s.body.String(),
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
	for _, ln := range strings.Split(strings.Join(root.strings(nil), "\n"), "\n") {
		if ln = squash(ln); ln != "" {
			plain = append(plain, ln)
			total += runeLen(ln)
		}
	}
	raw := storageDoc(l, reparse(l, root), ref, firstOf(title, docTitle, ref), nil)
	if float64(runeLen(raw.Body)) < 0.6*float64(total) {
		lines := make([]string, 0, 2*len(plain))
		for _, ln := range plain {
			lines = append(lines, ln, "")
		}
		raw = pageFromLines(l, lines, ref, firstOf(title, docTitle), nil)
	}
	if strip(raw.Body) == "" {
		return raw, unreadable("This page has no text in it.")
	}
	return raw, nil
}

// reparse serialises a cleaned tree and reads it again, as the Python reader does with str(soup).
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
