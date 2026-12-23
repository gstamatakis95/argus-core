// Pages out of Markdown-shaped lines: Markdown and plain text, and what the Office and PDF readers emit. "#"
// headings open sections, runs of "|" lines are tables, fenced code is kept as written.

package parse

import (
	"cmp"
	"strings"
)

var (
	headRe = unicodeRE(`^(#{1,6})\s+(.*\S)\s*$`)
	ruleRe = unicodeRE(`^\|[\s|:-]+\|?$`)
)

// pageBuilder lays out a page: the body, its segments and the heading path that names the current section.
type pageBuilder struct {
	body     textBuf
	segs     []Segment
	path     []heading
	secStart [2]int
	title    string
}

// newPage starts a page inside the budgets of its file.
func newPage(l *limits, title string) pageBuilder {
	return pageBuilder{body: textBuf{l: l}, title: title}
}

// segment appends a segment under the current heading, whose words it repeats.
func (p *pageBuilder) segment(s Segment) {
	s.Heading = p.headingPath()
	p.body.l.made(segmentPart)
	p.body.l.wrote(len(s.Heading))
	p.segs = append(p.segs, s)
}

// heading is one level of the heading path.
type heading struct {
	level int
	text  string
}

// headingPath names the current section, "Top > Sub", or the title outside any heading.
func (p *pageBuilder) headingPath() string {
	parts := make([]string, len(p.path))
	for i, h := range p.path {
		parts[i] = h.text
	}
	return cmp.Or(strings.Join(parts, " > "), p.title)
}

// push opens a heading at a level, closing the deeper or equal ones.
func (p *pageBuilder) push(level int, text string) {
	for len(p.path) > 0 && p.path[len(p.path)-1].level >= level {
		p.path = p.path[:len(p.path)-1]
	}
	p.path = append(p.path, heading{level, text})
}

// closeSection ends the current section when it holds words.
func (p *pageBuilder) closeSection() {
	if strip(p.body.since(p.secStart)) != "" {
		p.segment(Segment{Start: p.secStart[0], End: p.body.Len(), Kind: "section", Meta: map[string]any{}})
	}
	p.secStart = p.body.mark()
}

// table appends a table segment.
func (p *pageBuilder) table(start int, header []string, nRows int) {
	h := make([]any, len(header))
	for i, c := range header {
		h[i] = c
	}
	p.segment(Segment{Start: start, End: p.body.Len(), Kind: "table",
		Meta: map[string]any{"header": h, "n_rows": nRows}})
}

// cells splits a "| a | b |" line into squashed cells.
func cells(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i, c := range parts {
		parts[i] = squash(c)
	}
	return parts
}

// pageLines is the state of pageFromLines between lines.
type pageLines struct {
	pageBuilder
	tableStart int
	header     []string
	nRows      int
	fenced     bool
}

// closeTable ends the open table, if any.
func (p *pageLines) closeTable() {
	if p.tableStart >= 0 {
		p.table(p.tableStart, p.header, max(0, p.nRows-1))
		p.tableStart = -1
	}
}

// line lays out one line.
func (p *pageLines) line(raw string) {
	line := rstrip(raw)
	if strings.HasPrefix(lstrip(line), "```") {
		p.fenced = !p.fenced
		return
	}
	if strip(line) == "" {
		p.closeTable()
		return
	}
	if !p.fenced {
		if m := headRe.FindStringSubmatch(line); m != nil {
			p.closeTable()
			p.closeSection()
			level := len(m[1])
			p.push(level, squash(strings.Trim(m[2], "# ")))
			p.body.add(strings.Repeat("#", level), " ", p.path[len(p.path)-1].text, "\n")
			return
		}
		if strings.HasPrefix(lstrip(line), "|") {
			line = strip(line)
			if p.tableStart < 0 {
				p.tableStart, p.nRows, p.header = p.body.Len(), 0, cells(line)
			}
			if !ruleRe.MatchString(line) {
				p.nRows++
			}
			p.body.add(line, "\n")
			return
		}
	}
	p.closeTable()
	if !p.fenced {
		line = squash(line)
	}
	p.body.add(line, "\n")
}

// pageFromLines builds a page out of Markdown-shaped lines. Blank lines are dropped, so every offset points at
// words. With no title, the first top heading names the page, else the reference.
func pageFromLines(l *limits, lines []string, ref, title string, meta map[string]any) RawDoc {
	p := &pageLines{pageBuilder: newPage(l, title), tableStart: -1}
	for _, raw := range lines {
		l.tick(1 + len(raw)/64)
		p.line(raw)
	}
	p.closeTable()
	p.closeSection()
	if title == "" {
		for _, s := range p.segs {
			if h, _, _ := strings.Cut(s.Heading, " > "); s.Kind == "section" && h != "" {
				title = h
				break
			}
		}
		title = cmp.Or(title, ref)
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return RawDoc{SourceType: "page", SourceRef: ref, Title: title, Body: p.body.String(), Segments: p.segs,
		Meta: meta}
}

// textDoc reads plain text: a transcript when it looks like one, else a page.
func textDoc(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * (strings.Count(text, "\n") + strings.Count(text, "\r")))
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	if looksLikeTranscript(lines) {
		return transcriptFromLines(l, lines, ref, title, meta)
	}
	return pageFromLines(l, lines, ref, title, meta)
}
