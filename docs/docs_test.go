// Tests that every screenshot of the guides can be taken again.

package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryPictureHasAScene fails for a file in img that `make pictures` would leave as it is, so that no
// screenshot of a guide or the README grows old unseen. Those in img/telemetry show Grafana and are taken by hand.
func TestEveryPictureHasAScene(t *testing.T) {
	var scenes strings.Builder
	for _, name := range []string{"take.js", "clusters.js"} {
		b, err := os.ReadFile(filepath.Join("..", "tests", "ui", "pictures", name))
		if err != nil {
			t.Fatal(err)
		}
		scenes.Write(b)
	}
	err := fs.WalkDir(os.DirFS("img"), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(path, "telemetry/") {
			return err
		}
		if !strings.Contains(scenes.String(), `"`+strings.TrimSuffix(path, ".png")+`": `) {
			t.Errorf("img/%s has no scene in tests/ui/pictures/take.js", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
