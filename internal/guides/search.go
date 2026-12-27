// The search of the guides: every section that has all the words.

package guides

import (
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// most is how many sections a search shows.
const most = 30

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
