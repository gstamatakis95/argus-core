// The guides for agents: each one as Markdown without its pictures, a list of them all (llms.txt, see llmstxt.org), and
// all of them in one text.

package guides

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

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
func (h *Handler) list(w http.ResponseWriter, file string) {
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
func (h *Handler) overview(at func(*set, string) string) string {
	return fmt.Sprintf("%sEvery guide in one text: [%s](%s)\n%s", about, everythingFile,
		at(h.sets[0], everythingFile), h.listed(at))
}

// listed is the menu as Markdown, with a sentence on each guide.
func (h *Handler) listed(at func(*set, string) string) string {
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
func (h *Handler) everything(at func(*set, string) string) (string, error) {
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

// Write writes the lists and every guide as Markdown files, for a site of files at an origin that ends with a slash.
func Write(dir, origin string, sets []Set) error {
	h, err := New(sets)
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
