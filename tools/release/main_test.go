// Tests of the release files: the notes of a version, the licences of the binary, and archives that come out the same.

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestNotesOf finds a version's section and refuses one that is not there.
func TestNotesOf(t *testing.T) {
	const changes = "# Changelog\n\n## v0.3.0-rc.1\n\nTry it.\n\n## v0.3.0 (2027-01-01)\n\nFirst.\n\n" +
		"### Upgrading\n\n" +
		"More.\n\n## v0.2.0\n\nOld.\n"
	if got, err := notesOf(changes, "v0.3.0"); err != nil || got != "First.\n\n### Upgrading\n\nMore.\n" {
		t.Errorf("%q %v", got, err)
	}
	for _, version := range []string{"v0.3", "v0.2.0"} {
		if got, err := notesOf(changes, version); err == nil {
			t.Errorf("%s has the notes %q", version, got)
		}
	}
}

// TestLicences checks that everything of others in the binary comes with its licence.
func TestLicences(t *testing.T) {
	t.Chdir("../..")
	text, err := licences(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SIL OPEN FONT LICENSE", "Preact", "EDM Council", "The Go Authors",
		"github.com/jackc/pgx/v5 v", "go.yaml.in/yaml/v3 v"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("%s is missing", want)
		}
	}
}

// TestPack reads an archive back and makes it twice.
func TestPack(t *testing.T) {
	files, at := []file{{"argus", 0o755, []byte("program")}}, time.Unix(1_800_000_000, 0)
	one, err := pack("argus_1", at, files)
	if err != nil {
		t.Fatal(err)
	}
	if two, err := pack("argus_1", at, files); err != nil || !bytes.Equal(one, two) {
		t.Errorf("the second archive is another one, %v", err)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(one))
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(unzipped)
	h, err := r.Next()
	if err != nil || h.Name != "argus_1/argus" || h.Mode != 0o755 {
		t.Fatalf("%+v %v", h, err)
	}
	if data, err := io.ReadAll(r); err != nil || string(data) != "program" {
		t.Errorf("%q %v", data, err)
	}
}

// TestSameGo runs only with the Go that go.mod names.
func TestSameGo(t *testing.T) {
	if err := sameGo("go1.0"); err == nil || !strings.Contains(err.Error(), "make release") {
		t.Errorf("another Go: %v", err)
	}
	want, err := output(nil, "go", "list", "-m", "-f", "{{.GoVersion}}")
	if err != nil {
		t.Fatal(err)
	}
	if err := sameGo("go" + want); err != nil {
		t.Error(err)
	}
}

// TestLicenceOfGo finds the licence where Go's own archives have it and where Homebrew has it.
func TestLicenceOfGo(t *testing.T) {
	above := t.TempDir()
	root := filepath.Join(above, "libexec")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{above, root} {
		want := filepath.Join(dir, "LICENSE")
		if err := os.WriteFile(want, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := licenceOfGo(root); got != want {
			t.Errorf("found %s, not %s", got, want)
		}
	}
}
