// Tests of reading a folder: which folders may be read, and that no file takes the place of another or stops the rest.

package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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

// TestSourceOfAnOlderVersionIsTakenOver: a file that was stored under its name only keeps its document and gets its
// path as the reference, unless several files have that name.
func TestSourceOfAnOlderVersionIsTakenOver(t *testing.T) {
	e := open(t)
	const before, plan = "# Plan\n\nAcme is on Scale.\n", "# Plan\n\nAcme is on Summit.\n"
	const notes = "# Notes\n\nBy Dana.\n"
	stored := func(name, text string) string {
		return must(e.g.Ingest(e.ctx, must(parse.Bytes(e.ctx, name, []byte(text), ""))))
	}
	first, second, shared := stored("plan.md", before), stored("plan.md", plan), stored("readme.md", notes)
	dir := folder(t, map[string][]byte{"acme/plan.md": []byte(plan), "acme/readme.md": []byte(notes),
		"globex/readme.md": []byte(notes)})
	e.g.o.Folders = []string{dir}
	ids, failed, err := e.g.SyncDirectory(e.ctx, filepath.Join(dir, "acme"))
	if err != nil || len(failed) != 0 || len(ids) != 2 || ids[0] != second || ids[1] == shared {
		t.Fatalf("documents %v, failed %v, error %v, want %s first and not %s", ids, failed, err, second, shared)
	}
	for id, want := range map[string]string{first: "acme/plan.md", second: "acme/plan.md", shared: "readme.md",
		ids[1]: "acme/readme.md"} {
		if got := store.Str(must(e.g.st.Get(e.ctx, docTable, id)), "source_ref"); got != want {
			t.Errorf("the reference of a document is %s, want %s", got, want)
		}
	}
	events := must(e.g.st.Rows(e.ctx, eventTable, store.Query{Where: expr.Eq("source_ref", "acme/plan.md")}))
	if len(events) != 1 || store.Str(events[0], "doc_id") != second || store.Str(events[0], "kind") != documents.Timed {
		t.Errorf("the feed says %v", events)
	}
	again, _, err := e.g.SyncDirectory(e.ctx, filepath.Join(dir, "acme"))
	if err != nil || !slices.Equal(again, ids) {
		t.Errorf("the next reading gave %v, error %v", again, err)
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
	if _, _, err := e.g.SyncDirectory(e.ctx, named); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("a folder that nobody named was read: %v", err)
	}
	e.g.o.Folders = []string{named}
	for _, path := range []string{other, "/", filepath.Join(named, ".."), filepath.Join(named, "link"), named + "x"} {
		if ids, _, err := e.g.SyncDirectory(e.ctx, path); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s was read: %v %v", path, ids, err)
		}
	}
	ids, failed, err := e.g.SyncDirectory(e.ctx, named)
	if err != nil || len(ids) != 1 || len(failed) != 1 || !strings.HasPrefix(failed[0], "z.md: ") {
		t.Errorf("documents %v, failed %v, error %v", ids, failed, err)
	}
}
