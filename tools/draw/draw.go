// Package draw is the pencil behind every diagram in the docs. A diagram is a short Go function that places boxes,
// words and arrows on a canvas by hand. The package keeps the look the same everywhere (type, colour, light and dark
// mode) and refuses a drawing in which text spills out of its box or two things sit on top of each other.
//
// Colour has one meaning in every diagram: yellow is what people said or wrote, blue is work an agent does, green is
// what is stored, and rose is a person. Grey is everything else.
package draw

import (
	"fmt"
	"math"
	"strings"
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
	fmt.Fprintf(&c.body, `<rect class="box %s" x="%s" y="%s" width="%s" height="%s" rx="8"/>`+"\n",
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

// Quote writes someone's own words in the reading face. Words between square brackets are marked, the way the
// workbench marks the sentence a fact came from. It returns the areas of the marks, in order.
func (c *Canvas) Quote(x, y float64, text string) []Rect {
	var marks []Rect
	at := x
	for i, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '[' || r == ']' }) {
		marked := (i%2 == 1) != strings.HasPrefix(text, "[")
		w := Width(part, Said)
		lead := Width(part, Said) - Width(strings.TrimLeft(part, " "), Said)
		if marked {
			m := Rect{at - 2, y - 18, w + 4, 25}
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
