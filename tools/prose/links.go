// The second check: every relative link and picture in a Markdown file points at a file that exists.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// target matches the address of a Markdown link or picture, and the source of an HTML picture.
var target = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:src|srcset)="([^"]+)"`)

// dead lists the links in one line of the file at path that lead nowhere.
func dead(path, text string) []string {
	var out []string
	for _, m := range target.FindAllStringSubmatch(text, -1) {
		to, _, _ := strings.Cut(m[1]+m[2], "#")
		if to == "" || strings.Contains(to, ":") {
			continue
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), to)); err != nil {
			out = append(out, to)
		}
	}
	return out
}
