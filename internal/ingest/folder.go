// Reading a folder of the machine that Argus runs on. Whoever may add sources can ask for it, so only the folders that
// the operator named can be read, and what lies below them. A link that leads out of such a folder is not followed.

package ingest

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// within opens the named folder that a path lies in, and returns the rest of the path below it.
func (g *Ingest) within(dir string) (*os.Root, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	for _, f := range g.o.Folders {
		base, err := filepath.Abs(f)
		if err != nil {
			return nil, "", err
		}
		rel, err := filepath.Rel(base, abs)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return nil, "", fault.Invalid("cannot read the folder: %v", err)
		}
		return root, filepath.ToSlash(rel), nil
	}
	return nil, "", fault.Invalid("this folder cannot be read: it is in none of the sync_folders of argus.yaml")
}

// SyncDirectory stores every file under a folder that can be read, in path order. It returns the ids of the documents,
// and a line for each file that failed. The reference of a file is its path below the folder that the operator named.
func (g *Ingest) SyncDirectory(ctx context.Context, dir string) (ids, failed []string, err error) {
	root, below, err := g.within(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	var names []string
	err = fs.WalkDir(root.FS(), below, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && parse.KindOf(d.Name()) != "" {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		return nil, nil, fault.Invalid("cannot read the folder: %v", err)
	}
	ids, failed = []string{}, []string{}
	named := sync.OnceValue(func() map[string]int { return countNames(root) })
	for _, name := range names {
		stored, why, err := g.syncFile(ctx, root, name, named)
		switch {
		case err != nil:
			return ids, failed, err
		case why != nil:
			failed = append(failed, name+": "+short(why))
		default:
			ids = append(ids, stored...)
		}
	}
	return ids, failed, nil
}

// countNames counts the files of each name in a folder and everything below it. What cannot be opened is left out.
func countNames(root *os.Root) map[string]int {
	out := map[string]int{}
	_ = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[d.Name()]++
		}
		return nil
	})
	return out
}

// syncFile stores one file, which is several documents when it has several records. why is the reason when the file
// itself is at fault, and err stops the whole folder. named counts the files of each name in the folder.
func (g *Ingest) syncFile(ctx context.Context, root *os.Root, name string, named func() map[string]int) (ids []string,
	why, err error) {
	data, err := root.ReadFile(filepath.FromSlash(name))
	if err != nil {
		return nil, err, nil
	}
	raws, err := parse.All(ctx, filepath.Base(name), data, name)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, err, nil
	}
	defer g.changed(ctx)
	for _, raw := range raws {
		if err := g.takeOver(ctx, raw, named); err != nil {
			return nil, nil, err
		}
		id, err := g.put(ctx, raw)
		if Permanent(err) {
			return nil, err, nil
		}
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil, nil
}

// takeOver gives a source its new reference when it was stored under the name of its file only, as every file was
// before December 2026. Else the file would count twice. It does so only when a single file of the folder has that
// name, because the source could be any of several.
func (g *Ingest) takeOver(ctx context.Context, raw parse.RawDoc, named func() map[string]int) error {
	old := path.Base(raw.SourceRef)
	if old == raw.SourceRef {
		return nil
	}
	if doc, err := g.stale(ctx, raw, old); err != nil || doc == nil || named()[old] != 1 {
		return err
	}
	return g.alone(ctx, old, true, func(ctx context.Context) error {
		return g.st.Exclusive(ctx, sourceLock(raw.SourceRef), func(ctx context.Context) error {
			doc, err := g.stale(ctx, raw, old)
			if err != nil || doc == nil {
				return err
			}
			return g.rename(ctx, store.Str(doc, "id"), old, raw.SourceRef)
		})
	})
}

// stale is the newest document under the old reference of a file, nil when there is none or when the file has a source
// under its own reference.
func (g *Ingest) stale(ctx context.Context, raw parse.RawDoc, old string) (store.Row, error) {
	if own, err := g.latest(ctx, raw.SourceRef); err != nil || own != nil {
		return nil, err
	}
	doc, err := g.latest(ctx, old)
	if err != nil || store.Str(doc, "source_type") != raw.SourceType {
		return nil, err
	}
	return doc, nil
}

// rename changes the reference of a source in all of its revisions and in what cancels it, and tells the feed. docID is
// its newest document.
func (g *Ingest) rename(ctx context.Context, docID, old, ref string) error {
	if _, err := g.st.Update(ctx, docTable, expr.Eq("source_ref", old), "", store.Row{"source_ref": ref}); err != nil {
		return err
	}
	for _, col := range []string{"source_ref", "target_ref"} {
		if _, err := g.st.Update(ctx, cancelTable, expr.Eq(col, old), "", store.Row{col: ref}); err != nil {
			return err
		}
	}
	_, err := g.st.Insert(ctx, eventTable, event(ctx, documents.Timed, docID, ref, "", false))
	return err
}
