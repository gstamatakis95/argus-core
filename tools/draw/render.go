// The finished SVG: the style sheet for light and dark mode, the typefaces, and the drawing.

package draw

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// fonts holds the workbench's two typefaces cut down to the characters diagrams use, and their letter widths.
//
//go:embed fonts/*.woff2 fonts/advances.json
var fonts embed.FS

// Style is one of the few ways text looks in a diagram.
type Style struct {
	class string
	face  string
	size  float64
}

// The styles. Said is for words people said or wrote, and everything else is set in the interface face.
var (
	Heading = Style{"heading", "sans600", 19}
	Strong  = Style{"strong", "sans600", 16.5}
	Body    = Style{"body", "sans400", 15.5}
	Small   = Style{"small", "sans400", 14.5}
	Said    = Style{"said", "serif", 20}
)

// advances maps a face to the width of each character, in thousandths of the type size.
var advances = loadAdvances()

// loadAdvances reads the embedded letter widths.
func loadAdvances() map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	raw, err := fonts.ReadFile("fonts/advances.json")
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		panic(err)
	}
	return out
}

// Width is how wide the text is in the style.
func Width(text string, s Style) float64 {
	total := 0.0
	for _, r := range text {
		w, ok := advances[s.face][string(r)]
		if !ok {
			w = 700
		}
		total += w
	}
	return total * s.size / 1000
}

// Wrap breaks text into lines no wider than w.
func Wrap(text string, s Style, w float64) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(text) {
		next := strings.TrimSpace(line + " " + word)
		if line != "" && Width(next, s) > w {
			out = append(out, line)
			next = word
		}
		line = next
	}
	if line == "" {
		return out
	}
	return append(out, line)
}

// light and dark are the workbench's own colours.
const (
	light = `--sheet:#f7f9f8;--area:#e7ecea;--ink:#13262c;--ink2:#4c5f64;--plain:#fff;--edge:#c6d0cc;` +
		`--source:#f4e7c8;--agent:#dfe3f8;--store:#d3ebdd;--people:#f6dbe1;--mark:#f8dc7c;` +
		`--source-s:#a16400;--agent-s:#2a3fcb;--store-s:#17734d;--people-s:#b02a4c`
	dark = `--sheet:#142329;--area:#0e191c;--ink:#e3ebe8;--ink2:#a3b4b3;--plain:#22363d;--edge:#3a525a;` +
		`--source:#44370f;--agent:#28367a;--store:#17452f;--people:#54213a;--mark:#806a14;` +
		`--source-s:#e2ad4a;--agent-s:#93a5ff;--store-s:#62c99d;--people-s:#f08aa2`
)

// rules is the style sheet every diagram shares.
const rules = `.sheet{fill:var(--sheet)}.area{fill:var(--area);stroke:var(--edge)}
.box.plain{fill:var(--plain);stroke:var(--edge)}.box.quiet{fill:none;stroke:var(--edge);stroke-dasharray:4 4}
.box.source{fill:var(--source)}
.box.agent{fill:var(--agent)}.box.store{fill:var(--store)}
.box.people{fill:var(--people)}
.mark{fill:var(--mark)}
.dot,.bar{fill:var(--ink2)}.dot.source,.bar.source{fill:var(--source-s)}.dot.agent,.bar.agent{fill:var(--agent-s)}
.dot.store,.bar.store{fill:var(--store-s)}.dot.people,.bar.people{fill:var(--people-s)}
.flow{fill:none;stroke:var(--ink2);stroke-width:1.75}.dash{stroke-dasharray:5 5}.head{fill:var(--ink2)}
.rule{fill:none;stroke:var(--edge);stroke-width:1.5}
text{font-family:"Argus Sans",system-ui,sans-serif;fill:var(--ink)}
.heading{font-size:19px;font-weight:600}.strong{font-size:16.5px;font-weight:600}
.body{font-size:15.5px;fill:var(--ink2)}.small{font-size:14.5px;fill:var(--ink2)}
.said{font-family:"Argus Serif",Georgia,serif;font-size:20px}
`

// Render checks the layout and returns the SVG.
func (c *Canvas) Render() ([]byte, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %[1]s %[2]s" `+
		`width="%[1]s" height="%[2]s" role="img">`+"\n", num(c.w), num(c.h))
	fmt.Fprintf(&b, "<title>%s</title>\n<style>\n:root{%s}\n@media (prefers-color-scheme:dark){:root{%s}}\n%s",
		escape(c.title), light, dark, rules)
	body := c.body.String()
	for _, f := range []struct{ family, weight, file, sign string }{
		{"Argus Sans", "400", "sans-400", `class="body"|class="small"`},
		{"Argus Sans", "600", "sans-600", `class="strong"|class="heading"`},
		{"Argus Serif", "400", "serif", `class="said"`},
	} {
		if used(body, f.sign) {
			fmt.Fprintf(&b, "@font-face{font-family:%q;font-weight:%s;src:url(data:font/woff2;base64,%s)}\n",
				f.family, f.weight, face(f.file))
		}
	}
	fmt.Fprintf(&b, "</style>\n<rect class=\"sheet\" width=\"%s\" height=\"%s\" rx=\"16\"/>\n%s</svg>\n",
		num(c.w), num(c.h), body)
	return []byte(b.String()), nil
}

// used says whether the drawing holds any of the signs, which are separated by bars.
func used(body, signs string) bool {
	for _, s := range strings.Split(signs, "|") {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// face is one embedded typeface in base64.
func face(name string) string {
	raw, err := fonts.ReadFile("fonts/" + name + ".woff2")
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}
