// Package guides shows the Markdown guides of docs/ as pages of the running program, at /docs, with a menu and a
// search. A guide keeps its file name in its address (/docs/time.md), so the links and the pictures in it work as they
// are written. The public site in site/ shows the same guides with more around them.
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

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

// github is where the files are that a guide links to and that are no guide.
const github = "https://github.com/gstamatakis95/"

// root is the address of the guides.
const root = "/docs/"

//go:embed page.html
var pageHTML string

// layout is the page around a guide.
var layout = template.Must(template.New("page").Parse(pageHTML))

// Set is the docs/ folder of one repository.
type Set struct {
	// Folder is where its guides are under /docs/, empty for /docs/ itself.
	Folder string
	// Repository is its name on GitHub.
	Repository string
	// Files holds the Markdown files, the pictures they show, and site.json, the menu.
	Files fs.FS
}

// Handler serves the guides.
type Handler struct {
	sets   []*set
	md     goldmark.Markdown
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
	set   *set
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
	h := &Handler{md: goldmark.New(goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()), goldmark.WithRendererOptions(html.WithUnsafe()))}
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
			src, err := fs.ReadFile(s.Files, p.File)
			if err != nil {
				return nil, err
			}
			p.set, p.Href = s, s.base+p.File
			if p.Label == "" {
				p.Label = title(src)
			}
		}
	}
	return m.Groups, nil
}

// title is the first heading of a guide.
func title(src []byte) string {
	line, _, _ := strings.Cut(string(src), "\n")
	return strings.TrimPrefix(line, "# ")
}

// ServeHTTP answers with a guide, a picture, what a search finds, or the lists for agents. A guide is a page, and
// Markdown for who asks for that.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		h.write(w, http.StatusOK, view{Title: "Search", Query: q, Hits: h.search(q)})
		return
	}
	s, file := h.find(r.URL.Path)
	if s == h.sets[0] && (file == overviewFile || file == everythingFile) {
		h.list(w, file)
		return
	}
	if file != "" && !strings.HasSuffix(file, ".md") {
		s.files.ServeHTTP(w, r)
		return
	}
	src, err := fs.ReadFile(s.Files, cmp.Or(file, "README.md"))
	if err != nil {
		h.write(w, http.StatusNotFound, view{Title: "There is no guide here"})
		return
	}
	w.Header().Set("Vary", "Accept")
	if wantsMarkdown(r) {
		sendText(w, "text/markdown", h.plain(s, src, here))
		return
	}
	body, err := h.render(s, src)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	v := view{Title: title(src), Here: r.URL.Path, Body: body, Markdown: here(s, cmp.Or(file, "README.md"))}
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

// render makes HTML of a guide. Its links lead to a guide here, or else to GitHub.
func (h *Handler) render(s *set, src []byte) (template.HTML, error) {
	doc := h.md.Parser().Parse(text.NewReader(src))
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if l, ok := n.(*ast.Link); ok && entering {
			l.Destination = []byte(h.link(s, string(l.Destination), page))
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := h.md.Renderer().Render(&b, src, doc); err != nil {
		return "", err
	}
	//nolint:gosec // The guides are part of the program, nobody else writes them.
	return template.HTML(b.String()), nil
}

// page is the address of a file as a page.
func page(s *set, file string) string {
	return s.base + file
}

// link is where a link of a guide leads. at gives the address of a file that is among the guides.
func (h *Handler) link(s *set, to string, at func(s *set, file string) string) string {
	file, anchor, _ := strings.Cut(to, "#")
	if anchor != "" {
		anchor = "#" + anchor
	}
	for _, other := range h.sets {
		name, ok := strings.CutPrefix(file, github+other.Repository+"/blob/main/docs/")
		if ok && other.has(name) {
			return at(other, name) + anchor
		}
	}
	if file == "" || strings.Contains(file, ":") {
		return to
	}
	if s.has(file) {
		return at(s, file) + anchor
	}
	return github + s.Repository + "/blob/main/" + path.Join("docs", file) + anchor
}

// has says whether a file is among the guides and pictures.
func (s *set) has(name string) bool {
	info, err := fs.Stat(s.Files, name)
	return err == nil && !info.IsDir()
}
