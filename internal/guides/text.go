// What a guide says without its HTML: as Markdown for agents, and as plain lines for the search.

package guides

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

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
func (h *Handler) markdown(s *set, nodes []*html.Node, at func(*set, string) string) string {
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
