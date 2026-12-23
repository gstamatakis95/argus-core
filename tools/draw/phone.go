// The phone version of a diagram: one column, as wide as a phone, so that its text is never scaled down.

package draw

import (
	"fmt"
	"strings"
)

// Measures of the column, in pixels. PhoneWidth is what a page on a phone leaves for a picture.
const (
	PhoneWidth = 360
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
			p.Canvas.Text(p.x+14, at, Strong, l)
			at += lineStrong
		}
		if title != "" {
			at += 3
		}
		for _, kv := range pairs {
			a := p.Canvas.Note(p.x+14, at-1, key-8, name, kv[0])
			b := p.Canvas.Note(p.x+14+key, at-1, p.w-28-key, Body, kv[1])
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
		at := p.Canvas.Note(p.x+14, y+25, p.w-28, Small, above) + 8
		for _, row := range rows {
			p.Canvas.Quote(p.x+14, at, row)
			at += 28
		}
		p.Canvas.Note(p.x+14, at-4, p.w-28, Small, below)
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
		p.Canvas.Note(p.x+2, y+14, p.w-4, style, text)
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
	fmt.Fprintf(&c.body, `<rect class="area" x="%s" y="%s" width="%s" height="%s" rx="14"/>`+"\n",
		num(r.X), num(r.Y), num(r.W), num(r.H))
}
