// Command release builds the files of a GitHub release on any machine: the argus binary for Linux and macOS with the
// licences of everything inside it, the checksums, and the notes of the version from CHANGELOG.md. It publishes
// nothing. The same commit and the same Go give the same files.
//
//	go run ./tools/release -version v0.3.0
package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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

// build makes the archive for one system: the binary, the licence of Argus and those of everything built into it.
func build(t target, version, name string, at time.Time) ([]byte, error) {
	env := []string{"CGO_ENABLED=0", "GOOS=" + t.os, "GOARCH=" + t.arch}
	tmp, err := os.MkdirTemp("", "argus-release")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	binary := filepath.Join(tmp, "argus")
	if _, err := output(env, "go", "build", "-trimpath", "-ldflags", "-s -w -X main.version="+version, "-o", binary,
		"./cmd/argus"); err != nil {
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

// notesOf is what the changelog says of a version, without its heading.
func notesOf(changes, version string) (string, error) {
	for section := range strings.SplitSeq("\n"+changes, "\n## ") {
		title, text, _ := strings.Cut(section, "\n")
		if name, _, _ := strings.Cut(title, " "); name == version {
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
