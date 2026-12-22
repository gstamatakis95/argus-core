// Tests of the list of schemas that the migrate command and the grants go by.

package server

import (
	"io/fs"
	"path/filepath"
	"testing"
)

// TestEverySchemaIsMigrated finds every domain's migrations in the source tree and looks each of them up in the list.
func TestEverySchemaIsMigrated(t *testing.T) {
	files, err := filepath.Glob("../internal/*/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("found %d migrations: %v", len(files), err)
	}
	listed := map[string]bool{}
	for _, s := range schemas() {
		for _, f := range s.fs {
			names, err := fs.Glob(f, "*.sql")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				listed[n] = true
			}
		}
	}
	for _, f := range files {
		if !listed[filepath.Base(f)] {
			t.Errorf("schemas() leaves out %s", f)
		}
	}
}
