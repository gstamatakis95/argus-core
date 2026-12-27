// The check of the pages: every diagram is shown somewhere, and each time in both of its shapes.

package draw

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Embed is how a page shows a diagram. A page column narrower than about 750 pixels gets the phone version.
// The fields are the folder of the pictures, the name of the diagram, and the text for people who do not see it.
// The two tags at the start share a line because GitHub then sets the picture as a paragraph, with space around it.
const Embed = `<picture><source media="(max-width: 1199px)" srcset="%[1]s/%[2]s-phone.svg">
<img src="%[1]s/%[2]s.svg" alt="%[3]s"></picture>`

// plainImage matches a Markdown image that shows an SVG, htmlImage one inside a picture element, and loneImage one in
// HTML with nothing around it.
var (
	plainImage = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]*)/([\w-]+)\.svg\)`)
	htmlImage  = regexp.MustCompile(`(?s)<picture>.*?<img src="([^"]*)/([\w-]+)\.svg" alt="([^"]*)">\s*</picture>`)
	loneImage  = regexp.MustCompile(`(?m)^<img src="[^"]*/([\w-]+)\.svg"[^>]*>$`)
)

// shown reads every guide and Markdown file under root and says which diagrams are missing or shown in one shape only.
// Archives are left alone.
func (b Book) shown(root string) []string {
	var problems []string
	seen := map[string]bool{}
	files := os.DirFS(root)
	err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains([]string{"archive", "node_modules", ".git"}, d.Name()) {
			return filepath.SkipDir
		}
		if ext := filepath.Ext(path); ext != ".md" && ext != ".html" {
			return nil
		}
		text, err := fs.ReadFile(files, path)
		if err == nil {
			problems = append(problems, b.page(path, string(text), seen)...)
		}
		return err
	})
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		if !seen[name] {
			problems = append(problems, name+" is shown on no page")
		}
	}
	return problems
}

// page checks the diagrams of one file and marks them as seen.
func (b Book) page(path, text string, seen map[string]bool) []string {
	var problems []string
	for _, m := range plainImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[3]]; ok {
			seen[m[3]] = true
			problems = append(problems, fmt.Sprintf("%s: show %s like this:\n"+Embed, path, m[3], m[2], m[3], m[1]))
		}
	}
	for _, m := range loneImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[1]]; ok {
			seen[m[1]] = true
			problems = append(problems, fmt.Sprintf("%s: show %s in a picture element, in both shapes", path, m[1]))
		}
	}
	for _, m := range htmlImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[2]]; !ok {
			continue
		}
		seen[m[2]] = true
		if want := fmt.Sprintf(Embed, m[1], m[2], m[3]); !strings.HasSuffix(m[0], want) {
			problems = append(problems, fmt.Sprintf("%s: show %s like this:\n%s", path, m[2], want))
		}
	}
	return problems
}
