// The search of the guides: every section that has all the words.

package guides

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// most is how many sections a search shows.
const most = 30

// markup matches what is Markdown or HTML and no word.
var markup = regexp.MustCompile("<[^>]*>|\\]\\([^)]*\\)|[*`|\\[\\]]|(?m:^ *[#>-]+ )")

// hit is one section a search found.
type hit struct {
	Guide, Section, Href, Text string
	rank                       int
}

// search finds the sections that hold every word. Those with a word in their heading come first.
func (h *Handler) search(q string) []hit {
	words := strings.Fields(strings.ToLower(q))
	var hits []hit
	for _, g := range h.groups {
		for _, p := range g.Pages {
			src, err := fs.ReadFile(p.set.Files, p.File)
			if err != nil {
				continue
			}
			hits = append(hits, h.sections(p, src, words)...)
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return b.rank - a.rank })
	return hits[:min(len(hits), most)]
}

// sections are those of one guide that hold every word.
func (h *Handler) sections(p item, src []byte, words []string) []hit {
	var hits []hit
	add := func(s hit, body string) {
		body = markup.ReplaceAllString(body, " ")
		if found, ok := excerpt(body, words); ok {
			s.Text = found
			for _, w := range words {
				s.rank += strings.Count(strings.ToLower(s.Guide+" "+s.Section), w)
			}
			hits = append(hits, s)
		}
	}
	doc := h.md.Parser().Parse(text.NewReader(src))
	open, start := hit{Guide: p.Label, Href: p.Href}, 0
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		head, ok := n.(*ast.Heading)
		if !ok || head.Level == 1 || head.Lines().Len() == 0 {
			continue
		}
		line := head.Lines().At(0)
		add(open, string(src[start:line.Start]))
		id, _ := head.AttributeString("id")
		name, _ := id.([]byte)
		open = hit{Guide: p.Label, Section: markup.ReplaceAllString(string(line.Value(src)), ""),
			Href: p.Href + "#" + string(name)}
		start = line.Start
	}
	add(open, string(src[start:]))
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
	return short(best), true
}

// short cuts a line at a word, after about 200 letters.
func short(s string) string {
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
