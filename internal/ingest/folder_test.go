// Tests of reading a folder: which folders may be read, and that no file takes the place of another or stops the rest.

package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// folder makes a folder with files, by their path below it.
func folder(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestFilesOfOneNameStayApart syncs two files of the same name beside a broken one. Both are current, the broken one is
// named, and reading only a part of the folder gives the same sources.
func TestFilesOfOneNameStayApart(t *testing.T) {
	e := open(t)
	dir := folder(t, map[string][]byte{"acme/readme.md": []byte("# Notes\n\nThe customer is Acme.\n"),
		"globex/readme.md": []byte("# Notes\n\nThe customer is Globex.\n"), "broken.pdf": []byte("nope")})
	e.g.o.Folders = []string{dir}
	ids, failed, err := e.g.SyncDirectory(e.ctx, dir)
	if err != nil || len(ids) != 2 || len(failed) != 1 || !strings.HasPrefix(failed[0], "broken.pdf: ") {
		t.Fatalf("documents %v, failed %v, error %v", ids, failed, err)
	}
	var refs []string
	for _, id := range ids {
		d := must(e.g.st.Get(e.ctx, docTable, id))
		if store.Str(d, "status") == superseded {
			t.Errorf("%v was replaced", d["source_ref"])
		}
		refs = append(refs, store.Str(d, "source_ref"))
	}
	if !slices.Equal(refs, []string{"acme/readme.md", "globex/readme.md"}) {
		t.Errorf("references %v", refs)
	}
	again, _, err := e.g.SyncDirectory(e.ctx, filepath.Join(dir, "globex"))
	if err != nil || !slices.Equal(again, ids[1:]) {
		t.Errorf("a part of the folder gave %v, error %v", again, err)
	}
}

// TestOnlyNamedFoldersAreRead refuses every folder until the operator names it, and what a link in it leads to.
func TestOnlyNamedFoldersAreRead(t *testing.T) {
	e := open(t)
	note := map[string][]byte{"note.md": []byte("The code is 1234.\n")}
	named, other := folder(t, note), folder(t, note)
	if err := os.Symlink(other, filepath.Join(named, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "note.md"), filepath.Join(named, "z.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.g.SyncDirectory(e.ctx, named); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a folder that nobody named was read: %v", err)
	}
	e.g.o.Folders = []string{named}
	for _, path := range []string{other, "/", filepath.Join(named, ".."), filepath.Join(named, "link"), named + "x"} {
		if ids, _, err := e.g.SyncDirectory(e.ctx, path); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s was read: %v %v", path, ids, err)
		}
	}
	ids, failed, err := e.g.SyncDirectory(e.ctx, named)
	if err != nil || len(ids) != 1 || len(failed) != 1 || !strings.HasPrefix(failed[0], "z.md: ") {
		t.Errorf("documents %v, failed %v, error %v", ids, failed, err)
	}
}
