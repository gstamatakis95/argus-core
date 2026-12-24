// Package site holds the public site. Only this test and the program of the live demo are Go.
package site

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// menu is docs/site.json.
type menu struct {
	Groups []struct {
		Pages []struct {
			File string `json:"file"`
		} `json:"pages"`
	} `json:"groups"`
}

// TestEveryGuideIsInTheMenu compares the guides in docs/ with the menu of the site, in both directions.
func TestEveryGuideIsInTheMenu(t *testing.T) {
	data, err := os.ReadFile("../docs/site.json")
	if err != nil {
		t.Fatal(err)
	}
	var m menu
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{"README.md": true}
	for _, g := range m.Groups {
		for _, p := range g.Pages {
			listed[p.File] = true
			if _, err := os.Stat(filepath.Join("../docs", p.File)); err != nil {
				t.Errorf("docs/site.json names %s, which is not in docs/", p.File)
			}
		}
	}
	files, err := filepath.Glob("../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !listed[filepath.Base(f)] {
			t.Errorf("%s is not in docs/site.json, so the site does not show it", filepath.Base(f))
		}
	}
}
