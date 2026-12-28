// The copy of the workbench that reports what is used.

package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
