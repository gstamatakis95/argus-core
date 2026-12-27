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
	"strings"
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
