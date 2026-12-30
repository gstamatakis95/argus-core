// Command uicover says which controls of the workbench no browser suite uses. A control is a handler, a key or a link
// in workbench/app/js. The suites run against a copy of the workbench in which each control reports when it is used.
//
//	uicover -copy DIR -hits FILE -addr HOST:PORT   writes the copy, then notes what is used until it is stopped
//	uicover -hits FILE                             lists the controls that nothing used, exits 1 when there are any
//
// tools/ui-suites.sh runs both.
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// app is where the workbench is, seen from the root of the repository.
const app = "workbench/app"

// main writes the copy and listens, or reports.
func main() {
	dir := flag.String("copy", "", "write the reporting copy of the workbench into this folder, and listen")
	hits := flag.String("hits", "", "the file of what was used")
	addr := flag.String("addr", "127.0.0.1:8789", "where the copy reports to")
	flag.Parse()
	if *dir != "" {
		log.Fatal(listen(*dir, *hits, *addr))
	}
	used, err := os.ReadFile(*hits)
	if err != nil {
		log.Fatal(err)
	}
	all, err := controls(app)
	if err != nil {
		log.Fatal(err)
	}
	if left := unused(all, string(used)); report(os.Stdout, all, left) {
		os.Exit(1)
	}
}

// listen writes the copy and then adds a line to the file of hits for each control that is used.
func listen(dir, hits, addr string) error {
	at, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if err := write(app, dir, "http://"+addr); err != nil {
		return err
	}
	out, err := os.Create(hits)
	if err != nil {
		return err
	}
	var mu sync.Mutex
	note := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := io.ReadAll(io.LimitReader(r.Body, 200))
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintln(out, string(id)); err != nil {
			log.Print(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return (&http.Server{Handler: note, ReadHeaderTimeout: time.Minute}).Serve(at)
}

// controls lists every control of the workbench.
func controls(app string) ([]control, error) {
	files, err := filepath.Glob(filepath.Join(app, "js", "*.js"))
	var out []control
	for _, path := range files {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, scan(filepath.Base(path), string(text))...)
	}
	return out, err
}

// id names a control in the copy and in the file of hits.
func (c control) id() string { return fmt.Sprintf("%s:%d:%d", c.file, c.line, c.from) }

// unused lists the controls that the file of hits does not name.
func unused(all []control, hits string) []control {
	used := strings.Split(hits, "\n")
	return slices.DeleteFunc(slices.Clone(all), func(c control) bool { return slices.Contains(used, c.id()) })
}

// report writes the unused controls with their place. It says whether there are any.
func report(w io.Writer, all, left []control) bool {
	for _, c := range left {
		_, _ = fmt.Fprintf(w, "%s/js/%s:%d: no browser suite uses this %s: %s\n", app, c.file, c.line, c.what, c.code)
	}
	_, _ = fmt.Fprintf(w, "controls: the browser suites use %d of %d\n", len(all)-len(left), len(all))
	return len(left) > 0
}

// The copy of the workbench that reports what is used.

//go:embed report.js
var reporter string

// write copies the workbench into dir. The scripts tell the address `to` when a control is used. What tells it is a
// file of its own, since the page runs no script that is written into it.
func write(app, dir, to string) error {
	if err := os.CopyFS(dir, os.DirFS(app)); err != nil {
		return err
	}
	all, err := controls(app)
	if err != nil {
		return err
	}
	of := map[string][]control{}
	for _, c := range all {
		of[c.file] = append(of[c.file], c)
	}
	for file, list := range of {
		if err := edit(filepath.Join(dir, "js", file), func(s string) string { return wrap(s, list) }); err != nil {
			return err
		}
	}
	script := strings.Replace(reporter, "ADDRESS", to, 1)
	if err := os.WriteFile(filepath.Join(dir, "js", "report.js"), []byte(script), 0o600); err != nil {
		return err
	}
	return edit(filepath.Join(dir, "index.html"), func(s string) string {
		return strings.Replace(s, "</head>", `<script src="/app/js/report.js"></script></head>`, 1)
	})
}

// edit changes the text of a file.
func edit(path string, change func(string) string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(change(string(text))), 0o600)
}

// wrap puts each handler and key into a call of `noteUse`, and a mark on each link. One control may hold another.
func wrap(src string, list []control) string {
	put := map[int]string{}
	for _, c := range list {
		if c.what == "link" {
			put[c.from] += fmt.Sprintf(" data-control=%q", c.id())
			continue
		}
		put[c.from] += fmt.Sprintf("noteUse(%q, ", c.id())
		put[c.to] = ")" + put[c.to]
	}
	var out strings.Builder
	for i := range len(src) {
		out.WriteString(put[i])
		out.WriteByte(src[i])
	}
	return out.String()
}

// Finding the controls in the source of the workbench: where each one starts and ends, and what it is.

// control is one thing a person can do: a handler, a key, or a link.
type control struct {
	// file and line say where it is written.
	file string
	line int
	// what is its kind, such as onClick, link, or the text that the list of keys shows.
	what string
	// from and to are the code to wrap. They are the same for a link, which gets a mark in that place.
	from, to int
	// code is how it begins, to tell it from others in the same line.
	code string
}

// The ways a control is written in the workbench.
var (
	handler  = regexp.MustCompile(`\b(on[A-Z]\w*)=\$\{`)
	listener = regexp.MustCompile(`addEventListener\("(pointer|key|mouse|dbl|wheel|drag|drop)\w*", `)
	shortcut = regexp.MustCompile("\\[\\[(?:\"[^\"]*\"(?:, )?)+\\], (\"[^\"]*\"|`(?:[^`$]|\\$\\{[^}]*\\})*`), ")
	link     = regexp.MustCompile(`<(?:a|summary)\b`)
	comment  = regexp.MustCompile(`(?m)^\s*//.*$`)
)

// scan lists the controls of one script in the order they are written.
func scan(file, src string) []control {
	code := comment.ReplaceAllStringFunc(src, func(s string) string { return strings.Repeat(" ", len(s)) })
	var out []control
	add := func(what string, at, from, to int) {
		begin, _, _ := strings.Cut(src[from:min(from+70, len(src))], "\n")
		out = append(out, control{file, 1 + strings.Count(src[:at], "\n"), what, from, to, begin})
	}
	for _, m := range handler.FindAllStringSubmatchIndex(code, -1) {
		add(code[m[2]:m[3]], m[0], m[1], end(code, m[1]))
	}
	for _, m := range listener.FindAllStringIndex(code, -1) {
		add(strings.Trim(code[m[0]+len("addEventListener("):m[1]], `", `), m[0], m[1], end(code, m[1]))
	}
	for _, m := range shortcut.FindAllStringSubmatchIndex(code, -1) {
		add("key "+code[m[0]+1:m[2]-2], m[0], m[1], end(code, m[1]))
	}
	for _, m := range link.FindAllStringIndex(code, -1) {
		add("link", m[0], m[1], m[1])
	}
	slices.SortFunc(out, func(a, b control) int { return a.from - b.from })
	return out
}

// end finds where the expression that starts at i is over: before a comma or a bracket that is not its own.
func end(s string, i int) int {
	for depth := 0; i < len(s); i++ {
		switch c := s[i]; {
		case strings.IndexByte("([{", c) >= 0:
			depth++
		case strings.IndexByte(")]}", c) >= 0:
			if depth == 0 {
				return i
			}
			depth--
		case c == ',' && depth == 0:
			return i
		default:
			i = skip(s, i)
		}
	}
	return i
}

// skip gives the last place of the text, template, comment or pattern that starts at i, else i itself.
func skip(s string, i int) int {
	switch {
	case s[i] == '"' || s[i] == '\'':
		return quoted(s, i)
	case s[i] == '`':
		return template(s, i)
	case strings.HasPrefix(s[i:], "//"):
		if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
			return i + n
		}
		return len(s)
	case s[i] == '/' && startsPattern(s, i):
		return quoted(s, i)
	}
	return i
}

// startsPattern tells a regular expression from a division, by what stands before it.
func startsPattern(s string, i int) bool {
	before := strings.TrimRight(s[:i], " ")
	return before == "" || strings.IndexByte("(,=:[!&|?{}", before[len(before)-1]) >= 0
}

// quoted finds the end of a text or a pattern, which is the sign it starts with.
func quoted(s string, i int) int {
	for sign := s[i]; ; {
		if i++; i >= len(s) || s[i] == sign {
			return i
		}
		if s[i] == '\\' {
			i++
		}
	}
}

// template finds the end of a template, whose ${...} hold code again.
func template(s string, i int) int {
	for i++; i < len(s) && s[i] != '`'; i++ {
		switch {
		case s[i] == '\\':
			i++
		case strings.HasPrefix(s[i:], "${"):
			i = hole(s, i+2)
		}
	}
	return i
}

// hole finds the bracket that closes the code of a template.
func hole(s string, i int) int {
	for i = end(s, i); i < len(s) && s[i] != '}'; {
		i = end(s, i+1)
	}
	return i
}
