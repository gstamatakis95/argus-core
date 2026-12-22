// The command line shared by both repositories: write every diagram, or check that the committed ones are current.

package draw

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Book is a set of diagrams by file name, without the .svg.
type Book map[string]func() *Canvas

// Main writes the book into dir. With -check it writes nothing and fails when a committed file is out of date or
// belongs to no diagram.
func (b Book) Main(dir string) {
	check := flag.Bool("check", false, "fail when a committed diagram is out of date, and write nothing")
	flag.Parse()
	problems := b.run(dir, *check)
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	fmt.Printf("%d diagrams in %s\n", len(b), dir)
}

// run renders each diagram and writes or compares it. It returns what went wrong.
func (b Book) run(dir string, check bool) []string {
	var problems []string
	names := make([]string, 0, len(b))
	for name := range b {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(dir, name+".svg")
		svg, err := b[name]().Render()
		if err == nil {
			err = save(path, svg, check)
		}
		if err != nil {
			problems = append(problems, name+": "+strings.ReplaceAll(err.Error(), "\n", "\n  "))
		}
	}
	return append(problems, b.strays(dir)...)
}

// save writes the file, or in a check compares it with what is there.
func save(path string, svg []byte, check bool) error {
	if !check {
		return os.WriteFile(path, svg, 0o600)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(old, svg) {
		return fmt.Errorf("%s is out of date, run `go run ./tools/diagrams`", path)
	}
	return nil
}

// strays lists SVG files in dir that no diagram writes.
func (b Book) strays(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.svg"))
	var out []string
	for _, f := range files {
		if _, ok := b[strings.TrimSuffix(filepath.Base(f), ".svg")]; !ok {
			out = append(out, f+" belongs to no diagram, delete it")
		}
	}
	return out
}
