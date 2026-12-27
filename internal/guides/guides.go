// Package guides shows the guides of docs/pages as pages of the running program, at /docs, with a menu and a search.
// A guide is an HTML file without the page around it, and keeps its name in its address (/docs/time.html). At
// /docs/time.md an agent reads the same guide as Markdown. The public site in site/ shows the guides with more around
// them.
package guides

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"golang.org/x/net/html"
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

// Set is the docs/ folder of one repository.
type Set struct {
	// Folder is where its guides are under /docs/, empty for /docs/ itself.
	Folder string
	// Repository is its name on GitHub.
	Repository string
	// Files holds the guides in pages/, the pictures they show, and site.json, the menu.
	Files fs.FS
}

// Handler serves the guides.
type Handler struct {
	sets   []*set
	groups []group
}

// set is a Set with its files under their addresses.
type set struct {
	Set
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

// New reads the menus. It fails when one names a guide that is not there.
func New(sets []Set) (*Handler, error) {
	h := &Handler{}
	for _, one := range sets {
		s := &set{Set: one, base: path.Join(root, one.Folder) + "/"}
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
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
func (h *Handler) guide(w http.ResponseWriter, s *set, file string, plain bool) {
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
func (h *Handler) find(address string) (*set, string) {
	best := h.sets[0]
	for _, s := range h.sets {
		if strings.HasPrefix(address, s.base) && len(s.base) > len(best.base) {
			best = s
		}
	}
	return best, strings.TrimPrefix(address, best.base)
}

// write sends the page.
func (h *Handler) write(w http.ResponseWriter, code int, v view) {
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
func (h *Handler) render(s *set, src []byte) (template.HTML, error) {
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
func (h *Handler) tag(s *set, raw string, t html.Token) string {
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
func (h *Handler) link(s *set, to string, at func(s *set, file string) string) string {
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
