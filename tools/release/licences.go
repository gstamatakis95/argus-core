// The licences of what is built into the binary: Go, the modules it uses, and the parts of others in this repository.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ownParts are the notices of what this repository holds of others and builds in: the workbench's library and font,
// and the vocabularies.
var ownParts = []string{"workbench/app/vendor/LICENSES.txt", "workbench/app/fonts/OFL-IBMPlexSans.txt",
	"internal/align/data/NOTICE.md"}

// legal is what files with a licence, or with what a licence asks to pass on, are called.
var legal = regexp.MustCompile(`(?i)^(licen[sc]e|notice|copying|patents|attrib)`)

// module is a Go module in the binary, as `go list` describes it.
type module struct {
	Path, Version, Dir string
	Main               bool
}

// pkg is a package in the binary.
type pkg struct {
	Dir    string
	Module *module
}

// licences are the texts for a binary built with this environment. A module without one is an error.
func licences(env []string) ([]byte, error) {
	out := bytes.NewBufferString("The argus binary contains the following works of others, each under " +
		"its own licence.\n")
	for _, path := range ownParts {
		if err := quote(out, path, path); err != nil {
			return nil, err
		}
	}
	root, err := output(env, "go", "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	if err := quote(out, "Go, its standard library and runtime", licenceOfGo(root)); err != nil {
		return nil, err
	}
	listed, err := output(env, "go", "list", "-deps", "-json=Dir,Module", "./cmd/argus")
	if err != nil {
		return nil, err
	}
	of, err := byModule(strings.NewReader(listed))
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(of))
	for name := range of {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if len(of[name]) == 0 {
			return nil, fmt.Errorf("%s has no licence file", name)
		}
		for _, path := range of[name] {
			if err := quote(out, name+", "+filepath.Base(path), path); err != nil {
				return nil, err
			}
		}
	}
	return out.Bytes(), nil
}

// byModule finds the licence files of each module in a list of packages, without the main one.
func byModule(listed io.Reader) (map[string][]string, error) {
	of := map[string][]string{}
	for d := json.NewDecoder(listed); ; {
		var p pkg
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			return of, nil
		} else if err != nil {
			return nil, err
		}
		if p.Module == nil || p.Module.Main {
			continue
		}
		name := p.Module.Path + " " + p.Module.Version
		found, err := above(p.Dir, p.Module.Dir)
		if err != nil {
			return nil, err
		}
		for _, path := range found {
			if !slices.Contains(of[name], path) {
				of[name] = append(of[name], path)
			}
		}
		slices.Sort(of[name])
	}
}

// above are the licence files in a package's folder and in each folder above it, up to its module's. Code that a
// module took from others often lies in a folder with a licence of its own.
func above(dir, top string) ([]string, error) {
	var found []string
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() && legal.MatchString(e.Name()) && filepath.Ext(e.Name()) != ".go" {
				found = append(found, filepath.Join(dir, e.Name()))
			}
		}
		if dir == top || dir == filepath.Dir(dir) {
			return found, nil
		}
		dir = filepath.Dir(dir)
	}
}

// licenceOfGo is the file with the licence of a Go. Homebrew keeps it one folder above the rest.
func licenceOfGo(root string) string {
	file := filepath.Join(root, "LICENSE")
	if _, err := os.Stat(file); err != nil {
		return filepath.Join(filepath.Dir(root), "LICENSE")
	}
	return file
}

// quote adds a file under a title.
func quote(out *bytes.Buffer, title, path string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\n%s\n%s\n\n%s\n", strings.Repeat("=", 80), title, bytes.TrimSpace(text))
	return nil
}
