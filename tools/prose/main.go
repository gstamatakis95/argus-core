// Command prose keeps the writing plain. It fails when a guide, a Markdown text, a code comment, a text in Terraform or
// the words of an html template hold an em dash or a semicolon, when a link in a text leads nowhere, when a guide is
// not well formed, and when a JavaScript, TypeScript or shell script holds a semicolon it can do without. Other code is
// not read, and neither is anything between backticks or in a fenced block.
//
//	go run ./tools/prose .
package main

import (
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// skipped are folders of generated, vendored and recorded files.
var skipped = map[string]bool{".git": true, "node_modules": true, "vendor": true, "gen": true, "testdata": true,
	".argus": true, "dist": true, "public": true, ".wrangler": true, ".astro": true}

// markers is what starts a comment, by file ending.
var markers = map[string]string{".proto": "//", ".sql": "--", ".sh": "#",
	".yml": "#", ".yaml": "#", ".tf": "#", ".hcl": "#", ".toml": "#", ".mk": "#"}

// scripts are the endings of JavaScript and TypeScript files.
var scripts = map[string]bool{".js": true, ".mjs": true, ".ts": true}

// quiet matches what is not prose: code between backticks, link targets, tags, addresses and entities.
var quiet = regexp.MustCompile("``[^`]+``|`[^`]*`|\\]\\([^)]*\\)|<[^>]+>|https?://\\S+|&#?\\w+;")

// unread matches the parts of an HTML file that hold code.
var unread = regexp.MustCompile(`(?s)<(?:pre|script|style|code)\b.*?</(?:pre|script|style|code)>`)

// main checks the trees named on the command line, or the current directory.
func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}
	bad := 0
	for _, root := range roots {
		left := ignored(root)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (skipped[d.Name()] || left[path]) {
				return filepath.SkipDir
			}
			if !d.IsDir() && !left[path] {
				bad += report(path)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if bad > 0 {
		fmt.Printf("%d lines to fix: no em dashes, no semicolons, no dead links\n", bad)
		os.Exit(1)
	}
}

// ignored are the files and folders under root that git ignores, such as what a build leaves behind.
func ignored(root string) map[string]bool {
	out := map[string]bool{}
	git := exec.Command("git", "ls-files", "-oi", "--exclude-standard", "--directory", "-z")
	git.Dir = root
	list, err := git.Output()
	if err != nil {
		return out
	}
	for name := range strings.SplitSeq(string(list), "\x00") {
		if name != "" {
			out[filepath.Join(root, name)] = true
		}
	}
	return out
}

// report prints each line of a file that needs rewording and returns how many it printed.
func report(path string) int {
	lines, code := prose(path)
	bad := len(code)
	for _, l := range code {
		fmt.Printf("%s:%d: no semicolon needed: %s\n", path, l.number, strings.TrimSpace(l.text))
	}
	if isGuide(path) {
		raw, _ := os.ReadFile(path)
		for _, why := range faults(string(raw)) {
			fmt.Printf("%s: %s\n", path, why)
			bad++
		}
	}
	for _, l := range lines {
		if Bad(l.text) {
			fmt.Printf("%s:%d: %s\n", path, l.number, strings.TrimSpace(l.text))
			bad++
		}
		if filepath.Ext(path) != ".md" && !isGuide(path) {
			continue
		}
		for _, to := range dead(path, l.text) {
			fmt.Printf("%s:%d: links to %s, which does not exist\n", path, l.number, to)
			bad++
		}
	}
	return bad
}

// Bad says whether a line of prose holds an em dash or a semicolon.
func Bad(text string) bool {
	return strings.ContainsAny(quiet.ReplaceAllString(text, ""), ";—")
}

// line is one line of prose and where it is.
type line struct {
	number int
	text   string
}

// prose reads the lines of a file that are written for people, and those of its code with a semicolon to drop.
func prose(path string) (words, code []line) {
	ext := filepath.Ext(path)
	if filepath.Base(path) == "Makefile" {
		ext = ".mk"
	}
	marker := markers[ext]
	if ext != ".md" && !isGuide(path) && ext != ".go" && !scripts[ext] && marker == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, []line{{0, err.Error()}}
	}
	switch ext {
	case ".md":
		return markdown(string(raw)), nil
	case ".html":
		return page(string(raw)), nil
	case ".go":
		return goComments(raw), nil
	case ".tf":
		return markdown(string(raw)), nil
	case ".sh":
		return comments(string(raw), marker), shell(string(raw))
	}
	if scripts[ext] {
		code, words = script(string(raw))
		return words, code
	}
	return comments(string(raw), marker), nil
}

// markdown is every line outside fenced blocks.
func markdown(text string) []line {
	var out []line
	fenced := false
	for i, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
			continue
		}
		if !fenced {
			out = append(out, line{i + 1, l})
		}
	}
	return out
}

// page is every line of an HTML file, without its code, scripts and styles.
func page(text string) []line {
	text = unread.ReplaceAllStringFunc(text, func(s string) string {
		return strings.Repeat("\n", strings.Count(s, "\n"))
	})
	var out []line
	for i, l := range strings.Split(text, "\n") {
		out = append(out, line{i + 1, l})
	}
	return out
}

// goComments is every line of every comment in a Go file, without directives and indented examples.
func goComments(raw []byte) []line {
	var out []line
	files := token.NewFileSet()
	file := files.AddFile("", files.Base(), len(raw))
	var s scanner.Scanner
	s.Init(file, raw, nil, scanner.ScanComments)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok != token.COMMENT || strings.HasPrefix(lit, "//go:") || strings.HasPrefix(lit, "//\t") {
			continue
		}
		for i, l := range strings.Split(lit, "\n") {
			out = append(out, line{file.Line(pos) + i, l})
		}
	}
}

// comments is the rest of each line after the marker, where the marker starts the line or follows a space.
func comments(text, marker string) []line {
	var out []line
	for i, l := range strings.Split(text, "\n") {
		if _, rest, ok := strings.Cut(" "+strings.TrimSpace(l), " "+marker); ok {
			out = append(out, line{i + 1, rest})
		}
	}
	return out
}

// The third check: a guide in docs/pages starts with its title, closes its tags, holds only elements that everything
// which shows the guides knows, and gives each heading an address
// that comes from its words, because the public site makes its own the same way.

// known are the elements of a guide. One more needs its lines in internal/operations/guides.go, and a look at how
// the public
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

// The second check: every relative link and picture in a guide or a Markdown file points at a file that exists.

// target matches the address of a link or a picture, in Markdown and in HTML.
var target = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:href|src|srcset)="([^"]+)"`)

// dead lists the links in one line of the file at path that lead nowhere.
func dead(path, text string) []string {
	var out []string
	for _, m := range target.FindAllStringSubmatch(text, -1) {
		to, _, _ := strings.Cut(m[1]+m[2], "#")
		if to == "" || strings.ContainsAny(to, ":{") || strings.HasPrefix(to, "/") {
			continue
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), to)); err != nil {
			out = append(out, to)
		}
	}
	return out
}

// The third check: JavaScript, TypeScript and shell scripts hold no semicolon the language can do without. What stays
// is the header of a counting loop and the end of a case in shell. The comments of a script and the words its html
// templates show are read as prose.

// js reads one JavaScript or TypeScript file.
type js struct {
	src   string
	at    int
	line  int
	last  string
	code  []line
	prose []line
}

// script returns the semicolons a JavaScript file could do without, and its prose.
func script(text string) (code, prose []line) {
	r := &js{src: text, line: 1}
	for r.at < len(r.src) {
		r.block()
	}
	return r.code, r.prose
}

// closing is what ends a nested part, by what opens it.
var closing = map[byte]byte{'(': ')', '[': ']', '{': '}'}

// block reads code up to and with the bracket that closes it, or to the end of the file.
func (r *js) block() {
	for open := []string{}; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case closing[c] != 0:
			open = append(open, r.last+string(c))
			r.step(1)
		case c == ')' || c == ']' || c == '}':
			r.step(1)
			if len(open) == 0 {
				return
			}
			open = open[:len(open)-1]
		case c == ';':
			if len(open) == 0 || open[len(open)-1] != "for(" {
				r.code = append(r.code, line{r.line, r.current()})
			}
			r.step(1)
		default:
			r.token(c)
		}
	}
}

// word matches a name, a keyword or a number at the start of a text.
var word = regexp.MustCompile(`^[\w$\x{80}-\x{10ffff}]+`)

// token reads a comment, a string, a template, a pattern, a word or a single sign.
func (r *js) token(c byte) {
	rest := r.src[r.at:]
	switch {
	case strings.HasPrefix(rest, "//"):
		r.comment(upTo(rest, "\n"))
	case strings.HasPrefix(rest, "/*"):
		r.comment(upTo(rest, "*/") + 2)
	case c == '"' || c == '\'':
		r.quoted(c)
	case c == '`':
		r.template(r.last == "html")
	case c == '/' && r.pattern():
		r.quoted(c)
	case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		r.move(1)
	default:
		r.step(max(1, len(word.FindString(rest))))
	}
}

// upTo is where the mark starts in a text, or the end of the text.
func upTo(text, mark string) int {
	if i := strings.Index(text, mark); i >= 0 {
		return i
	}
	return len(text)
}

// step passes n bytes of code and remembers them as the last token.
func (r *js) step(n int) {
	r.last = r.src[r.at : r.at+n]
	r.move(n)
}

// move passes up to n bytes and counts the lines.
func (r *js) move(n int) {
	n = min(n, len(r.src)-r.at)
	r.line += strings.Count(r.src[r.at:r.at+n], "\n")
	r.at += n
}

// current is the line of the file the reader is on.
func (r *js) current() string {
	from := strings.LastIndexByte(r.src[:r.at], '\n') + 1
	return r.src[from : r.at+upTo(r.src[r.at:], "\n")]
}

// comment keeps the next n bytes as prose.
func (r *js) comment(n int) {
	n = min(n, len(r.src)-r.at)
	for i, l := range strings.Split(r.src[r.at:r.at+n], "\n") {
		r.prose = append(r.prose, line{r.line + i, l})
	}
	r.move(n)
}

// before are the words after which a slash starts a pattern and does not divide.
var before = map[string]bool{"return": true, "typeof": true, "case": true, "in": true, "of": true}

// pattern says whether the slash here starts a regular expression.
func (r *js) pattern() bool {
	return before[r.last] || !word.MatchString(r.last) && !strings.Contains(")]}\"'`", r.last) || r.last == ""
}

// quoted passes a string or a pattern that starts and ends with the mark.
func (r *js) quoted(mark byte) {
	r.step(1)
	for set := false; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case c == '\\':
			r.move(2)
			continue
		case c == mark && !set:
			r.step(1)
			return
		case mark == '/' && (c == '[' || c == ']'):
			set = c == '['
		}
		r.move(1)
	}
}

// template passes a template string. The words an html template shows are prose, what is inside a tag is not.
func (r *js) template(html bool) {
	r.step(1)
	var shown strings.Builder
	keep := func() {
		if html {
			r.prose = append(r.prose, line{r.line, shown.String()})
		}
		shown.Reset()
	}
	defer keep()
	for tag := false; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case c == '\\':
			r.move(2)
			continue
		case c == '`':
			r.step(1)
			return
		case strings.HasPrefix(r.src[r.at:], "${"):
			r.last = ""
			r.move(2)
			r.block()
			continue
		case c == '\n':
			keep()
		case c == '<' || c == '>':
			tag = c == '<'
		case !tag:
			shown.WriteByte(c)
		}
		r.move(1)
	}
}

// here matches the start of a text that a shell script holds, up to its closing word.
var here = regexp.MustCompile(`<<-?\s*["']?(\w+)["']?`)

// shell returns the semicolons a shell script could do without. Quoted text and texts held in the script are not read.
func shell(text string) []line {
	var out []line
	quote, until := byte(0), ""
	for i, l := range strings.Split(text, "\n") {
		if until != "" {
			if strings.TrimSpace(l) == until {
				until = ""
			}
			continue
		}
		var code string
		code, quote = bare(l, quote)
		if strings.Contains(strings.ReplaceAll(code, ";;", ""), ";") {
			out = append(out, line{i + 1, l})
		}
		if m := here.FindStringSubmatch(l); m != nil && strings.Contains(code, "<<") && !strings.Contains(code, "<<<") {
			until = m[1]
		}
	}
	return out
}

// bare is a line of shell without its quoted parts and its comment, and the quote still open at its end.
func bare(l string, quote byte) (string, byte) {
	var sb strings.Builder
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || l[i-1] == ' '):
			return sb.String(), 0
		case c < utf8.RuneSelf:
			sb.WriteByte(c)
		}
	}
	return sb.String(), quote
}
