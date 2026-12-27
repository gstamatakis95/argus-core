// Command uistyle keeps the workbench in one style. It refuses what goes around the shared parts of the UI, namely
// questions of the browser itself, page headers and dialogs made by hand, static inline styles, and colours and type
// sizes that are no tokens. It also checks that docs/pages/design.html names every screen. It prints one line per
// problem and exits 1 when there are any.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// rule is something a line of the workbench must not hold.
type rule struct {
	// bad finds it.
	bad *regexp.Regexp
	// in is the ending of the files it is about.
	in string
	// except lists the files that may.
	except []string
	// why says what to do instead.
	why string
}

// rules are the parts of docs/pages/design.html that a program can check.
var rules = []rule{
	{regexp.MustCompile(`(^|[^\w.])(confirm|prompt|alert)\(`), ".js", nil,
		"ask with askFirst or askText of parts.js, or act at once and offer Undo"},
	{regexp.MustCompile(`<h1|class="page-head`), ".js", []string{"parts.js", "signin.js"},
		"the top of a screen is PageHead of parts.js"},
	{regexp.MustCompile(`class="modal`), ".js", []string{"ui.js"}, "a dialog is Modal of ui.js"},
	{regexp.MustCompile(`createElement\("link"\)`), ".js", nil, "name the stylesheet in index.html"},
	{regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b[^{]*;|rgba?\(`), ".css", nil,
		"a colour is a token, set in :root of app.css"},
	{regexp.MustCompile(`font(-size)?:([^;/]*[\s])?[\d.]+r?em`), ".css", nil,
		"a type size is one of --t-xs to --t-3xl"},
}

// Patterns that need more than a yes or no.
var (
	inlineStyle = regexp.MustCompile(`style="([^"]*)"`)
	onlyWidth   = regexp.MustCompile(`^width:[\d.]+(rem|%)$`)
	token       = regexp.MustCompile(`--[\w-]+:[^;]*;`)
	screen      = regexp.MustCompile(`\["(\w+)", "([^"]+)"`)
)

// main checks the workbench of the repository in the current directory.
func main() {
	problems, err := check(filepath.Join("workbench", "app"), filepath.Join("docs", "pages", "design.html"))
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

// check looks at every script and stylesheet of app, and for every screen in guide.
func check(app, guide string) ([]string, error) {
	files, _ := filepath.Glob(filepath.Join(app, "*.css"))
	scripts, _ := filepath.Glob(filepath.Join(app, "js", "*.js"))
	var out []string
	for _, path := range append(files, scripts...) {
		text, err := os.ReadFile(path)
		if err != nil {
			return out, err
		}
		for i, line := range strings.Split(string(text), "\n") {
			for _, why := range faults(filepath.Base(path), line) {
				out = append(out, fmt.Sprintf("%s:%d: %s", path, i+1, why))
			}
		}
	}
	list, err := os.ReadFile(filepath.Join(app, "js", "screens.js"))
	if err != nil {
		return out, err
	}
	text, err := os.ReadFile(guide)
	if err != nil {
		return out, err
	}
	for _, id := range missing(string(list), string(text)) {
		out = append(out, fmt.Sprintf("%s: say which job the screen #/%s is for", guide, id))
	}
	return out, nil
}

// faults says what is wrong with one line of a file.
func faults(file, line string) []string {
	if strings.HasPrefix(strings.TrimSpace(line), "//") {
		return nil
	}
	line = token.ReplaceAllString(line, "")
	var out []string
	for _, r := range rules {
		if strings.HasSuffix(file, r.in) && !slices.Contains(r.except, file) && r.bad.MatchString(line) {
			out = append(out, r.why)
		}
	}
	for _, m := range inlineStyle.FindAllStringSubmatch(line, -1) {
		if !strings.Contains(m[1], "${") && !onlyWidth.MatchString(m[1]) {
			out = append(out, fmt.Sprintf("style=%q: use a class, inline is for a width or a computed value", m[1]))
		}
	}
	return out
}

// missing lists the screens of screens.js that the guide does not name.
func missing(list, guide string) []string {
	var out []string
	for _, m := range screen.FindAllStringSubmatch(list, -1) {
		if !strings.Contains(guide, "<code>#/"+m[1]+"</code>") && !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}
