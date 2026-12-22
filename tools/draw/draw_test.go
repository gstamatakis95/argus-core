// Tests of the layout check: a drawing with a mistake in it is refused.
package draw

import (
	"strings"
	"testing"
)

// TestRefusals draws one mistake at a time and looks for its message.
func TestRefusals(t *testing.T) {
	for want, wrong := range map[string]func(c *Canvas){
		"needs a height": func(c *Canvas) { c.Box(10, 10, 100, 40, Plain, "Title", "one line", "two lines") },
		"leaves the canvas": func(c *Canvas) {
			c.Text(280, 50, Body, "far too long for this")
		},
		"overlap": func(c *Canvas) {
			c.Box(10, 10, 100, 40, Plain, "A")
			c.Box(60, 20, 100, 40, Plain, "B")
		},
		"runs through": func(c *Canvas) {
			c.Shape(100, 10, 50, 50, Plain, "in the way")
			c.Across("", Point{10, 30}, 250)
		},
		"crosses the text": func(c *Canvas) {
			c.Text(100, 50, Body, "word")
			c.Down("", Point{110, 10}, 90)
		},
	} {
		c := New(300, 100, "test")
		wrong(c)
		_, err := c.Render()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

// TestRender checks that a sound drawing comes out the same every time.
func TestRender(t *testing.T) {
	draw := func() string {
		c := New(300, 100, "Fish & chips")
		c.Box(10, 10, 100, 40, Store, "Title")
		svg, err := c.Render()
		if err != nil {
			t.Fatal(err)
		}
		return string(svg)
	}
	a := draw()
	if a != draw() || !strings.Contains(a, "<title>Fish &amp; chips</title>") {
		t.Error("the drawing is not stable, or its title is not escaped")
	}
}
