// Tests of the files that make the tables: every one is used, and none changes once it is on main.

package core

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// addFiles adds the files that are not in the list yet: go test ./internal/core -run TestFilesStay -args -add
var addFiles = flag.Bool("add", false, "add new migrations to testdata/migrations.sum")

// migrationFiles finds the files in the source tree, without those that only a database of v0.3.0 needs.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("..", func(path string, _ fs.DirEntry, err error) error {
		if filepath.Base(filepath.Dir(path)) == "migrations" && filepath.Ext(path) == ".sql" &&
			filepath.Base(path) != "upgrade.sql" {
			out = append(out, filepath.ToSlash(path))
		}
		return err
	})
	if err != nil || len(out) < 20 {
		t.Fatalf("found %d files: %v", len(out), err)
	}
	return out
}

// TestEveryFileIsUsed looks for each file in the parts.
func TestEveryFileIsUsed(t *testing.T) {
	used := map[string]bool{}
	for _, p := range Parts() {
		for _, f := range p.Files {
			names, err := fs.Glob(f, "*.sql")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				used[n] = true
			}
		}
	}
	for _, f := range migrationFiles(t) {
		if !used[filepath.Base(f)] {
			t.Errorf("Parts() leaves out %s", f)
		}
	}
}

// TestFilesStay compares every file with what it was when it was added. A database notes that a file ran and never runs
// it again, so a change of the file would reach new databases only.
func TestFilesStay(t *testing.T) {
	const list = "testdata/migrations.sum"
	b, err := os.ReadFile(list)
	if err != nil && !*addFiles {
		t.Fatal(err)
	}
	was := map[string]string{}
	for line := range strings.Lines(string(b)) {
		sum, path, _ := strings.Cut(strings.TrimSpace(line), "  ")
		was[path] = sum
	}
	for _, file := range migrationFiles(t) {
		text, err := os.ReadFile(file) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		path := strings.TrimPrefix(file, "../")
		sum := fmt.Sprintf("%x", sha256.Sum256(text))
		switch old := was[path]; {
		case old == "" && *addFiles:
			b = fmt.Appendf(b, "%s  %s\n", sum, path)
		case old == "":
			t.Errorf("%s is new. Add it with: go test ./internal/core -run TestFilesStay -args -add", path)
		case old != sum:
			t.Errorf("%s was changed. Databases have run it already, so put the change into a new file", path)
		}
		delete(was, path)
	}
	for path := range was {
		t.Errorf("%s is gone, and databases of earlier versions need it", path)
	}
	if *addFiles && !t.Failed() {
		lines := slices.Sorted(strings.Lines(string(b)))
		slices.SortStableFunc(lines, func(a, b string) int { return strings.Compare(a[66:], b[66:]) })
		if err := os.WriteFile(list, []byte(strings.Join(lines, "")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
