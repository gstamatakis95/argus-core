// The diagrams of docs/pages/quality.html: what is measured, and the scores next to published ones.
package main

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/tools/draw"
)

// measured are the five things that are measured.
var measured = [][2]string{
	{"Ontology", "Did it find the right kinds and links?"},
	{"Facts", "Are they right, and are any missing?"},
	{"Logic", "Do they fit the ontology's rules?"},
	{"Receipts", "Does the quote really say it?"},
	{"Effort", "How much is left for a person to fix?"},
}

// tiers shows the five things that are measured.
func tiers() *canvas {
	c := draw.New(960, 320, "The five things that are measured")
	c.Shape(30, 30, 900, 62, draw.Source, "gold")
	c.Text(50, 67, draw.Strong, "Texts with known answers")
	c.Text(260, 67, draw.Body, "Argus never sees the answers. A test compares them with what it found.")
	for i, t := range measured {
		x := 30 + float64(i)*184
		c.Box(x, 134, 164, 96, draw.Agent, t[0], t[1])
		c.Down("", pt{X: x + 82, Y: 92}, 134)
		c.Down("", pt{X: x + 82, Y: 230}, 262)
	}
	c.Box(30, 262, 900, 36, draw.Store, "21 gates. If a hard one fails, the change is not merged.")
	return c
}

// benchmarks are the F1 scores of Argus and of the best comparable published system.
var benchmarks = []struct {
	name, what  string
	ours, other float64
}{
	{"Schema-Guided Dialogue", "values in a conversation", 0.812, 0.488},
	{"Text2KGBench", "facts from sentences", 0.417, 0.628},
	{"Re-DocRED", "links in documents", 0.267, 0.186},
	{"DialogRE", "links in a dialogue", 0.660, 0.749},
	{"LLMs4OL, MatOnto", "a hierarchy of materials", 0.586, 0.662},
	{"Schema-Guided Dialogue", "the ontology of a conversation", 0.6751, 0.8451},
}

// published compares Argus with the best comparable published result on each public benchmark.
func published() *canvas {
	c := draw.New(960, 470, "Argus next to the best comparable published result on public benchmarks")
	c.Bar(330, 34, 14, 14, draw.Agent)
	c.Text(352, 46, draw.Body, "Argus")
	c.Bar(430, 34, 14, 14, draw.Plain)
	c.Text(452, 46, draw.Body, "best published system that was not trained on the benchmark")
	for i, r := range benchmarks {
		y := 78 + float64(i)*62
		c.Text(30, y+16, draw.Strong, r.name)
		c.Text(30, y+36, draw.Small, r.what)
		for j, v := range []float64{r.ours, r.other} {
			c.Bar(330, y+float64(j)*22, v*520, 18, barTone(j))
			c.Text(338+v*520, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(330, 456, draw.Small, "F1 score, where 1.00 is perfect. Test methods differ, so read these as rough sizes.")
	return c
}

// tiersPhone is tiers for a phone.
func tiersPhone(p *phone) {
	p.Box(draw.Source, "Texts with known answers",
		"Argus never sees the answers. A test compares them with what it found.")
	p.Down("")
	for _, t := range measured {
		p.Box(draw.Agent, t[0], t[1])
	}
	p.Down("")
	p.Box(draw.Store, "21 gates. If a hard one fails, the change is not merged.")
}

// barTone is the colour of the bar of Argus, and then of the other system.
func barTone(bar int) draw.Tone {
	if bar == 0 {
		return draw.Agent
	}
	return draw.Plain
}

// publishedPhone is published for a phone.
func publishedPhone(p *phone) {
	r := p.Reserve(62)
	p.Bar(r.X+2, r.Y+2, 14, 14, draw.Agent)
	p.Text(r.X+24, r.Y+14, draw.Body, "Argus")
	p.Bar(r.X+2, r.Y+26, 14, 14, draw.Plain)
	p.Note(r.X+24, r.Y+38, r.W-24, draw.Body, "best published system that was not trained on the benchmark")
	for _, b := range benchmarks {
		r := p.Reserve(92)
		p.Text(r.X+2, r.Y+16, draw.Strong, b.name)
		p.Text(r.X+2, r.Y+36, draw.Small, b.what)
		for j, v := range []float64{b.ours, b.other} {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, barTone(j))
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, "F1 score, where 1.00 is perfect. Test methods differ, so read these as rough sizes.")
}

// agreements is how much two runs of discovery agree on the links between kinds, by the number of readings per run
// (benchmarks/results/stability).
var agreements = []struct {
	name          string
	saas, insurer float64
}{
	{"1 reading", 0.75, 0.65}, {"2 readings", 0.86, 0.84}, {"3 readings", 0.93, 0.87}, {"4 readings", 0.93, 0.89},
}

const agreementsNote = "Agreement of two runs over the same calls, where 1.00 is the same links every time. " +
	"Argus takes 3."

// readingsAgree shows why discovery reads three times.
func readingsAgree() *canvas {
	c := draw.New(960, 340, "How much two runs agree, by the number of readings")
	c.Bar(230, 34, 14, 14, draw.Agent)
	c.Text(252, 46, draw.Body, "software vendor")
	c.Bar(400, 34, 14, 14, draw.Plain)
	c.Text(422, 46, draw.Body, "insurer")
	for i, r := range agreements {
		y := 78 + float64(i)*58
		c.Text(30, y+25, draw.Strong, r.name)
		for j, v := range []float64{r.saas, r.insurer} {
			c.Bar(230, y+float64(j)*22, v*620, 18, barTone(j))
			c.Text(238+v*620, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 326, draw.Small, agreementsNote)
	return c
}

// readingsAgreePhone is readingsAgree for a phone.
func readingsAgreePhone(p *phone) {
	r := p.Reserve(28)
	p.Bar(r.X+2, r.Y+2, 14, 14, draw.Agent)
	p.Text(r.X+24, r.Y+14, draw.Body, "software vendor")
	p.Bar(r.X+162, r.Y+2, 14, 14, draw.Plain)
	p.Text(r.X+184, r.Y+14, draw.Body, "insurer")
	for _, b := range agreements {
		r := p.Reserve(76)
		p.Text(r.X+2, r.Y+16, draw.Strong, b.name)
		for j, v := range []float64{b.saas, b.insurer} {
			y := r.Y + 26 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, barTone(j))
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, agreementsNote)
}
