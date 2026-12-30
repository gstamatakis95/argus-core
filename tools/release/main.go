// Command release builds the files of a GitHub release on any machine: the argus binary for Linux and macOS with the
// licences of everything inside it, the checksums, and the notes of the version from CHANGELOG.md. It publishes
// nothing. A commit gives the same files on every machine, so it runs only with the Go version that go.mod names.
//
//	make release VERSION=v0.3.0
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// target is a system that a binary is built for.
type target struct{ os, arch string }

// targets are the systems with a binary of their own.
var targets = []target{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"}}

// versions is what a version looks like, with v0.3.0-rc.1 for one to try before.
var versions = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// plain are the settings of Go that change a binary, at their defaults, whatever the machine has set.
var plain = []string{"CGO_ENABLED=0", "GOFLAGS=", "GOEXPERIMENT=", "GOAMD64=v1", "GOARM64=v8.0"}

// main builds the files.
func main() {
	version := flag.String("version", "", "the version to build, such as v0.3.0")
	out := flag.String("out", "dist", "folder to write to")
	flag.Parse()
	log.SetFlags(0)
	if err := release(*version, *out); err != nil {
		log.Fatal("release: ", err)
	}
}

// release checks that the version can be built from what is committed, then writes its files.
func release(version, out string) error {
	if !versions.MatchString(version) {
		return fmt.Errorf("%q is no version, write it like v0.3.0", version)
	}
	if err := sameGo(runtime.Version()); err != nil {
		return err
	}
	at, err := committed(version)
	if err != nil {
		return err
	}
	changes, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		return err
	}
	notes, err := notesOf(string(changes), version)
	if err != nil {
		return err
	}
	dir := filepath.Join(out, version)
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o750)); err != nil {
		return err
	}
	var sums strings.Builder
	for _, t := range targets {
		name := fmt.Sprintf("argus_%s_%s_%s", strings.TrimPrefix(version, "v"), t.os, t.arch)
		packed, err := build(t, version, name, at)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", t.os, t.arch, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".tar.gz"), packed, 0o600); err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%x  %s.tar.gz\n", sha256.Sum256(packed), name)
	}
	fmt.Print(sums.String())
	return errors.Join(os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(sums.String()), 0o600),
		os.WriteFile(dir+".md", []byte(notes), 0o600))
}

// sameGo refuses a Go that is not the one go.mod names, because another one builds and packs other bytes.
func sameGo(running string) error {
	want, err := output(nil, "go", "list", "-m", "-f", "{{.GoVersion}}")
	if err == nil && running != "go"+want {
		err = fmt.Errorf("this is %s and go.mod names go%s, start it with make release", running, want)
	}
	return err
}

// committed is when the commit was made that is checked out. Nothing may be changed since, and a tag that is already
// there must name this commit.
func committed(version string) (time.Time, error) {
	changed, err := output(nil, "git", "status", "--porcelain")
	if err != nil {
		return time.Time{}, err
	}
	if changed != "" {
		return time.Time{}, fmt.Errorf("commit or remove these changes first:\n%s", changed)
	}
	head, err := output(nil, "git", "show", "-s", "--format=%H %ct", "HEAD")
	if err != nil {
		return time.Time{}, err
	}
	commit, seconds, _ := strings.Cut(head, " ")
	if tagged, err := output(nil, "git", "rev-list", "-n1", "refs/tags/"+version); err == nil && tagged != commit {
		return time.Time{}, fmt.Errorf("the tag %s names %s, and %s is checked out", version, tagged, commit)
	}
	at, err := strconv.ParseInt(seconds, 10, 64)
	return time.Unix(at, 0).UTC(), err
}

// build makes the archive for one system: the binary, the licence of Argus and those of everything built into it. The
// binary does not record the state of git, which differs from clone to clone with the tags that it has.
func build(t target, version, name string, at time.Time) ([]byte, error) {
	env := append(slices.Clone(plain), "GOOS="+t.os, "GOARCH="+t.arch)
	tmp, err := os.MkdirTemp("", "argus-release")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	binary := filepath.Join(tmp, "argus")
	if _, err := output(env, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags",
		"-s -w -X main.version="+version, "-o", binary, "./cmd/argus"); err != nil {
		return nil, err
	}
	if t.os == runtime.GOOS && t.arch == runtime.GOARCH {
		if says, err := output(nil, binary, "version"); err != nil || says != version {
			return nil, fmt.Errorf("the binary says it is %q: %w", says, err)
		}
	}
	program, err := os.ReadFile(binary)
	if err != nil {
		return nil, err
	}
	own, err := os.ReadFile("LICENSE")
	if err != nil {
		return nil, err
	}
	others, err := licences(env)
	if err != nil {
		return nil, err
	}
	return pack(name, at, []file{{"argus", 0o755, program}, {"LICENSE", 0o644, own},
		{"THIRD_PARTY_LICENSES.txt", 0o644, others}})
}

// upgrading is the heading of the part that every version needs: what a person has to do, and whether there is a way
// back.
const upgrading = "### Upgrading\n"

// notesOf is what the changelog says of a version, without its heading.
func notesOf(changes, version string) (string, error) {
	for section := range strings.SplitSeq("\n"+changes, "\n## ") {
		title, text, _ := strings.Cut(section, "\n")
		if name, _, _ := strings.Cut(title, " "); name == version {
			if !strings.Contains(text, upgrading) {
				return "", fmt.Errorf("the section %s of CHANGELOG.md has no part Upgrading", version)
			}
			return strings.TrimSpace(text) + "\n", nil
		}
	}
	return "", fmt.Errorf("CHANGELOG.md has no section %s", version)
}

// output runs a command, with more in its environment, and returns what it prints.
func output(env []string, name string, args ...string) (string, error) {
	//nolint:gosec // the commands are the ones above, git and go
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		err = fmt.Errorf("%s %s: %w\n%s", name, args[0], err, failed.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}

// The archive of a release.

// file is a file in an archive.
type file struct {
	name string
	mode int64
	data []byte
}

// pack puts files into a folder of a .tar.gz. The same files at the same time give the same bytes.
func pack(folder string, at time.Time, files []file) ([]byte, error) {
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	w := tar.NewWriter(zipped)
	for _, f := range files {
		if err := w.WriteHeader(&tar.Header{Name: folder + "/" + f.name, Mode: f.mode, Size: int64(len(f.data)),
			ModTime: at, Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	err := errors.Join(w.Close(), zipped.Close())
	return out.Bytes(), err
}

// The licences of what is built into the binary: Go, the modules it uses, and the parts of others in this repository.

// ownParts are the notices of what this repository holds of others and builds in: the workbench's library and font,
// and the vocabularies.
var ownParts = []string{"workbench/app/vendor/LICENSES.txt", "workbench/app/fonts/OFL-IBMPlexSans.txt",
	"internal/ontology/align/data/NOTICE.md"}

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
