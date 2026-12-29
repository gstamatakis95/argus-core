// The loaders of the sorted public texts, on a few made-up ones, and a run on them.

package public

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// kept puts a file into a cache of its own for the test.
func kept(t *testing.T, name string, data []byte) {
	t.Helper()
	was := CacheDir
	t.Cleanup(func() { CacheDir = was })
	CacheDir = t.TempDir()
	path := filepath.Join(CacheDir, "subjects", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSubjects sorts questions on five things.
func TestSubjects(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("text,category\n")
	for i := range 40 {
		for k, words := range []string{"card lost stolen block", "transfer arrive pending account",
			"passcode forgot reset login", "refund merchant statement charge", "exchange currency rate foreign"} {
			w := strings.Fields(words)
			fmt.Fprintf(&b, "\"please help, %s and %s, number %d\",%d\n", w[i%4], w[(i+1)%4], i, k)
		}
	}
	kept(t, "questions.csv", b.Bytes())
	o := Options{N: 120, Setting: "questions", Log: func(s string) { t.Log(s) }}
	res, err := RunSubjects(t.Context(), &pipeline.Env{}, shape.Tools{Group: core.TextGroups(nil)}, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := res["headline"].(M)["questions"].(M); got["filed"].(float64) < 0.9 || got["narrow"].(float64) < 0.65 {
		t.Errorf("scores %v", got)
	}
	o.Setting = "poems"
	if _, err := RunSubjects(t.Context(), &pipeline.Env{}, shape.Tools{}, o); err == nil {
		t.Error("there is no set of poems")
	}
}

// TestPosts reads a post without its headers and without what it quotes.
func TestPosts(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	post := "From: someone\nSubject: Re: Orbit\n\nAnn writes:\n> Is it high?\nYes, caf\xe9 high.\n"
	if err := w.WriteHeader(&tar.Header{Name: "train/sci.space/1", Size: int64(len(post)), Mode: 0o600}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(post)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	kept(t, "newsgroups.tar", b.Bytes())
	got, err := loadNewsgroups(t.Context())
	if err != nil || len(got) != 1 || got[0] != (Sorted{Title: "Orbit", Body: "Yes, café high.\n", Broad: "sci",
		Narrow: "sci.space"}) {
		t.Errorf("got %+v, %v", got, err)
	}
}
