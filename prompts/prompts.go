// Package prompts holds every text that Argus sends to a language model, one file each. The files are built into the
// program, and an operator can put their own version of any of them in a folder (prompts in argus.yaml), which is read
// when Argus starts. README.md lists them.
package prompts

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// files are the prompts as they are shipped.
//
//go:embed */*.txt
var files embed.FS

// ending is what every prompt file is called after its name.
const ending = ".txt"

// place is a placeholder, which Fill puts a value in.
var place = regexp.MustCompile(`\{[a-z_]+\}`)

// shipped reads the files that are built in, once.
var shipped = sync.OnceValue(func() map[string]string {
	all, err := read(files)
	if err != nil {
		panic(err)
	}
	return all
})

// used are the prompts in use, the shipped ones when nil.
var used atomic.Pointer[map[string]string]

// Text is a prompt by its name, which is its file without the ending, such as ask/answer.
func Text(name string) string {
	all := shipped()
	if own := used.Load(); own != nil {
		all = *own
	}
	s, ok := all[name]
	if !ok {
		panic("no prompt is called " + name)
	}
	return s
}

// Fill is a prompt with values in its placeholders, given as name and value in turn. A value that looks like a
// placeholder itself stays as it is.
func Fill(name string, pairs ...string) string {
	in := slices.Clone(pairs)
	for i := 0; i < len(in); i += 2 {
		in[i] = "{" + in[i] + "}"
	}
	return strings.NewReplacer(in...).Replace(Text(name))
}

// Form is a prompt with its placeholders as they are, to show people where data goes. It is not for a model.
func Form(name string) string { return Text(name) }

// UseFolder takes the prompts in a folder instead of the shipped ones of the same name, and returns their names. The
// folder needs to hold only the prompts that differ. Without a folder the shipped ones are used. A file that is no
// prompt of Argus, an empty one, and one with other placeholders are errors, since its words would never arrive.
func UseFolder(dir string) ([]string, error) {
	if dir == "" {
		used.Store(nil)
		return nil, nil
	}
	if st, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("prompts: %w", err)
	} else if !st.IsDir() {
		return nil, fmt.Errorf("prompts: %s is no folder", dir)
	}
	own, err := read(os.DirFS(dir))
	if err != nil {
		return nil, fmt.Errorf("prompts: %w", err)
	}
	names := slices.Sorted(maps.Keys(own))
	for _, name := range names {
		if err := fits(name, own[name]); err != nil {
			return nil, fmt.Errorf("prompts: %s: %w", filepath.Join(dir, filepath.FromSlash(name)+ending), err)
		}
	}
	all := maps.Clone(shipped())
	maps.Copy(all, own)
	used.Store(&all)
	return names, nil
}

// fits checks an operator's version of a prompt against the shipped one.
func fits(name, text string) error {
	was, ok := shipped()[name]
	if !ok {
		return errors.New("no prompt has this name")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("the file is empty")
	}
	if want, got := places(was), places(text); !slices.Equal(want, got) {
		return fmt.Errorf("it needs the placeholders %v and has %v", want, got)
	}
	return nil
}

// places lists the placeholders of a text, each once.
func places(text string) []string {
	return slices.Compact(slices.Sorted(slices.Values(place.FindAllString(text, -1))))
}

// read reads every prompt of a folder by its name. Line ends at the end of a file are not part of a prompt.
func read(from fs.FS) (map[string]string, error) {
	out := map[string]string{}
	err := fs.WalkDir(from, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ending {
			return err
		}
		b, err := fs.ReadFile(from, p)
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		out[strings.TrimSuffix(p, ending)] = strings.TrimRight(text, "\n")
		return err
	})
	return out, err
}
