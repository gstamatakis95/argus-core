// Tests of the guides for agents: the lists name every guide, every link in them leads to Markdown, and a browser still
// gets pages.

package guides

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
)

// linked matches a link in Markdown.
var linked = regexp.MustCompile(`\]\((/docs/[^)#]+)(?:#[^)]*)?\)`)

// TestAgentsReadMarkdown follows the links of llms.txt and of every guide it leads to.
func TestAgentsReadMarkdown(t *testing.T) {
	h := open(t)
	seen, next := map[string]bool{}, []string{"/docs/llms.txt"}
	for len(next) > 0 {
		at := next[0]
		next = next[1:]
		w := get(h, at)
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Contains(body, "<!doctype") {
			t.Fatalf("%s answers %d, or with a page", at, w.Code)
		}
		if strings.Contains(body, "<picture>") || strings.Contains(body, "<argus-") {
			t.Errorf("%s has a picture or a mark of the site in it", at)
		}
		for _, m := range linked.FindAllStringSubmatch(body, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				next = append(next, m[1])
			}
		}
	}
	for _, g := range h.groups {
		for _, p := range g.Pages {
			if !seen[here(p.set, p.File)] {
				t.Errorf("llms.txt does not lead to %s", p.File)
			}
		}
	}
}

// TestWhoGetsMarkdown checks that a program that prefers Markdown gets it, and a browser the page that names it.
func TestWhoGetsMarkdown(t *testing.T) {
	h := open(t)
	r := httptest.NewRequest(http.MethodGet, "/docs/time.html", nil)
	r.Header.Set("Accept", "text/markdown, text/html, */*")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if kind := w.Header().Get("Content-Type"); !strings.HasPrefix(kind, "text/markdown") {
		t.Errorf("an agent got %s", kind)
	}
	if !strings.HasPrefix(w.Body.String(), "# ") || !strings.Contains(w.Body.String(), "Diagram: ") {
		t.Error("the Markdown has no title, or no words for its diagrams")
	}
	if body := get(h, "/docs/time.html").Body.String(); !strings.Contains(body,
		`<link rel="alternate" type="text/markdown" href="/docs/time.md">`) {
		t.Error("the page does not name its Markdown")
	}
}

// TestEveryGuideHasASummary checks that each line of llms.txt says something.
func TestEveryGuideHasASummary(t *testing.T) {
	for line := range strings.Lines(get(open(t), "/docs/llms.txt").Body.String()) {
		_, says, _ := strings.Cut(line, "): ")
		if strings.HasPrefix(line, "- ") && len(strings.TrimSpace(says)) < 20 {
			t.Errorf("no summary: %s", line)
		}
	}
}

// TestWrite checks the files of a public site: complete addresses, each with a file behind it.
func TestWrite(t *testing.T) {
	dir, origin := t.TempDir(), "https://argus.example/x/"
	if err := Write(dir, origin, []Set{{Repository: "argus-knowledge-base", Files: docs.Files}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{overviewFile, everythingFile} {
		b, err := os.ReadFile(filepath.Join(filepath.Clean(dir), name))
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(`\]\(`+origin+`([^)#]+)`).FindAllStringSubmatch(string(b), -1)
		if len(found) < 10 {
			t.Errorf("%s has %d links to the site", name, len(found))
		}
		for _, m := range found {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(m[1]))); err != nil {
				t.Errorf("%s names %s, which was not written", name, m[1])
			}
		}
	}
}

// TestMarkdown checks how each kind of element of a guide reads as Markdown.
func TestMarkdown(t *testing.T) {
	nodes, err := parse([]byte(`<h1>One</h1>
<p>Set <code>a</code> to <strong>b</strong>, see <a href="time.html#x">time</a>.</p>
<ol start="3">
<li>First
<ul>
<li>Under it</li>
</ul></li>
<li>Second</li>
</ol>
<pre><code class="language-yaml">a: &lt;b&gt;
  c: 1
</code></pre>
<table>
<thead><tr><th>A</th></tr></thead>
<tbody>
<tr><td><code>x|y</code></td></tr>
</tbody>
</table>
<argus-clocks></argus-clocks>
`))
	if err != nil {
		t.Fatal(err)
	}
	h := open(t)
	want := "# One\n\nSet `a` to **b**, see [time](/docs/time.md#x).\n\n3. First\n   \n   - Under it\n4. Second\n\n" +
		"```yaml\na: <b>\n  c: 1\n```\n\n| A |\n| --- |\n| `x\\|y` |\n"
	if got := h.markdown(h.sets[0], nodes, here); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
