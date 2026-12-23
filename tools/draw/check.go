// The layout check: what a careful eye would catch, done on every render so that a diagram cannot rot unseen.

package draw

import (
	"errors"
	"strings"
	"unicode"
)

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
