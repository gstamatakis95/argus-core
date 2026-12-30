// Tests of the layout check: a drawing with a mistake in it is refused.

package draw

import (
	"fmt"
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

// TestPhone draws one of everything and looks at what the column does by itself.
func TestPhone(t *testing.T) {
	p := newPhone("test")
	p.Narrow()
	first := p.Box(Agent, "First", "A long line that has to be wrapped because a phone is not very wide at all.")
	p.Down("then")
	p.Area("Around", func() {
		p.Pair(Plain, []string{"Left"}, []string{"Right", "with a line"})
		p.Card(Store, "", [2]string{"Key", "value"})
	})
	p.Branch(func() {
		p.Quote(Source, "Dana", "“We [moved from Slack to Teams in May of last year], I think.”", "")
		p.Box(Quiet, "Last")
	})
	p.Back(first)
	c := p.done()
	if _, err := c.Render(); err != nil {
		t.Fatal(err)
	}
	if c.w != PhoneWidth || c.h < p.last.Y+p.last.H || c.h > p.last.Y+p.last.H+2*phoneEdge {
		t.Errorf("the canvas is %v by %v and the last box ends at %v", c.w, c.h, p.last.Y+p.last.H)
	}
	if want := 4; len(c.lines) != want {
		t.Errorf("want %d arrows, got %d", want, len(c.lines))
	}
}

// TestLeftOut checks that the phone version may not lose a word of the wide one, small print aside.
func TestLeftOut(t *testing.T) {
	d := Diagram{
		Wide: func() *Canvas {
			c := New(300, 100, "test")
			c.Box(10, 10, 200, 40, Plain, "Title, kept")
			c.Text(10, 80, Small, "print")
			return c
		},
		Phone: func(p *Phone) { p.Box(Plain, "Title") },
	}
	_, _, err := d.render()
	if err == nil || !strings.Contains(err.Error(), `"kept"`) || strings.Contains(err.Error(), "print") {
		t.Errorf("want an error about the word kept only, got %v", err)
	}
}

// TestPage checks that a page has to show a diagram in both shapes.
func TestPage(t *testing.T) {
	b, seen := Book{"known": {}}, map[string]bool{}
	good := fmt.Sprintf(Embed, "diagrams", "known", "words")
	for text, problems := range map[string]int{
		"![words](diagrams/known.svg)":                  1,
		"![words](img/other.svg)":                       0,
		`<img src="../diagrams/known.svg" alt="words">`: 1,
		good: 0,
		strings.Replace(good, "1199px", "600px", 1):              1,
		strings.Replace(good, "known-phone.svg", "known.svg", 1): 1,
	} {
		if got := b.page("a.md", text, seen); len(got) != problems {
			t.Errorf("%q: want %d problems, got %v", text, problems, got)
		}
	}
	if !seen["known"] {
		t.Error("the diagram counts as not shown")
	}
}
