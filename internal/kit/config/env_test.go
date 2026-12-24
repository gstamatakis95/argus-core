// Tests that every setting the Go code reads is listed in docs/configuration.md, and how a list of entries is read.

package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// readRe finds settings read through this package.
var readRe = regexp.MustCompile(`config\.(?:Get|Int|Float|Bool|Duration|Words)\("([A-Z0-9_]+)"`)

// TestEverySettingIsDocumented scans the Go sources for settings and looks each one up in the docs.
func TestEverySettingIsDocumented(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	doc, err := os.ReadFile(filepath.Join(root, "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{"TEST_DATABASE_URL": true}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		generated := strings.Contains(p, "gen"+string(os.PathSeparator))
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || generated {
			return err
		}
		src, err := os.ReadFile(p)
		for _, m := range readRe.FindAllSubmatch(src, -1) {
			names[string(m[1])] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for n := range names {
		want := "`ARGUS_" + n + "`"
		if strings.HasSuffix(n, "_") {
			want = "`ARGUS_" + n + "<"
		}
		if !strings.Contains(string(doc), want) {
			t.Errorf("ARGUS_%s is read but not listed in docs/configuration.md", n)
		}
	}
}

// TestEntries reads the form with spaces and the one of earlier versions.
func TestEntries(t *testing.T) {
	for _, s := range []string{"a=1,2 b=3", " a=1,2\n b=3 ", "a=1,2;b=3"} {
		if got := Entries(s); !slices.Equal(got, []string{"a=1,2", "b=3"}) {
			t.Errorf("%q reads as %q", s, got)
		}
	}
}
