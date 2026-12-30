// Guides shows the guides of docs/pages as pages of the running program, at /docs, with a menu and a search.
// A guide is an HTML file without the page around it, and keeps its name in its address (/docs/time.html). At
// /docs/time.md an agent reads the same guide as Markdown. The public site in site/ shows the guides with more around
// them.

package operations

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// github is where the files are that a guide links to and that are no guide.
const github = "https://github.com/gstamatakis95/"

// root is the address of the guides.
const root = "/docs/"

const (
	// folder is where the guides are in docs/.
	folder = "pages"
	// indexFile is the guide that lists all others.
	indexFile = "index.html"
	// listMark is the element of the index that the list of the guides takes the place of.
	listMark = "<argus-guides></argus-guides>"
)

//go:embed page.html
var pageHTML string

// layout is the page around a guide, and holds the list of all guides as the template "list".
var layout = template.Must(template.New("page").Parse(pageHTML))

// GuideSet is the docs/ folder of one repository.
type GuideSet struct {
	// Folder is where its guides are under /docs/, empty for /docs/ itself.
	Folder string
	// Repository is its name on GitHub.
	Repository string
	// Files holds the guides in pages/, the pictures they show, and site.json, the menu.
	Files fs.FS
}

// Guides serves the guides.
type Guides struct {
	sets   []*set
	groups []group
}

// set is a Set with its files under their addresses.
type set struct {
	GuideSet
	base  string
	files http.Handler
}

// group is one part of the menu.
type group struct {
	Label string `json:"label"`
	Pages []item `json:"pages"`
}

// item is one guide in the menu. Live is the screen of the workbench that shows what it is about.
type item struct {
	File  string `json:"file"`
	Label string `json:"label"`
	Live  string `json:"live"`
	Href  string `json:"-"`
	// Summary is the first sentence of the guide.
	Summary string `json:"-"`
	set     *set
}

// view is what the page shows.
type view struct {
	Title, Here, Live, Query string
	Markdown                 string
	Body                     template.HTML
	Groups                   []group
	Hits                     []hit
}

// NewGuides reads the menus. It fails when one names a guide that is not there.
func NewGuides(sets []GuideSet) (*Guides, error) {
	h := &Guides{}
	for _, one := range sets {
		s := &set{GuideSet: one, base: path.Join(root, one.Folder) + "/"}
		s.files = http.StripPrefix(s.base, http.FileServerFS(one.Files))
		h.sets = append(h.sets, s)
		groups, err := s.menu()
		if err != nil {
			return nil, fmt.Errorf("the guides of %s: %w", one.Repository, err)
		}
		h.groups = append(h.groups, groups...)
	}
	return h, nil
}

// menu reads site.json and gives every guide its address and a label.
func (s *set) menu() ([]group, error) {
	b, err := fs.ReadFile(s.Files, "site.json")
	if err != nil {
		return nil, err
	}
	var m struct {
		Groups []group `json:"groups"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for _, g := range m.Groups {
		for i := range g.Pages {
			p := &g.Pages[i]
			nodes, err := s.read(p.File)
			if err != nil {
				return nil, err
			}
			p.set, p.Href, p.Summary = s, s.base+p.File, summary(nodes)
			p.Label = cmp.Or(p.Label, title(nodes))
		}
	}
	return m.Groups, nil
}

// source is the text of a guide.
func (s *set) source(file string) ([]byte, error) {
	return fs.ReadFile(s.Files, path.Join(folder, file))
}

// ServeHTTP answers with a guide, a picture, what a search finds, or the lists for agents. A guide is a page, and
// Markdown for who asks for that.
func (h *Guides) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		h.write(w, http.StatusOK, view{Title: "Search", Query: q, Hits: h.search(q)})
		return
	}
	s, file := h.find(r.URL.Path)
	file = cmp.Or(file, indexFile)
	name, plain := strings.CutSuffix(file, ".md")
	switch {
	case s == h.sets[0] && (file == overviewFile || file == everythingFile):
		h.list(w, file)
	case plain:
		h.guide(w, s, name+".html", true)
	case strings.HasSuffix(file, ".html"):
		w.Header().Set("Vary", "Accept")
		h.guide(w, s, file, wantsMarkdown(r))
	default:
		s.files.ServeHTTP(w, r)
	}
}

// guide sends one guide, as a page or as Markdown. Every folder has the same index, the one of the first.
func (h *Guides) guide(w http.ResponseWriter, s *set, file string, plain bool) {
	if file == indexFile {
		s = h.sets[0]
	}
	src, err := s.source(file)
	if err != nil {
		h.write(w, http.StatusNotFound, view{Title: "There is no guide here"})
		return
	}
	nodes, err := parse(src)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if plain {
		sendText(w, "text/markdown", h.markdown(s, nodes, here))
		return
	}
	body, err := h.render(s, src)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	v := view{Title: title(nodes), Here: s.base + file, Body: body, Markdown: here(s, file)}
	for _, g := range h.groups {
		for _, p := range g.Pages {
			if p.Href == v.Here {
				v.Live = p.Live
			}
		}
	}
	h.write(w, http.StatusOK, v)
}

// find is the set an address belongs to, the one with the longest base, and the file in it.
func (h *Guides) find(address string) (*set, string) {
	best := h.sets[0]
	for _, s := range h.sets {
		if strings.HasPrefix(address, s.base) && len(s.base) > len(best.base) {
			best = s
		}
	}
	return best, strings.TrimPrefix(address, best.base)
}

// write sends the page.
func (h *Guides) write(w http.ResponseWriter, code int, v view) {
	v.Groups = h.groups
	var b bytes.Buffer
	if err := layout.Execute(&b, v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(b.Bytes())
}

// render is the HTML of a guide with links that lead to a guide here, or else to GitHub, and with the list of all
// guides where it belongs.
func (h *Guides) render(s *set, src []byte) (template.HTML, error) {
	var b, list strings.Builder
	z := html.NewTokenizer(bytes.NewReader(src))
	for kind := z.Next(); kind != html.ErrorToken; kind = z.Next() {
		raw := string(z.Raw())
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			raw = h.tag(s, raw, z.Token())
		}
		b.WriteString(raw)
	}
	if err := layout.ExecuteTemplate(&list, "list", h.groups); err != nil {
		return "", err
	}
	//nolint:gosec // The guides are part of the program, nobody else writes them.
	return template.HTML(strings.Replace(b.String(), listMark, list.String(), 1)), nil
}

// tag is an opening tag with its addresses as the page needs them. raw is how the guide writes it.
func (h *Guides) tag(s *set, raw string, t html.Token) string {
	changed := false
	for i, a := range t.Attr {
		if a.Key == "href" || a.Key == "src" || a.Key == "srcset" {
			t.Attr[i].Val, changed = h.link(s, a.Val, page), true
		}
	}
	if !changed {
		return raw
	}
	return t.String()
}

// page is the address of a guide as a page.
func page(s *set, file string) string {
	return s.base + file
}

// link is where a link of a guide leads. at gives the address of another guide.
func (h *Guides) link(s *set, to string, at func(s *set, file string) string) string {
	file, anchor, _ := strings.Cut(to, "#")
	if anchor != "" {
		anchor = "#" + anchor
	}
	for _, other := range h.sets {
		name, ok := strings.CutPrefix(file, github+other.Repository+"/blob/main/docs/"+folder+"/")
		if ok && other.has(path.Join(folder, name)) {
			return at(other, name) + anchor
		}
	}
	if file == "" || strings.Contains(file, ":") {
		return to
	}
	file = path.Join(folder, file)
	if !s.has(file) {
		return github + s.Repository + "/blob/main/" + path.Join("docs", file) + anchor
	}
	if name, ok := strings.CutPrefix(file, folder+"/"); ok {
		return at(s, name) + anchor
	}
	return s.base + file
}

// has says whether a file is among the guides and pictures.
func (s *set) has(name string) bool {
	info, err := fs.Stat(s.Files, name)
	return err == nil && !info.IsDir()
}

// The guides for agents: each one as Markdown without its pictures, a list of them all (llms.txt, see llmstxt.org), and
// all of them in one text.

const (
	// overviewFile lists the guides with a sentence on each.
	overviewFile = "llms.txt"
	// everythingFile holds every guide.
	everythingFile = "llms-full.txt"
	// about says what Argus is, at the top of both.
	about = "# Argus\n\n> Argus reads calls, tickets and documents into a knowledge graph with a governed ontology. " +
		"Every fact has its source, the time it was true and the time it was known. Agents read and suggest over " +
		"MCP, and people review.\n\n"
)

// sentence matches the first sentence of a paragraph, unless it is very short.
var sentence = regexp.MustCompile(`^.{40,}?[.?!](?: |$)`)

// here is the address of a guide for an agent that reads the running program.
func here(s *set, file string) string {
	return s.base + strings.Replace(file, ".html", ".md", 1)
}

// wantsMarkdown tells whether a request asks for Markdown in its Accept header. No browser does.
func wantsMarkdown(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/markdown")
}

// sendText sends a text.
func sendText(w http.ResponseWriter, kind, text string) {
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// list sends one of the two lists.
func (h *Guides) list(w http.ResponseWriter, file string) {
	if file == overviewFile {
		sendText(w, "text/plain", h.overview(here))
		return
	}
	text, err := h.everything(here)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sendText(w, "text/plain", text)
}

// overview is llms.txt.
func (h *Guides) overview(at func(*set, string) string) string {
	return fmt.Sprintf("%sEvery guide in one text: [%s](%s)\n%s", about, everythingFile,
		at(h.sets[0], everythingFile), h.listed(at))
}

// listed is the menu as Markdown, with a sentence on each guide.
func (h *Guides) listed(at func(*set, string) string) string {
	var b strings.Builder
	for _, g := range h.groups {
		_, _ = fmt.Fprintf(&b, "\n## %s\n\n", g.Label)
		for _, p := range g.Pages {
			_, _ = fmt.Fprintf(&b, "- [%s](%s): %s\n", p.Label, at(p.set, p.File), p.Summary)
		}
	}
	return b.String()
}

// everything is llms-full.txt.
func (h *Guides) everything(at func(*set, string) string) (string, error) {
	var b strings.Builder
	b.WriteString(about)
	for _, g := range h.groups {
		for _, p := range g.Pages {
			nodes, err := p.set.read(p.File)
			if err != nil {
				return "", err
			}
			_, _ = fmt.Fprintf(&b, "---\n\n%s\n", h.markdown(p.set, nodes, at))
		}
	}
	return b.String(), nil
}

// summary is the first sentence of a guide.
func summary(nodes []*html.Node) string {
	for _, n := range nodes {
		if n.Data != "p" {
			continue
		}
		p := line(n)
		return strings.TrimSpace(cmp.Or(sentence.FindString(p), p))
	}
	return ""
}

// WriteGuides writes the lists and every guide as Markdown files, for a site of files at an origin that ends with a
// slash.
func WriteGuides(dir, origin string, sets []GuideSet) error {
	h, err := NewGuides(sets)
	if err != nil {
		return err
	}
	at := func(s *set, file string) string {
		if file == everythingFile {
			return origin + file
		}
		return strings.TrimSuffix(origin, "/") + here(s, file)
	}
	files := map[string]string{overviewFile: h.overview(at)}
	if files[everythingFile], err = h.everything(at); err != nil {
		return err
	}
	for _, g := range h.groups {
		for _, p := range g.Pages {
			nodes, err := p.set.read(p.File)
			if err != nil {
				return err
			}
			files[strings.TrimPrefix(here(p.set, p.File), "/")] = h.markdown(p.set, nodes, at)
		}
	}
	nodes, err := h.sets[0].read(indexFile)
	if err != nil {
		return err
	}
	files[strings.TrimPrefix(here(h.sets[0], indexFile), "/")] = h.markdown(h.sets[0], nodes, at)
	for name, text := range files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// The search of the guides: every section that has all the words.

// most is how many sections a search shows.
const most = 30

// hit is one section a search found.
type hit struct {
	Guide, Section, Href, Text string
	rank                       int
}

// search finds the sections that hold every word. Those with a word in their heading come first.
func (h *Guides) search(q string) []hit {
	words := strings.Fields(strings.ToLower(q))
	var hits []hit
	for _, g := range h.groups {
		for _, p := range g.Pages {
			nodes, err := p.set.read(p.File)
			if err != nil {
				continue
			}
			hits = append(hits, sections(p, nodes, words)...)
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return b.rank - a.rank })
	return hits[:min(len(hits), most)]
}

// sections are those of one guide that hold every word.
func sections(p item, nodes []*html.Node, words []string) []hit {
	var hits []hit
	open, body := hit{Guide: p.Label, Href: p.Href}, ""
	add := func() {
		found, ok := excerpt(body, words)
		if !ok {
			return
		}
		open.Text = found
		for _, w := range words {
			open.rank += strings.Count(strings.ToLower(open.Guide+" "+open.Section), w)
		}
		hits = append(hits, open)
	}
	for _, n := range nodes {
		if n.Data == "h2" || n.Data == "h3" {
			add()
			open, body = hit{Guide: p.Label, Section: line(n), Href: p.Href + "#" + attr(n, "id")}, ""
		}
		body += lines(n)
	}
	add()
	return hits
}

// excerpt is the line of a section with the most of the words, and whether the section has all of them.
func excerpt(body string, words []string) (string, bool) {
	low := strings.ToLower(body)
	for _, w := range words {
		if !strings.Contains(low, w) {
			return "", false
		}
	}
	best, count := "", 0
	for line := range strings.Lines(body) {
		n := 0
		for _, w := range words {
			if strings.Contains(strings.ToLower(line), w) {
				n++
			}
		}
		if n > count {
			best, count = strings.Join(strings.Fields(line), " "), n
		}
	}
	return guidesShort(best), true
}

// guidesShort cuts a line at a word, after about 200 letters.
func guidesShort(s string) string {
	r := []rune(s)
	if len(r) <= 200 {
		return s
	}
	cut := string(r[:200])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return cut + " ..."
}

// What a guide says without its HTML: as Markdown for agents, and as plain lines for the search.

// read parses a guide.
func (s *set) read(file string) ([]*html.Node, error) {
	src, err := s.source(file)
	if err != nil {
		return nil, err
	}
	return parse(src)
}

// parse gives the elements of a guide, in order.
func parse(src []byte) ([]*html.Node, error) {
	around := &html.Node{Type: html.ElementNode, Data: "main", DataAtom: atom.Main}
	return html.ParseFragment(bytes.NewReader(src), around)
}

// title is the first heading of a guide.
func title(nodes []*html.Node) string {
	for _, n := range nodes {
		if n.Data == "h1" {
			return line(n)
		}
	}
	return ""
}

// attr is an attribute of an element, empty when it has none of that name.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// lines are the words in an element, with a line for each paragraph, point and row.
func lines(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := range n.ChildNodes() {
		b.WriteString(lines(c))
	}
	switch n.Data {
	case "td", "th":
		b.WriteString(" ")
	case "h1", "h2", "h3", "p", "li", "tr", "pre":
		b.WriteString("\n")
	}
	return b.String()
}

// line is the words in an element on one line.
func line(n *html.Node) string {
	return strings.Join(strings.Fields(lines(n)), " ")
}

// markdown is a guide as an agent reads it: words in place of pictures, and links that lead to Markdown.
func (h *Guides) markdown(s *set, nodes []*html.Node, at func(*set, string) string) string {
	w := writer{link: func(to string) string { return h.link(s, to, at) }, list: func() string { return h.listed(at) }}
	var parts []string
	for _, n := range nodes {
		if text := strings.TrimSpace(w.block(n)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// writer writes Markdown. link says where a link leads, and list is the list of all guides.
type writer struct {
	link func(string) string
	list func() string
}

// block writes an element that stands on its own.
func (w writer) block(n *html.Node) string {
	switch n.Data {
	case "h1", "h2", "h3":
		return strings.Repeat("#", int(n.Data[1]-'0')) + " " + w.inside(n)
	case "pre":
		return w.code(n)
	case "ul", "ol":
		return w.points(n)
	case "table":
		return w.table(n)
	case "argus-guides":
		return w.list()
	}
	return w.inline(n)
}

// code writes a block of code with its language.
func (w writer) code(pre *html.Node) string {
	language := ""
	if c := pre.FirstChild; c != nil {
		language = strings.TrimPrefix(attr(c, "class"), "language-")
	}
	return fmt.Sprintf("```%s\n%s\n```", language, strings.TrimRight(lines(pre), "\n"))
}

// points writes a list. What stands under a point keeps its place there.
func (w writer) points(list *html.Node) string {
	var out []string
	first, err := strconv.Atoi(attr(list, "start"))
	if err != nil {
		first = 1
	}
	for li := range list.ChildNodes() {
		if li.Data != "li" {
			continue
		}
		mark := "- "
		if list.Data == "ol" {
			mark = fmt.Sprintf("%d. ", first+len(out))
		}
		text := strings.TrimSpace(w.inside(li))
		out = append(out, mark+strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", len(mark))))
	}
	return strings.Join(out, "\n")
}

// table writes a table, whose first row is its head.
func (w writer) table(n *html.Node) string {
	var out []string
	for row := range n.Descendants() {
		if row.Data != "tr" {
			continue
		}
		text, cells := "|", 0
		for c := range row.ChildNodes() {
			if c.Data == "td" || c.Data == "th" {
				text += " " + strings.ReplaceAll(strings.TrimSpace(w.inside(c)), "|", "\\|") + " |"
				cells++
			}
		}
		out = append(out, text)
		if len(out) == 1 {
			out = append(out, "|"+strings.Repeat(" --- |", cells))
		}
	}
	return strings.Join(out, "\n")
}

// inside writes what is in an element.
func (w writer) inside(n *html.Node) string {
	var b strings.Builder
	for c := range n.ChildNodes() {
		b.WriteString(w.inline(c))
	}
	return b.String()
}

// inline writes a part of a line, or a block inside of a point.
func (w writer) inline(n *html.Node) string {
	if n.Type != html.ElementNode {
		if n.Type == html.TextNode {
			return n.Data
		}
		return ""
	}
	switch n.Data {
	case "a":
		return fmt.Sprintf("[%s](%s)", w.inside(n), w.link(attr(n, "href")))
	case "strong":
		return "**" + w.inside(n) + "**"
	case "em":
		return "*" + w.inside(n) + "*"
	case "code":
		return quoted(lines(n))
	case "picture":
		return "Diagram: " + strings.TrimSpace(w.inside(n))
	case "img":
		if n.Parent != nil && n.Parent.Data == "picture" {
			return attr(n, "alt")
		}
		return "Picture: " + attr(n, "alt")
	case "source":
		return ""
	case "ul", "ol", "pre", "table":
		return "\n" + w.block(n) + "\n"
	}
	return w.inside(n)
}

// quoted is code in a line, between more backticks than it has itself.
func quoted(code string) string {
	if strings.Contains(code, "`") {
		return "`` " + code + " ``"
	}
	return "`" + code + "`"
}
