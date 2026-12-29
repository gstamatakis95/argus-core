// The third check: a guide in docs/pages starts with its title, closes its tags, holds only elements that everything
// which shows the guides knows, and gives each heading an address
// that comes from its words, because the public site makes its own the same way.
package main

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// known are the elements of a guide. One more needs its lines in internal/guides/text.go, and a look at how the public
// site shows it.
var known = strings.Fields("h1 h2 h3 p a strong em code pre ul ol li table thead tbody tr th td picture source img " +
	"argus-guides argus-year argus-ask argus-dispute argus-clocks")

// isGuide tells whether a file is a guide.
func isGuide(path string) bool {
	return filepath.Ext(path) == ".html" && strings.HasSuffix(filepath.ToSlash(filepath.Dir(path)), "docs/pages")
}

// faults says what is wrong with the HTML of a guide.
func faults(src string) []string {
	var out, open []string
	ids := map[string]bool{"": true}
	if !strings.HasPrefix(src, "<h1>") {
		out = append(out, "it does not start with its title")
	}
	z := html.NewTokenizer(strings.NewReader(src))
	for kind := z.Next(); kind != html.ErrorToken; kind = z.Next() {
		t := z.Token()
		if kind == html.StartTagToken {
			out = append(out, opened(t, ids)...)
			if t.Data != "img" && t.Data != "source" {
				open = append(open, t.Data)
			}
		}
		if kind == html.EndTagToken {
			last := len(open) - 1
			if last < 0 || open[last] != t.Data {
				return append(out, "a tag is closed that is not the last one open: "+t.String())
			}
			open = open[:last]
		}
	}
	if len(open) > 0 {
		out = append(out, "not closed: "+strings.Join(open, " "))
	}
	return append(out, misnamed(src)...)
}

var (
	// headed matches a heading that has an address, with its words.
	headed = regexp.MustCompile(`<h[23] id="([^"]*)">(.*?)</h[23]>`)
	// tag matches a tag within a heading.
	tag = regexp.MustCompile(`<[^>]*>`)
	// mark matches what an address leaves out.
	mark = regexp.MustCompile(`[^\p{L}\p{N}_ -]`)
)

// misnamed lists the headings whose address is not made of their words.
func misnamed(src string) []string {
	var out []string
	for _, m := range headed.FindAllStringSubmatch(src, -1) {
		words := strings.ToLower(html.UnescapeString(tag.ReplaceAllString(m[2], "")))
		if want := strings.ReplaceAll(mark.ReplaceAllString(words, ""), " ", "-"); want != m[1] {
			out = append(out, "the id "+m[1]+" of a heading should be "+want)
		}
	}
	return out
}

// opened says what is wrong with an opening tag. ids are those of the headings before it.
func opened(t html.Token, ids map[string]bool) []string {
	var out []string
	if !slices.Contains(known, t.Data) {
		out = append(out, "no reader knows the element "+t.Data)
	}
	if t.Data == "h2" || t.Data == "h3" {
		if ids[id(t)] {
			out = append(out, "a heading has no id of its own: "+t.String())
		}
		ids[id(t)] = true
	}
	return out
}

// id is the id of a tag.
func id(t html.Token) string {
	for _, a := range t.Attr {
		if a.Key == "id" {
			return a.Val
		}
	}
	return ""
}
