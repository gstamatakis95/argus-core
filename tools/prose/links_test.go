// A test that every link and picture in the Markdown files of this repository points at a file that exists.
package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// target matches the address of a Markdown link or picture, and the source of an HTML picture.
var target = regexp.MustCompile(`\]\(([^)\s]+)\)|src="([^"]+)"`)

// TestLinks follows each relative link.
func TestLinks(t *testing.T) {
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && skipped[d.Name()] {
			return firstOf(err, filepath.SkipDir)
		}
		if filepath.Ext(path) == ".md" {
			checkLinks(t, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// firstOf is err, or the fallback when there is none.
func firstOf(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// checkLinks reports each link of one file that leads nowhere.
func checkLinks(t *testing.T, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	for _, l := range markdown(string(raw)) {
		for _, m := range target.FindAllStringSubmatch(l.text, -1) {
			to, _, _ := strings.Cut(m[1]+m[2], "#")
			if to == "" || strings.Contains(to, ":") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), to)); err != nil {
				t.Errorf("%s:%d links to %s, which does not exist", path, l.number, to)
			}
		}
	}
}
