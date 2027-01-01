// Package draw is the pencil behind every diagram in the docs. A diagram is a short Go function that places boxes,
// words and arrows on a canvas by hand. The package keeps the look the same everywhere (type, colour, light and dark
// mode) and refuses a drawing in which text spills out of its box or two things sit on top of each other.
//
// The look is the one of the workbench: white sheets, fine lines and one typeface. Colour has one meaning in every
// diagram, in the edge of a box: yellow is what people said or wrote, blue is work an agent does, green is what is
// stored, and rose is a person. Grey is everything else.
package draw

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Tone is what a box stands for, and so its colour.
type Tone string

// The tones. Plain is anything without a meaning of its own, and Quiet is a step back from Plain.
const (
	Plain  Tone = "plain"
	Quiet  Tone = "quiet"
	Source Tone = "source"
	Agent  Tone = "agent"
	Store  Tone = "store"
	People Tone = "people"
)

// Point is a place on the canvas, in pixels from the top left.
type Point struct{ X, Y float64 }

// String is the point as an SVG path writes it.
func (p Point) String() string { return num(p.X) + " " + num(p.Y) }

// Rect is an area of the canvas. Boxes come back as one, so arrows can start and end on their sides.
type Rect struct{ X, Y, W, H float64 }

// Left is the middle of the left side, moved down by dy.
func (r Rect) Left(dy float64) Point { return Point{r.X, r.Y + r.H/2 + dy} }

// Right is the middle of the right side, moved down by dy.
func (r Rect) Right(dy float64) Point { return Point{r.X + r.W, r.Y + r.H/2 + dy} }

// Top is the middle of the top side, moved right by dx.
func (r Rect) Top(dx float64) Point { return Point{r.X + r.W/2 + dx, r.Y} }

// Bottom is the middle of the bottom side, moved right by dx.
func (r Rect) Bottom(dx float64) Point { return Point{r.X + r.W/2 + dx, r.Y + r.H} }

// holds says whether o lies inside r.
func (r Rect) holds(o Rect) bool {
	return o.X >= r.X-0.5 && o.Y >= r.Y-0.5 && o.X+o.W <= r.X+r.W+0.5 && o.Y+o.H <= r.Y+r.H+0.5
}

// meets says whether r and o share any area.
func (r Rect) meets(o Rect) bool {
	return r.X < o.X+o.W-0.5 && o.X < r.X+r.W-0.5 && r.Y < o.Y+o.H-0.5 && o.Y < r.Y+r.H-0.5
}

// word is one placed line of text, kept for the overlap check.
type word struct {
	area  Rect
	text  string
	style Style
}

// Canvas is one diagram while it is being drawn.
type Canvas struct {
	w, h     float64
	title    string
	body     strings.Builder
	boxes    []Rect
	names    []string
	words    []word
	lines    [][]Point
	problems []string
}

// New starts a diagram. The title is read out by screen readers and is not drawn.
func New(w, h float64, title string) *Canvas {
	return &Canvas{w: w, h: h, title: title}
}

// fail notes something wrong with the drawing. Render reports all of them together.
func (c *Canvas) fail(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// Area draws a labelled region that boxes sit in.
func (c *Canvas) Area(x, y, w, h float64, label string) Rect {
	r := Rect{x, y, w, h}
	c.region(r)
	if label != "" {
		c.put(x+16, y+25, Strong, label, "start")
	}
	if !(Rect{0, 0, c.w, c.h}).holds(r) {
		c.fail("the area %q leaves the canvas", label)
	}
	return r
}

// Box draws a box with a title and a few lines under it. Long lines wrap. Text that does not fit is an error.
func (c *Canvas) Box(x, y, w, h float64, tone Tone, title string, lines ...string) Rect {
	r := c.Shape(x, y, w, h, tone, title)
	heads, rows := boxText(w, title, lines)
	need := textHeight(heads, rows)
	if need+13 > h {
		c.fail("%q needs a height of %s, it has %s", title, num(need+13), num(h))
	}
	at := y + (h-need)/2 + 15
	for _, l := range heads {
		c.put(x+14, at, Strong, l, "start")
		at += lineStrong
	}
	at += 3
	for _, l := range rows {
		c.put(x+14, at-1, Body, l, "start")
		at += lineBody
	}
	return r
}

// The heights of a line of a title and of a line of text.
const (
	lineStrong = 20.0
	lineBody   = 20.0
)

// boxText wraps the title and the lines of a box of width w.
func boxText(w float64, title string, lines []string) (heads, rows []string) {
	for _, l := range lines {
		rows = append(rows, Wrap(l, Body, w-28)...)
	}
	return Wrap(title, Strong, w-28), rows
}

// textHeight is how high the text of a box is.
func textHeight(heads, rows []string) float64 {
	h := float64(len(heads))*lineStrong + float64(len(rows))*lineBody
	if len(rows) > 0 {
		h += 3
	}
	return h
}

// Shape draws an empty box for a diagram that fills it by hand. The name is used in error messages only.
func (c *Canvas) Shape(x, y, w, h float64, tone Tone, name string) Rect {
	r := Rect{x, y, w, h}
	if !(Rect{0, 0, c.w, c.h}).holds(r) {
		c.fail("the box %q leaves the canvas", name)
	}
	for i, o := range c.boxes {
		if r.meets(o) && !o.holds(r) && !r.holds(o) {
			c.fail("the boxes %q and %q overlap", name, c.names[i])
		}
	}
	c.boxes, c.names = append(c.boxes, r), append(c.names, name)
	fmt.Fprintf(&c.body, `<rect class="box %s" x="%s" y="%s" width="%s" height="%s" rx="3"/>`+"\n",
		tone, num(x), num(y), num(w), num(h))
	return r
}

// Text writes one line that starts at x, with y as its baseline.
func (c *Canvas) Text(x, y float64, style Style, text string) { c.put(x, y, style, text, "start") }

// Center writes one line centred on x, with y as its baseline.
func (c *Canvas) Center(x, y float64, style Style, text string) {
	c.put(x, y, style, text, "middle")
}

// Note writes a paragraph wrapped to w and returns the baseline after its last line.
func (c *Canvas) Note(x, y, w float64, style Style, text string) float64 {
	for _, l := range Wrap(text, style, w) {
		c.put(x, y, style, l, "start")
		y += lineBody
	}
	return y
}

// put places one line of text and remembers where it is.
func (c *Canvas) put(x, y float64, style Style, text, anchor string) {
	w := Width(text, style)
	left := x
	if anchor == "middle" {
		left = x - w/2
	}
	area := Rect{left, y - 12, w, 16}
	if !(Rect{0, 0, c.w, c.h}).holds(area) {
		c.fail("the text %q leaves the canvas", text)
	}
	c.words = append(c.words, word{area, text, style})
	fmt.Fprintf(&c.body, `<text class="%s" x="%s" y="%s"%s>%s</text>`+"\n",
		style.class, num(x), num(y), anchorAttr(anchor), escape(text))
}

// anchorAttr is the attribute for centred text, and nothing for the default.
func anchorAttr(anchor string) string {
	if anchor == "start" {
		return ""
	}
	return ` text-anchor="` + anchor + `"`
}

// Quote writes someone's own words, larger than the rest. Words between square brackets are marked, the way the
// workbench marks the sentence a fact came from. It returns the areas of the marks, in order.
func (c *Canvas) Quote(x, y float64, text string) []Rect {
	var marks []Rect
	at := x
	for i, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '[' || r == ']' }) {
		marked := (i%2 == 1) != strings.HasPrefix(text, "[")
		w := Width(part, Said)
		lead := Width(part, Said) - Width(strings.TrimLeft(part, " "), Said)
		if marked {
			m := Rect{at - 2, y - 16, w + 4, 22}
			marks = append(marks, m)
			fmt.Fprintf(&c.body, `<rect class="mark" x="%s" y="%s" width="%s" height="%s" rx="3"/>`+"\n",
				num(m.X), num(m.Y), num(m.W), num(m.H))
		}
		fmt.Fprintf(&c.body, `<text class="said" x="%s" y="%s" textLength="%s">%s</text>`+"\n",
			num(at+lead), num(y), num(Width(strings.TrimSpace(part), Said)), escape(strings.TrimSpace(part)))
		c.words = append(c.words, word{Rect{at, y - 12, w, 16}, part, Said})
		at += w
	}
	if at > c.w {
		c.fail("the quote %q leaves the canvas", text)
	}
	return marks
}

// Arrow draws a line through the points with an arrowhead at the last one, and a label beside its longest stretch.
func (c *Canvas) Arrow(label string, points ...Point) { c.stroke("flow", label, true, points) }

// Down is an arrow straight down (or up) from a point to the height y.
func (c *Canvas) Down(label string, from Point, y float64) { c.Arrow(label, from, Point{from.X, y}) }

// Across is an arrow straight to the right (or left) from a point to the column x.
func (c *Canvas) Across(label string, from Point, x float64) { c.Arrow(label, from, Point{x, from.Y}) }

// Dashed is an arrow for something that happens only sometimes or later.
func (c *Canvas) Dashed(label string, points ...Point) { c.stroke("flow dash", label, true, points) }

// Rule draws a plain line without an arrowhead.
func (c *Canvas) Rule(points ...Point) { c.stroke("rule", "", false, points) }

// Dot marks a point on a rule.
func (c *Canvas) Dot(p Point, tone Tone) {
	fmt.Fprintf(&c.body, `<circle class="dot %s" cx="%s" cy="%s" r="6"/>`+"\n", tone, num(p.X), num(p.Y))
}

// Bar draws a filled bar for a chart, in the strong colour of its tone.
func (c *Canvas) Bar(x, y, w, h float64, tone Tone) {
	fmt.Fprintf(&c.body, `<rect class="bar %s" x="%s" y="%s" width="%s" height="%s" rx="3"/>`+"\n",
		tone, num(x), num(y), num(w), num(h))
}

// Fill draws an area in the light colour of its tone: an amount, or the ground that things stand on.
func (c *Canvas) Fill(x, y, w, h float64, tone Tone) {
	fmt.Fprintf(&c.body, `<rect class="fill %s" x="%s" y="%s" width="%s" height="%s"/>`+"\n",
		tone, num(x), num(y), num(w), num(h))
}

// Stack draws an amount where it is counted, a shade darker than the bands that lead to it and away.
func (c *Canvas) Stack(x, y, w, h float64, tone Tone) {
	c.Fill(x, y, w, h, tone)
	fmt.Fprintf(&c.body, `<rect class="bar %s" opacity=".4" x="%s" y="%s" width="%s" height="%s"/>`+"\n",
		tone, num(x), num(y), num(w), num(h))
}

// Band draws what flows from one upright edge to another, as thick at each end as the amount there. Both points are
// the top of their edge. A band is light, so that words and lines can stand on it.
func (c *Canvas) Band(from Point, thick float64, to Point, then float64, tone Tone) {
	m := (from.X + to.X) / 2
	fmt.Fprintf(&c.body, `<path class="fill %s" d="M%sC%s %s %s %s %sV%sC%s %s %s %s %s %sZ"/>`+"\n", tone, from,
		num(m), num(from.Y), num(m), num(to.Y), to, num(to.Y+then), num(m), num(to.Y+then), num(m), num(from.Y+thick),
		num(from.X), num(from.Y+thick))
}

// Thread follows one thing through a drawing: a line in the colour of a mark, with a dot wherever it was seen.
func (c *Canvas) Thread(points ...Point) {
	var d strings.Builder
	fmt.Fprintf(&d, "M%s", points[0])
	for i, p := range points[1:] {
		m := (points[i].X + p.X) / 2
		fmt.Fprintf(&d, "C%s %s %s %s %s", num(m), num(points[i].Y), num(m), num(p.Y), p)
	}
	fmt.Fprintf(&c.body, `<path class="thread under" d="%[1]s"/><path class="thread" d="%[1]s"/>`+"\n", d.String())
	for _, p := range points {
		fmt.Fprintf(&c.body, `<circle class="seen" cx="%s" cy="%s" r="5.5"/>`+"\n", num(p.X), num(p.Y))
	}
}

// Step is one thing in a row of things that happen one after the other.
type Step struct {
	Tone Tone
	Name string
	Does []string
}

// Do is one step: its colour, its name and what happens in it, each text on a line of its own.
func Do(tone Tone, name string, does ...string) Step { return Step{Tone: tone, Name: name, Does: does} }

// sign is the radius of the numbered circle of a step.
const sign = 16.0

// sign draws the circle of step n around the point.
func (c *Canvas) sign(p Point, tone Tone, n int) {
	fmt.Fprintf(&c.body, `<circle class="box %s" cx="%s" cy="%s" r="%s"/>`+"\n", tone, num(p.X), num(p.Y), num(sign))
	c.put(p.X, p.Y+5.5, Strong, fmt.Sprint(n), "middle")
}

// Steps draws steps from left to right along a pipe, as the screen Pipeline does from top to bottom. It returns the
// columns below the pipe that their words stand in.
func (c *Canvas) Steps(x, y, w float64, steps []Step) []Rect {
	const gap = 22.0
	each := (w + gap) / float64(len(steps))
	c.Fill(x+sign, y+sign-5, each*float64(len(steps)-1), 10, Agent)
	out := make([]Rect, len(steps))
	for i, s := range steps {
		left := x + float64(i)*each
		c.sign(Point{left + sign, y + sign}, s.Tone, i+1)
		at := c.Note(left, y+2*sign+26, each-gap, Strong, s.Name) + 2
		for _, l := range s.Does {
			at = c.Note(left, at, each-gap, Body, l)
		}
		if at-10 > c.h {
			c.fail("the step %q leaves the canvas", s.Name)
		}
		out[i] = Rect{left, y, each - gap, at - lineBody - y}
	}
	return out
}

// stroke draws a line with rounded corners, then its head and its label.
func (c *Canvas) stroke(class, label string, head bool, pts []Point) {
	if len(pts) < 2 {
		c.fail("a line needs two points")
		return
	}
	last, prev := pts[len(pts)-1], pts[len(pts)-2]
	drawn := append([]Point{}, pts...)
	if head {
		drawn[len(drawn)-1] = toward(last, prev, 7)
		c.lines = append(c.lines, pts)
	}
	fmt.Fprintf(&c.body, `<path class="%s" d="%s"/>`+"\n", class, rounded(drawn))
	if head {
		a := math.Atan2(last.Y-prev.Y, last.X-prev.X) * 180 / math.Pi
		fmt.Fprintf(&c.body, headPath, last, num(a))
	}
	if label != "" {
		c.label(label, pts)
	}
}

// label writes the words of an arrow beside its longest stretch: above a level one, right of an upright one.
func (c *Canvas) label(text string, pts []Point) {
	best, size := 0, 0.0
	for i := 1; i < len(pts); i++ {
		if d := math.Hypot(pts[i].X-pts[i-1].X, pts[i].Y-pts[i-1].Y); d > size {
			best, size = i, d
		}
	}
	a, b := pts[best-1], pts[best]
	x, y := (a.X+b.X)/2, (a.Y+b.Y)/2
	rows := strings.Split(text, "\n")
	if math.Abs(a.Y-b.Y) < 1 {
		for i, r := range rows {
			c.put(x, y-9-float64(len(rows)-1-i)*17, Small, r, "middle")
		}
		return
	}
	for i, r := range rows {
		c.put(x+10, y+5+(float64(i)-float64(len(rows)-1)/2)*17, Small, r, "start")
	}
}

// headPath is an arrowhead, turned and moved to the end of its line.
const headPath = `<path class="head" d="M0 0L-10 -5.5L-10 5.5Z" transform="translate(%s) rotate(%s)"/>` + "\n"

// toward is the point at distance d from a on the way to b.
func toward(a, b Point, d float64) Point {
	n := math.Hypot(b.X-a.X, b.Y-a.Y)
	if n == 0 {
		return a
	}
	return Point{a.X + (b.X-a.X)*d/n, a.Y + (b.Y-a.Y)*d/n}
}

// rounded is the path through the points, with a small curve at every corner.
func rounded(pts []Point) string {
	var b strings.Builder
	fmt.Fprintf(&b, "M%s", pts[0])
	for i := 1; i < len(pts)-1; i++ {
		r := math.Min(10, math.Min(dist(pts[i-1], pts[i]), dist(pts[i], pts[i+1]))/2)
		in, out := toward(pts[i], pts[i-1], r), toward(pts[i], pts[i+1], r)
		fmt.Fprintf(&b, "L%sQ%s %s", in, pts[i], out)
	}
	fmt.Fprintf(&b, "L%s", pts[len(pts)-1])
	return b.String()
}

// dist is the distance between two points.
func dist(a, b Point) float64 { return math.Hypot(b.X-a.X, b.Y-a.Y) }

// num writes a coordinate with at most one decimal.
func num(v float64) string {
	s := fmt.Sprintf("%.1f", v)
	return strings.TrimSuffix(s, ".0")
}

// escape makes text safe inside XML.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// The command line shared by both repositories: write every diagram, or check that the committed ones are current.

// phoneSuffix ends the file name of the phone version of a diagram.
const phoneSuffix = "-phone"

// Diagram is one picture in its two shapes: Wide for a page on a computer and Phone for a narrow one.
type Diagram struct {
	Wide  func() *Canvas
	Phone func(*Phone)
}

// Book is a set of diagrams by file name, without the .svg.
type Book map[string]Diagram

// Main writes the book into dir and checks that the pages under docs show each diagram in both shapes. With
// -check it writes nothing and fails when a committed file is out of date or belongs to no diagram.
func (b Book) Main(dir, docs string) {
	check := flag.Bool("check", false, "fail when a committed diagram is out of date, and write nothing")
	flag.Parse()
	problems := append(b.run(dir, *check), b.shown(docs)...)
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	fmt.Printf("%d diagrams in %s, each for a wide page and for a phone\n", len(b), dir)
}

// run renders each diagram and writes or compares its files. It returns what went wrong.
func (b Book) run(dir string, check bool) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(b)) {
		wide, phone, err := b[name].render()
		if err == nil {
			err = save(filepath.Join(dir, name+".svg"), wide, check)
		}
		if err == nil {
			err = save(filepath.Join(dir, name+phoneSuffix+".svg"), phone, check)
		}
		if err != nil {
			problems = append(problems, name+": "+strings.ReplaceAll(err.Error(), "\n", "\n  "))
		}
	}
	return append(problems, b.strays(dir)...)
}

// render draws both shapes. The phone version has to say everything the wide one does.
func (d Diagram) render() (wide, phone []byte, err error) {
	w := d.Wide()
	p := newPhone(w.title)
	d.Phone(p)
	column := p.done()
	for _, word := range w.missingFrom(column) {
		w.fail("the phone version leaves out the word %q", word)
	}
	if wide, err = w.Render(); err != nil {
		return nil, nil, err
	}
	if phone, err = column.Render(); err != nil {
		return nil, nil, fmt.Errorf("on a phone: %w", err)
	}
	return wide, phone, nil
}

// save writes the file, or in a check compares it with what is there.
func save(path string, svg []byte, check bool) error {
	if !check {
		return os.WriteFile(path, svg, 0o600)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(old, svg) {
		return fmt.Errorf("%s is out of date, run `go run ./tools/diagrams`", path)
	}
	return nil
}

// strays lists SVG files in dir that no diagram writes.
func (b Book) strays(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.svg"))
	var out []string
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".svg")
		if _, ok := b[strings.TrimSuffix(name, phoneSuffix)]; !ok {
			out = append(out, f+" belongs to no diagram, delete it")
		}
	}
	return out
}

// The layout check: what a careful eye would catch, done on every render so that a diagram cannot rot unseen.

// check looks for words on words, words cut by a box edge or crossed by an arrow, and arrows that run through boxes.
func (c *Canvas) check() error {
	c.checkWords()
	for _, l := range c.lines {
		c.checkLine(l)
	}
	if len(c.problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(c.problems, "\n"))
}

// checkWords compares every line of text with every other one and with the edges of the boxes.
func (c *Canvas) checkWords() {
	for i, a := range c.words {
		for _, b := range c.words[i+1:] {
			if a.area.meets(b.area) {
				c.fail("the texts %q and %q overlap", a.text, b.text)
			}
		}
		for j, r := range c.boxes {
			if a.area.meets(r) && !r.holds(a.area) {
				c.fail("the text %q crosses the edge of %q", a.text, c.names[j])
			}
		}
	}
}

// checkLine follows one arrow. It may run inside the boxes that hold its two ends, and through no other.
func (c *Canvas) checkLine(pts []Point) {
	for i := 1; i < len(pts); i++ {
		seg := segment(pts[i-1], pts[i])
		for j, r := range c.boxes {
			inside := Rect{r.X + 2, r.Y + 2, r.W - 4, r.H - 4}
			if seg.meets(inside) && !inside.has(pts[0]) && !inside.has(pts[len(pts)-1]) {
				c.fail("an arrow runs through %q", c.names[j])
			}
		}
		for _, w := range c.words {
			if seg.meets(w.area) {
				c.fail("an arrow crosses the text %q", w.text)
			}
		}
	}
}

// segment is the area a straight stretch of a line covers.
func segment(a, b Point) Rect {
	x, y := min(a.X, b.X), min(a.Y, b.Y)
	return Rect{x - 1, y - 1, max(a.X, b.X) - x + 2, max(a.Y, b.Y) - y + 2}
}

// has says whether the point is inside r.
func (r Rect) has(p Point) bool { return p.X > r.X && p.X < r.X+r.W && p.Y > r.Y && p.Y < r.Y+r.H }

// missingFrom lists the words of c, small print left out, that are nowhere in o.
func (c *Canvas) missingFrom(o *Canvas) []string {
	there := map[string]bool{}
	for _, w := range o.words {
		for _, s := range plainWords(w.text) {
			there[s] = true
		}
	}
	var out []string
	for _, w := range c.words {
		for _, s := range plainWords(w.text) {
			if w.style != Small && !there[s] {
				there[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// plainWords is the words of a text in small letters, without punctuation.
func plainWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// The phone version of a diagram: one column, as wide as a phone, so that its text is never scaled down.

// Measures of the column, in pixels. PhoneWidth is what a page on a phone leaves for a picture.
const (
	PhoneWidth = 336
	phoneEdge  = 12
	phoneGap   = 12
	phoneFlow  = 28
	branchStep = 26
)

// Phone is a diagram that is written from top to bottom. Everything takes the full width and as much height as its
// text needs, so nothing is placed by hand.
type Phone struct {
	*Canvas
	x, y, w float64
	last    Rect
	gap     float64
	flow    *flow
	trunk   *Point
}

// flow is an arrow that waits for the box it points at.
type flow struct {
	label  string
	dashed bool
}

// newPhone starts an empty column. Its height is set when the drawing is done.
func newPhone(title string) *Phone {
	return &Phone{Canvas: New(PhoneWidth, 1e5, title), x: phoneEdge, y: phoneEdge, w: PhoneWidth - 2*phoneEdge}
}

// done cuts the canvas to what was drawn.
func (p *Phone) done() *Canvas {
	if p.flow != nil {
		p.fail("the last arrow points at nothing")
	}
	p.h = p.y + phoneEdge
	return p.Canvas
}

// Box draws a box under the one before.
func (p *Phone) Box(tone Tone, title string, lines ...string) Rect {
	return p.place(boxHeight(p.w, title, lines), func(y, h float64) Rect {
		return p.Canvas.Box(p.x, y, p.w, h, tone, title, lines...)
	})
}

// boxHeight is what a box of width w needs for its text.
func boxHeight(w float64, title string, lines []string) float64 {
	heads, rows := boxText(w, title, lines)
	return textHeight(heads, rows) + 22
}

// Pair draws two or three small boxes side by side. Each is a title and, after it, its lines.
func (p *Phone) Pair(tone Tone, items ...[]string) {
	w := (p.w - float64(len(items)-1)*8) / float64(len(items))
	h := 0.0
	for _, it := range items {
		h = max(h, boxHeight(w, it[0], it[1:]))
	}
	p.place(h, func(y, h float64) Rect {
		for i, it := range items {
			p.Canvas.Box(p.x+float64(i)*(w+8), y, w, h, tone, it[0], it[1:]...)
		}
		return Rect{p.x, y, p.w, h}
	})
}

// Card draws a box with a title and a row for each pair: what it is on the left, its value on the right. Without a
// title the left side is what stands out.
func (p *Phone) Card(tone Tone, title string, pairs ...[2]string) Rect {
	const key = 120
	name := Small
	if title == "" {
		name = Strong
	}
	h := 22.0
	if title != "" {
		h += float64(len(Wrap(title, Strong, p.w-28)))*lineStrong + 3
	}
	for _, kv := range pairs {
		h += float64(max(len(Wrap(kv[0], name, key-8)), len(Wrap(kv[1], Body, p.w-28-key)))) * lineBody
	}
	return p.place(h, func(y, h float64) Rect {
		r := p.Shape(p.x, y, p.w, h, tone, title+pairs[0][0])
		at := y + 11 + 15
		for _, l := range Wrap(title, Strong, p.w-28) {
			p.Text(p.x+14, at, Strong, l)
			at += lineStrong
		}
		if title != "" {
			at += 3
		}
		for _, kv := range pairs {
			a := p.Note(p.x+14, at-1, key-8, name, kv[0])
			b := p.Note(p.x+14+key, at-1, p.w-28-key, Body, kv[1])
			at = max(a, b) + 1
		}
		return r
	})
}

// Quote draws someone's words in a box, with a small line above and below when there is one. Words between square
// brackets are marked.
func (p *Phone) Quote(tone Tone, above, words, below string) Rect {
	rows := quoteRows(words, p.w-28)
	h := float64(len(rows))*28 + 20
	for _, s := range []string{above, below} {
		h += float64(len(Wrap(s, Small, p.w-28))) * lineBody
	}
	return p.place(h, func(y, h float64) Rect {
		r := p.Shape(p.x, y, p.w, h, tone, words)
		at := p.Note(p.x+14, y+25, p.w-28, Small, above) + 8
		for _, row := range rows {
			p.Canvas.Quote(p.x+14, at, row)
			at += 28
		}
		p.Note(p.x+14, at-4, p.w-28, Small, below)
		return r
	})
}

// quoteRows wraps a quote, and closes and opens the brackets of a mark that runs over the end of a row.
func quoteRows(text string, w float64) []string {
	var rows []string
	open := false
	for _, row := range Wrap(text, Said, w) {
		if open {
			row = "[" + row
		}
		open = strings.LastIndex(row, "[") > strings.LastIndex(row, "]")
		if open {
			row += "]"
		}
		rows = append(rows, row)
	}
	return rows
}

// Say writes a paragraph between the boxes.
func (p *Phone) Say(style Style, text string) {
	rows := Wrap(text, style, p.w-4)
	p.place(float64(len(rows))*lineBody, func(y, h float64) Rect {
		p.Note(p.x+2, y+14, p.w-4, style, text)
		return Rect{p.x, y, p.w, h}
	})
}

// Down draws an arrow from the last thing drawn to the next one, with a label if there is something to say.
func (p *Phone) Down(label string) { p.flow = &flow{label: label} }

// Maybe is Down for something that happens only sometimes.
func (p *Phone) Maybe(label string) { p.flow = &flow{label: label, dashed: true} }

// Area draws a labelled region around what inside draws.
func (p *Phone) Area(label string, inside func()) Rect {
	at := p.body.Len()
	outer := *p
	head := float64(len(Wrap(label, Strong, p.w-24)))*lineStrong + 8
	return p.place(0, func(y, _ float64) Rect {
		p.last, p.flow, p.trunk = Rect{}, nil, nil
		p.x, p.y, p.w = outer.x+10, y+head+8, outer.w-20
		p.gap = 0
		inside()
		r := Rect{outer.x, y, outer.w, p.y - y + 10}
		p.x, p.w = outer.x, outer.w
		drawn := p.body.String()
		p.body.Reset()
		p.body.WriteString(drawn[:at])
		p.region(r)
		for i, l := range Wrap(label, Strong, p.w-24) {
			p.put(r.X+12, y+24+float64(i)*lineStrong, Strong, l, "start")
		}
		p.body.WriteString(drawn[at:])
		return r
	})
}

// Branch draws what options draws a little to the right, with an arrow to each from the last thing drawn.
func (p *Phone) Branch(options func()) {
	from := Point{p.x + 12, p.last.Y + p.last.H}
	x, w := p.x, p.w
	p.trunk, p.x, p.w = &from, x+branchStep+6, w-branchStep-6
	options()
	p.trunk, p.x, p.w = nil, x, w
}

// Steps draws steps from top to bottom along a pipe.
func (p *Phone) Steps(steps []Step) {
	const left = 2*sign + 14
	for i, s := range steps {
		h := float64(len(Wrap(s.Name, Strong, p.w-left))) * lineBody
		for _, l := range s.Does {
			h += float64(len(Wrap(l, Body, p.w-left))) * lineBody
		}
		h = max(h+8, 2*sign+12)
		p.place(h, func(y, h float64) Rect {
			if i < len(steps)-1 {
				p.Fill(p.x+sign-5, y+sign, 10, h+phoneGap+sign, Agent)
			}
			p.sign(Point{p.x + sign, y + sign}, s.Tone, i+1)
			at := p.Note(p.x+left, y+16, p.w-left, Strong, s.Name)
			for _, l := range s.Does {
				at = p.Note(p.x+left, at, p.w-left, Body, l)
			}
			return Rect{p.x, y, p.w, h}
		})
	}
}

// Amount draws a bar that is as long as its share of the whole, below what it stands for. Parts are amounts of
// different tones, which share the bar.
func (p *Phone) Amount(title, text string, whole float64, parts ...Part) {
	rows := Wrap(text, Body, p.w)
	p.place(float64(len(rows)+1)*lineBody+22, func(y, h float64) Rect {
		p.Text(p.x, y+14, Strong, title)
		at, x := p.Note(p.x, y+14+lineBody, p.w, Body, text), p.x
		for _, a := range parts {
			w := p.w * a.N / whole
			p.Fill(x, at-10, w, 16, a.Tone)
			x += w
		}
		return Rect{p.x, y, p.w, h}
	})
}

// Part is an amount in its tone.
type Part struct {
	Tone Tone
	N    float64
}

// Back draws an arrow along the right side, from the last thing drawn up to the box to. Leave room for it with Narrow.
func (p *Phone) Back(to Rect) {
	side := PhoneWidth - phoneEdge
	p.Arrow("", p.last.Right(0), Point{float64(side), p.last.Y + p.last.H/2}, Point{float64(side), to.Y + to.H/2},
		to.Right(0))
}

// Narrow keeps the right side free for the arrow that Back draws.
func (p *Phone) Narrow() { p.w -= 22 }

// Skip leaves a wider gap before the next thing.
func (p *Phone) Skip() { p.gap = 2 * phoneGap }

// Reserve makes room for h pixels drawn by hand and returns where they are.
func (p *Phone) Reserve(h float64) Rect {
	return p.place(h, func(y, h float64) Rect { return Rect{p.x, y, p.w, h} })
}

// place finds the next free height, lets draw fill it, and draws the arrow that leads there.
func (p *Phone) place(h float64, draw func(y, h float64) Rect) Rect {
	from, fl, trunk := p.last, p.flow, p.trunk
	y := p.y + p.gap
	if fl != nil {
		y = p.y + phoneFlow
		if fl.label != "" {
			y += 8
		}
	}
	r := draw(y, h)
	p.last, p.y, p.gap, p.flow, p.trunk = r, r.Y+r.H, phoneGap, nil, trunk
	switch {
	case fl != nil:
		p.lead(fl, from, r)
	case trunk != nil:
		p.Arrow("", *trunk, Point{trunk.X, r.Y + r.H/2}, r.Left(0))
	}
	return r
}

// lead draws a waiting arrow from the box above to the one below.
func (p *Phone) lead(f *flow, from, to Rect) {
	a, b := Point{to.X + 40, from.Y + from.H}, Point{to.X + 40, to.Y}
	if f.dashed {
		p.Dashed(f.label, a, b)
		return
	}
	p.Arrow(f.label, a, b)
}

// region draws the background of an area.
func (c *Canvas) region(r Rect) {
	fmt.Fprintf(&c.body, `<rect class="area" x="%s" y="%s" width="%s" height="%s" rx="3"/>`+"\n",
		num(r.X), num(r.Y), num(r.W), num(r.H))
}

// The finished SVG: the style sheet for light and dark mode, the typefaces, and the drawing.

// fonts holds the typeface of the workbench in two weights, cut down to the characters that diagrams use, and the
// widths of their letters.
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
	Heading = Style{"heading", "sans600", 17.5}
	Strong  = Style{"strong", "sans600", 15.5}
	Body    = Style{"body", "sans400", 14.5}
	Small   = Style{"small", "sans400", 13.5}
	Said    = Style{"said", "sans400", 17.5}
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
	for word := range strings.FieldsSeq(text) {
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
	light = `--sheet:#fff;--area:#f1f4f8;--ink:#16212e;--ink2:#465461;--plain:#fff;--edge:#c6cfda;--band:#b4c4d9;` +
		`--mark:#ffe9a8;--source-s:#c99b22;--agent-s:#1b4b86;--store-s:#2c8a5a;--people-s:#b8404f;` +
		`--source-w:#f6e5b8;--agent-w:#c9d7e8;--store-w:#e0f1e7;--people-w:#f9e3e5`
	dark = `--sheet:#121b26;--area:#1b2734;--ink:#e8eef5;--ink2:#b3c0ce;--plain:#121b26;--edge:#3a4c63;` +
		`--band:#3d5674;--mark:#5c4a12;--source-s:#e0b25c;--agent-s:#8dbbf2;--store-s:#8bd6ad;--people-s:#f3a3ad;` +
		`--source-w:#362c18;--agent-w:#21344b;--store-w:#173a2a;--people-w:#472029`
)

// rules is the style sheet every diagram shares.
const rules = `.sheet{fill:var(--sheet)}.area{fill:var(--area)}
.box{fill:var(--plain);stroke:var(--edge)}.box.quiet{fill:none;stroke-dasharray:4 4}
.box.source{stroke:var(--source-s)}.box.agent{stroke:var(--agent-s)}
.box.store{stroke:var(--store-s)}.box.people{stroke:var(--people-s)}
.box:not(.plain):not(.quiet){stroke-width:1.5}.mark{fill:var(--mark)}
.dot,.bar{fill:var(--ink2)}.dot.source,.bar.source{fill:var(--source-s)}.dot.agent,.bar.agent{fill:var(--agent-s)}
.dot.store,.bar.store{fill:var(--store-s)}.dot.people,.bar.people{fill:var(--people-s)}
.flow{fill:none;stroke:var(--band);stroke-width:5}.dash{stroke-width:2;stroke-dasharray:5 5}.head{fill:var(--agent-s)}
.fill.source{fill:var(--source-w)}.fill.agent{fill:var(--agent-w)}.fill.store{fill:var(--store-w)}
.fill.people{fill:var(--people-w)}.fill.plain,.fill.quiet{fill:var(--area)}
.thread{fill:none;stroke:var(--source-s);stroke-width:3}.thread.under{stroke:var(--ink);stroke-width:5.5}
.seen{fill:var(--source-s);stroke:var(--ink);stroke-width:2}
.rule{fill:none;stroke:var(--edge);stroke-width:1.5}
text{font-family:"Argus Sans",system-ui,sans-serif;fill:var(--ink);font-kerning:none}
.heading{font-size:17.5px;font-weight:600}.strong{font-size:15.5px;font-weight:600}
.body{font-size:14.5px;fill:var(--ink2)}.small{font-size:13.5px;fill:var(--ink2)}
.said{font-size:17.5px}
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
		{"Argus Sans", "400", "sans-400", `class="body"|class="small"|class="said"`},
		{"Argus Sans", "600", "sans-600", `class="strong"|class="heading"`},
	} {
		if used(body, f.sign) {
			fmt.Fprintf(&b, "@font-face{font-family:%q;font-weight:%s;src:url(data:font/woff2;base64,%s)}\n",
				f.family, f.weight, face(f.file))
		}
	}
	fmt.Fprintf(&b, "</style>\n<rect class=\"sheet\" width=\"%s\" height=\"%s\" rx=\"3\"/>\n%s</svg>\n",
		num(c.w), num(c.h), body)
	return []byte(b.String()), nil
}

// used says whether the drawing holds any of the signs, which are separated by bars.
func used(body, signs string) bool {
	for s := range strings.SplitSeq(signs, "|") {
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

// The check of the pages: every diagram is shown somewhere, and each time in both of its shapes.

// Embed is how a page shows a diagram. A page column narrower than about 750 pixels gets the phone version.
// The fields are the folder of the pictures, the name of the diagram, and the text for people who do not see it.
// The two tags at the start share a line because GitHub then sets the picture as a paragraph, with space around it.
const Embed = `<picture><source media="(max-width: 1199px)" srcset="%[1]s/%[2]s-phone.svg">
<img src="%[1]s/%[2]s.svg" alt="%[3]s"></picture>`

// plainImage matches a Markdown image that shows an SVG, htmlImage one inside a picture element, and loneImage one in
// HTML with nothing around it.
var (
	plainImage = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]*)/([\w-]+)\.svg\)`)
	htmlImage  = regexp.MustCompile(`(?s)<picture>.*?<img src="([^"]*)/([\w-]+)\.svg" alt="([^"]*)">\s*</picture>`)
	loneImage  = regexp.MustCompile(`(?m)^<img src="[^"]*/([\w-]+)\.svg"[^>]*>$`)
)

// shown reads every guide and Markdown file under root and says which diagrams are missing or shown in one shape only.
// Archives are left alone.
func (b Book) shown(root string) []string {
	var problems []string
	seen := map[string]bool{}
	files := os.DirFS(root)
	err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains([]string{"archive", "node_modules", ".git"}, d.Name()) {
			return filepath.SkipDir
		}
		if ext := filepath.Ext(path); ext != ".md" && ext != ".html" {
			return nil
		}
		text, err := fs.ReadFile(files, path)
		if err == nil {
			problems = append(problems, b.page(path, string(text), seen)...)
		}
		return err
	})
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		if !seen[name] {
			problems = append(problems, name+" is shown on no page")
		}
	}
	return problems
}

// page checks the diagrams of one file and marks them as seen.
func (b Book) page(path, text string, seen map[string]bool) []string {
	var problems []string
	for _, m := range plainImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[3]]; ok {
			seen[m[3]] = true
			problems = append(problems, fmt.Sprintf("%s: show %s like this:\n"+Embed, path, m[3], m[2], m[3], m[1]))
		}
	}
	for _, m := range loneImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[1]]; ok {
			seen[m[1]] = true
			problems = append(problems, fmt.Sprintf("%s: show %s in a picture element, in both shapes", path, m[1]))
		}
	}
	for _, m := range htmlImage.FindAllStringSubmatch(text, -1) {
		if _, ok := b[m[2]]; !ok {
			continue
		}
		seen[m[2]] = true
		if want := fmt.Sprintf(Embed, m[1], m[2], m[3]); !strings.HasSuffix(m[0], want) {
			problems = append(problems, fmt.Sprintf("%s: show %s like this:\n%s", path, m[2], want))
		}
	}
	return problems
}
