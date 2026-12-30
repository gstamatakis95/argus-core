// The drawing of what the ways to help a model read do to the scores of public benchmarks. It is in
// docs/pages/algorithms.html.

package main

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/tools/draw"
)

// helped are the scores without and with one parameter: the parameter, the texts it was tried on, then both scores.
var helped = [5]struct {
	name, what    string
	without, with float64
}{
	{"examples=6", "Text2KGBench, test", 0.458, 0.557},
	{"questions=true", "Text2KGBench, dev", 0.535, 0.538},
	{"relations=20", "Re-DocRED, dev", 0.188, 0.189},
	{"tree_block=40", "SchemaOrg, dev", 0.838, 0.688},
	{"tree_block=40", "MatOnto, dev", 0.582, 0.497},
}

const helpedNote = "F1, where 1.00 is every right answer and no wrong one. One run each."

// readingScores compares the scores without and with each parameter.
func readingScores() *canvas {
	c := draw.New(960, 424, "Solved examples raise the score, the other parameters do not")
	c.Bar(30, 34, 14, 14, draw.Plain)
	c.Text(52, 46, draw.Body, "without the parameter")
	c.Bar(250, 34, 14, 14, draw.Agent)
	c.Text(272, 46, draw.Body, "with it")
	for i, r := range helped {
		y := 76 + float64(i)*64
		c.Text(30, y+18, draw.Strong, r.name)
		c.Text(30, y+38, draw.Small, r.what)
		for j, v := range [2]float64{r.without, r.with} {
			c.Bar(230, y+float64(j)*22, v*640, 18, [2]draw.Tone{draw.Plain, draw.Agent}[j])
			c.Text(238+v*640, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 408, draw.Small, helpedNote)
	return c
}

// readingScoresPhone is readingScores for a phone.
func readingScoresPhone(p *phone) {
	r := p.Reserve(52)
	for i, s := range [2]string{"without the parameter", "with it"} {
		y := r.Y + 2 + float64(i)*24
		p.Bar(r.X+2, y, 14, 14, [2]draw.Tone{draw.Plain, draw.Agent}[i])
		p.Text(r.X+24, y+12, draw.Body, s)
	}
	for _, g := range helped {
		r := p.Reserve(94)
		p.Text(r.X+2, r.Y+16, draw.Strong, g.name)
		p.Text(r.X+2, r.Y+36, draw.Small, g.what)
		for j, v := range [2]float64{g.without, g.with} {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, [2]draw.Tone{draw.Plain, draw.Agent}[j])
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, helpedNote)
}
