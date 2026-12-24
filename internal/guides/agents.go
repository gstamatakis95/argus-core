// The guides for agents: each one as Markdown without its pictures, a list of them all (llms.txt, see llmstxt.org), and
// all of them in one text.

package guides

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

var (
	// diagram matches a drawing with its two shapes, screenshot a picture and part an interactive part of the site.
	diagram    = regexp.MustCompile(`(?s)<picture>.*?alt="([^"]*)".*?</picture>`)
	screenshot = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	part       = regexp.MustCompile(`<!-- site:[a-z-]+ -->\n*`)
	// target matches where a link leads.
	target = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	// words matches a link, for the words it is on.
	words = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// sentence matches the first sentence of a paragraph, unless it is very short.
	sentence = regexp.MustCompile(`^.{40,}?[.?!](?: |$)`)
)

// here is the address of a file for an agent that reads the running program.
func here(s *set, file string) string {
	if strings.HasSuffix(file, ".md") {
		return s.base + file + "?format=md"
	}
	return s.base + file
}

// wantsMarkdown tells whether a request asks for Markdown, in its address or in its Accept header. No browser does.
func wantsMarkdown(r *http.Request) bool {
	return r.URL.Query().Get("format") == "md" || strings.Contains(r.Header.Get("Accept"), "text/markdown")
}

// sendText sends a text.
func sendText(w http.ResponseWriter, kind, text string) {
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// list sends one of the two lists.
func (h *Handler) list(w http.ResponseWriter, file string) {
	write := h.overview
	if file == everythingFile {
		write = h.everything
	}
	text, err := write(here)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sendText(w, "text/plain", text)
}

// plain is a guide as an agent reads it: words in place of pictures, and links that lead to Markdown. Code stays as it
// is.
func (h *Handler) plain(s *set, src []byte, at func(*set, string) string) string {
	blocks := strings.Split(string(src), "```")
	for i := 0; i < len(blocks); i += 2 {
		b := part.ReplaceAllString(blocks[i], "")
		b = screenshot.ReplaceAllString(diagram.ReplaceAllString(b, "Diagram: $1"), "Picture: $1")
		blocks[i] = target.ReplaceAllStringFunc(b, func(m string) string {
			return "](" + h.link(s, target.FindStringSubmatch(m)[1], at) + ")"
		})
	}
	return strings.Join(blocks, "```")
}

// overview is llms.txt.
func (h *Handler) overview(at func(*set, string) string) (string, error) {
	var b strings.Builder
	b.WriteString(about)
	_, _ = fmt.Fprintf(&b, "Every guide in one text: [%s](%s)\n", everythingFile, at(h.sets[0], everythingFile))
	for _, g := range h.groups {
		_, _ = fmt.Fprintf(&b, "\n## %s\n\n", g.Label)
		for _, p := range g.Pages {
			src, err := fs.ReadFile(p.set.Files, p.File)
			if err != nil {
				return "", err
			}
			_, _ = fmt.Fprintf(&b, "- [%s](%s): %s\n", p.Label, at(p.set, p.File), summary(src))
		}
	}
	return b.String(), nil
}

// everything is llms-full.txt.
func (h *Handler) everything(at func(*set, string) string) (string, error) {
	var b strings.Builder
	b.WriteString(about)
	for _, g := range h.groups {
		for _, p := range g.Pages {
			src, err := fs.ReadFile(p.set.Files, p.File)
			if err != nil {
				return "", err
			}
			_, _ = fmt.Fprintf(&b, "---\n\n%s\n\n", strings.TrimSpace(h.plain(p.set, src, at)))
		}
	}
	return b.String(), nil
}

// summary is the first sentence of a guide.
func summary(src []byte) string {
	for p := range strings.SplitSeq(string(src), "\n\n") {
		if p == "" || p[0] < 'A' || p[0] > 'Z' {
			continue
		}
		p = strings.Join(strings.Fields(words.ReplaceAllString(p, "$1")), " ")
		if first := sentence.FindString(p); first != "" {
			return strings.TrimSpace(first)
		}
		return p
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
		return strings.TrimSuffix(origin, "/") + s.base + file
	}
	files := map[string]string{}
	if files[overviewFile], err = h.overview(at); err != nil {
		return err
	}
	if files[everythingFile], err = h.everything(at); err != nil {
		return err
	}
	for _, s := range h.sets {
		names, err := fs.Glob(s.Files, "*.md")
		if err != nil {
			return err
		}
		for _, name := range names {
			src, err := fs.ReadFile(s.Files, name)
			if err != nil {
				return err
			}
			files[strings.TrimPrefix(s.base, "/")+name] = h.plain(s, src, at)
		}
	}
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
