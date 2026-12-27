// Reading a folder of the machine that Argus runs on. Whoever may add sources can ask for it, so only the folders that
// the operator named can be read, and what lies below them. A link that leads out of such a folder is not followed.

package ingest

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
)

// within opens the named folder that a path lies in, and returns the rest of the path below it.
func (g *Ingest) within(path string) (*os.Root, string, error) {
	abs, err := filepath.Abs(path)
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
			return nil, "", invalid("cannot read the folder: %v", err)
		}
		return root, filepath.ToSlash(rel), nil
	}
	return nil, "", invalid("this folder cannot be read: it is in none of the sync_folders of argus.yaml")
}

// SyncDirectory stores every file under a folder that can be read, in path order. It returns the ids of the documents,
// and a line for each file that failed. The reference of a file is its path below the folder that the operator named.
func (g *Ingest) SyncDirectory(ctx context.Context, path string) (ids, failed []string, err error) {
	root, below, err := g.within(path)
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
		return nil, nil, invalid("cannot read the folder: %v", err)
	}
	ids, failed = []string{}, []string{}
	for _, name := range names {
		id, why, err := g.syncFile(ctx, root, name)
		switch {
		case err != nil:
			return ids, failed, err
		case why != nil:
			failed = append(failed, name+": "+short(why))
		default:
			ids = append(ids, id)
		}
	}
	return ids, failed, nil
}

// syncFile stores one file. why is the reason when the file itself is at fault, and err stops the whole folder.
func (g *Ingest) syncFile(ctx context.Context, root *os.Root, name string) (id string, why, err error) {
	data, err := root.ReadFile(filepath.FromSlash(name))
	if err != nil {
		return "", err, nil
	}
	raw, err := parse.Bytes(ctx, filepath.Base(name), data, name)
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if err != nil {
		return "", err, nil
	}
	id, err = g.Ingest(ctx, raw)
	if permanent(err) {
		return "", err, nil
	}
	return id, nil, err
}
