// The command line shared by both repositories: write every diagram, or check that the committed ones are current.

package draw

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// phoneSuffix ends the file name of the phone version of a diagram.
const phoneSuffix = "-phone"

// Diagram is one picture in its two shapes: Wide for a page on a computer and Phone for a narrow one.
type Diagram struct {
	Wide  func() *Canvas
	Phone func(*Phone)
}

// Book is a set of diagrams by file name, without the .svg.
type Book map[string]Diagram

// Main writes the book into dir and checks that the Markdown files under docs show each diagram in both shapes. With
// -check it writes nothing and fails when a committed file is out of date or belongs to no diagram.
func (b Book) Main(dir, docs string) {
	check := flag.Bool("check", false, "fail when a committed diagram is out of date, and write nothing")
	flag.Parse()
	problems := append(b.run(dir, *check), b.shown(docs)...)
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	fmt.Printf("%d diagrams in %s, each for a wide page and for a phone\n", len(b), dir)
}

// run renders each diagram and writes or compares its files. It returns what went wrong.
func (b Book) run(dir string, check bool) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(b)) {
		wide, phone, err := b[name].render()
		if err == nil {
			err = save(filepath.Join(dir, name+".svg"), wide, check)
		}
		if err == nil {
			err = save(filepath.Join(dir, name+phoneSuffix+".svg"), phone, check)
		}
		if err != nil {
			problems = append(problems, name+": "+strings.ReplaceAll(err.Error(), "\n", "\n  "))
		}
	}
	return append(problems, b.strays(dir)...)
}

// render draws both shapes. The phone version has to say everything the wide one does.
func (d Diagram) render() (wide, phone []byte, err error) {
	w := d.Wide()
	p := newPhone(w.title)
	d.Phone(p)
	column := p.done()
	for _, word := range w.missingFrom(column) {
		w.fail("the phone version leaves out the word %q", word)
	}
	if wide, err = w.Render(); err != nil {
		return nil, nil, err
	}
	if phone, err = column.Render(); err != nil {
		return nil, nil, fmt.Errorf("on a phone: %w", err)
	}
	return wide, phone, nil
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
		name := strings.TrimSuffix(filepath.Base(f), ".svg")
		if _, ok := b[strings.TrimSuffix(name, phoneSuffix)]; !ok {
			out = append(out, f+" belongs to no diagram, delete it")
		}
	}
	return out
}
