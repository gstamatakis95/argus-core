// Tests of the guides for agents: the lists name every guide, every link in them leads to Markdown, and a browser still
// gets pages.

package operations

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
)

// TestALineThatIsNoMessage talks to the server on standard input: each line that is no message gets an error, and what
// was asked before and after it is answered.
func TestALineThatIsNoMessage(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	done := make(chan error, 1)
	go func() {
		done <- MCPStdio(t.Context(), NewMCP("dev", nil, nil, nil))
		_ = outW.Close()
	}()
	says := bufio.NewScanner(outR)
	for _, c := range []struct{ line, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, `"id":1`},
		{"hello", "-32700"},
		{`{"a": 1}`, "-32600"},
		{"[]", "-32600"},
		{"", ""},
		{`{"jsonrpc":"2.0","id":2,"method":"ping"}`, `"id":2`},
	} {
		if _, err := io.WriteString(inW, c.line+"\n"); err != nil {
			t.Fatal(err)
		}
		if c.want != "" && (!says.Scan() || !strings.Contains(says.Text(), c.want)) {
			t.Fatalf("%q is answered with %q", c.line, says.Text())
		}
	}
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Errorf("the client left: %v", err)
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
	if err := WriteGuides(dir, origin,
		[]GuideSet{{Repository: "argus-knowledge-base", Files: docs.Files}}); err != nil {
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

// Tests of the guides: every page opens and every link and picture on it leads somewhere, over core's own guides and
// a second folder like the platform's.

// address matches what a page links to or shows.
var address = regexp.MustCompile(`(?:href|src|srcset)="([^"]+)"`)

// open is a handler over core's guides and one guide of another repository.
func open(t *testing.T) *Guides {
	t.Helper()
	other := fstest.MapFS{
		"site.json": {Data: []byte(`{"groups":[{"label":"Hosted","pages":[{"file":"jobs.html"}]}]}`)},
		"pages/jobs.html": {Data: []byte("<h1>Jobs</h1>\n<p>See " +
			`<a href="https://github.com/gstamatakis95/argus-knowledge-base/blob/main/docs/pages/time.html">time</a>,` +
			` <a href="../../cmd">code</a> and <a href="../archive/x.md#a">old</a>.</p>` +
			`<h2 id="the-zebra-queue">The zebra queue</h2><p>How a job waits.</p>`)},
	}
	h, err := NewGuides([]GuideSet{{Repository: "argus-knowledge-base", Files: docs.Files},
		{Folder: "platform", Repository: "argus-platform", Files: other}})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// get asks for an address.
func get(h http.Handler, address string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, address, nil))
	return w
}

// TestEveryLinkLeadsSomewhere follows each link from the index, and checks the heading it names.
func TestEveryLinkLeadsSomewhere(t *testing.T) {
	h := open(t)
	seen, next := map[string]bool{}, []string{"/docs/"}
	for len(next) > 0 {
		at := next[0]
		next = next[1:]
		w := get(h, at)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			continue
		}
		base, _ := url.Parse(at)
		for _, m := range address.FindAllStringSubmatch(w.Body.String(), -1) {
			to, err := base.Parse(m[1])
			if err != nil {
				t.Fatalf("%s: %v", at, err)
			}
			if to.Scheme != "" || !strings.HasPrefix(to.Path, root) {
				continue
			}
			there := get(h, to.Path)
			if there.Code != http.StatusOK {
				t.Errorf("%s: %s answers %d", at, m[1], there.Code)
			}
			if to.Fragment != "" && !strings.Contains(there.Body.String(), `id="`+to.Fragment+`"`) {
				t.Errorf("%s: %s has no such heading", at, m[1])
			}
			if !seen[to.Path] {
				seen[to.Path] = true
				next = append(next, to.Path)
			}
		}
	}
	if len(seen) < 50 {
		t.Errorf("only %d addresses were found", len(seen))
	}
}

// picture matches a picture that a guide shows, seen from its folder.
var picture = regexp.MustCompile(`(?:src|srcset)="\.\./([^"]+)"`)

// TestEveryPictureIsInTheProgram finds each picture of each guide among the embedded files.
func TestEveryPictureIsInTheProgram(t *testing.T) {
	pages, err := fs.Glob(docs.Files, folder+"/*.html")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, page := range pages {
		text, err := fs.ReadFile(docs.Files, page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range picture.FindAllStringSubmatch(string(text), -1) {
			found++
			if _, err := fs.Stat(docs.Files, m[1]); err != nil {
				t.Errorf("%s shows %s, which docs/docs.go lacks", page, m[1])
			}
		}
	}
	if found < 100 {
		t.Errorf("only %d pictures were found", found)
	}
}

// published matches the README's links to the guides on the public site.
var published = regexp.MustCompile(`https://argus-docs\.[a-z.-]+(/docs/[^)#]*)(?:#([^)]+))?\)`)

// TestReadmeLinksLeadToGuides finds every guide and heading that the README names on the public site.
func TestReadmeLinksLeadToGuides(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	h, links := open(t), published.FindAllStringSubmatch(string(readme), -1)
	if len(links) == 0 {
		t.Fatal("the README links no guide")
	}
	for _, m := range links {
		page := m[1]
		if page != "/docs/" {
			page = strings.TrimSuffix(page, "/") + ".html"
		}
		w := get(h, page)
		if w.Code != http.StatusOK {
			t.Errorf("%s: status %d", page, w.Code)
		} else if m[2] != "" && !strings.Contains(w.Body.String(), `id="`+m[2]+`"`) {
			t.Errorf("%s has no heading %s", page, m[2])
		}
	}
}

// TestEveryGuideIsInTheMenu compares pages/ with site.json. A name in the menu without a file stops New.
func TestEveryGuideIsInTheMenu(t *testing.T) {
	listed := []string{folder + "/" + indexFile}
	for _, g := range open(t).groups {
		for _, p := range g.Pages {
			if p.set.Folder == "" {
				listed = append(listed, folder+"/"+p.File)
			}
		}
	}
	there, err := fs.Glob(docs.Files, folder+"/*")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(listed)
	if !slices.Equal(listed, there) {
		t.Errorf("docs/site.json has %v, docs/pages has %v", listed, there)
	}
}

// TestSearch checks that a search finds a section, shows what was typed as plain text, and says when nothing fits.
func TestSearch(t *testing.T) {
	h := open(t)
	found := get(h, "/docs/?q=ZEBRA+waits").Body.String()
	if !strings.Contains(found, "/docs/platform/jobs.html#the-zebra-queue") {
		t.Error("the section was not found")
	}
	if body := get(h, "/docs/?q=%3Cscript%3Ealert").Body.String(); strings.Contains(body, "<script>alert") {
		t.Error("the words of a search are not escaped")
	}
	if hits := h.search("budget"); len(hits) == 0 || hits[0].Text == "" {
		t.Error("budget was not found in core's guides")
	}
}

// screenName matches a name in the menu or on a tab of the workbench, in the first part of screens.js.
var screenName = regexp.MustCompile(`\["[a-z]+", "([^"]+)"[\],]`)

// TestTheFeaturePageHasEverything keeps "Every feature" complete: it leads to each guide, and names each screen of the
// workbench and each area of what agents can do.
func TestTheFeaturePageHasEverything(t *testing.T) {
	read := func(file string) string {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	page := read("../../docs/pages/features.html")
	var menu struct {
		Groups []struct{ Pages []struct{ File string } }
	}
	var catalogue struct{ Areas []struct{ Name string } }
	if err := json.Unmarshal([]byte(read("../../docs/site.json")), &menu); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(read("catalogue.json")), &catalogue); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, group := range menu.Groups {
		for _, p := range group.Pages {
			want[p.File] = `href="` + p.File
		}
	}
	delete(want, "features.html")
	for _, area := range catalogue.Areas {
		want["the area "+area.Name] = "<code>" + area.Name + "</code>"
	}
	screens, _, _ := strings.Cut(read("../../workbench/app/js/screens.js"), "const LINKS")
	for _, m := range screenName.FindAllStringSubmatch(screens, -1) {
		want["the screen "+m[1]] = m[1]
	}
	if len(want) < 80 {
		t.Errorf("only %d things to look for were found", len(want))
	}
	for name, words := range want {
		if !strings.Contains(page, words) {
			t.Errorf("features.html does not mention %s", name)
		}
	}
}
