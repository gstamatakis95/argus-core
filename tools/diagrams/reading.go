// The diagrams of the ways to help a model read: what a prompt gets for one text, and a class tree built in blocks.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// readingHelps are what can be put next to a text: the parameter, what it adds and where that comes from.
var readingHelps = [][3]string{
	{"parameter examples", "Similar sentences with their facts", "from facts that people confirmed"},
	{"parameter relations", "The closest properties in full", "the others by name"},
	{"parameter questions", "Questions the text answers", "from a first look at the text"},
}

// readingDiagram shows one text on its way to facts, with the three additions to the prompt and the repair behind it.
func readingDiagram() *canvas {
	c := draw.New(960, 470, "What a model sees next to a text, and what happens to a fact that does not fit")
	text := c.Box(30, 60, 200, 270, draw.Source, "A new text", "The Oresund Bridge was finished in 1999.")
	c.Area(280, 24, 330, 342, "The prompt")
	for i, h := range readingHelps {
		c.Box(296, 60+float64(i)*98, 298, 86, draw.Agent, h[1], h[2], h[0])
	}
	read := c.Box(690, 60, 240, 86, draw.Agent, "The model reads", "facts with their quotes")
	fits := c.Box(690, 196, 240, 70, draw.Plain, "Does it fit the ontology?")
	c.Across("", text.Right(0), 280)
	c.Across("", pt{X: 610, Y: 103}, read.X)
	c.Down("", read.Bottom(0), fits.Y)
	kept := c.Box(690, 376, 240, 66, draw.Store, "The graph")
	c.Down("yes", fits.Bottom(60), kept.Y)
	mend := c.Box(296, 382, 298, 66, draw.Agent, "Repair", "turn it around, or pick what fits")
	c.Arrow("no", pt{X: 730, Y: 266}, pt{X: 730, Y: 330}, pt{X: 650, Y: 330}, pt{X: 650, Y: 400}, pt{X: 594, Y: 400})
	c.Across("", pt{X: mend.X + 298, Y: 428}, kept.X)
	return c
}

// readingDiagramPhone is readingDiagram for a phone.
func readingDiagramPhone(p *phone) {
	p.Box(draw.Source, "A new text", "The Oresund Bridge was finished in 1999.")
	p.Down("")
	p.Area("The prompt", func() {
		for _, h := range readingHelps {
			p.Box(draw.Agent, h[1], h[2], h[0])
		}
	})
	p.Down("")
	p.Box(draw.Agent, "The model reads", "facts with their quotes")
	p.Down("")
	p.Box(draw.Plain, "Does it fit the ontology?")
	p.Down("no")
	p.Box(draw.Agent, "Repair", "turn it around, or pick what fits")
	p.Down("yes, or once repaired")
	p.Box(draw.Store, "The graph")
}

// blockSteps are the steps of a hierarchy that is built in blocks.
var blockSteps = [][2]string{
	{"Sort", "names that end alike stand together"},
	{"Arrange", "each block by itself"},
	{"Join", "two trees at a time, until one is left"},
}

// blocksDiagram shows two blocks, their trees and the joined tree.
func blocksDiagram() *canvas {
	c := draw.New(960, 412, "A long list of classes becomes a tree block by block")
	for i, s := range blockSteps {
		c.Text(30+float64(i)*320, 44, draw.Heading, s[0])
		c.Text(30+float64(i)*320, 66, draw.Small, s[1])
	}
	for i, b := range [][3]string{{"station", "bus station", "gas station"}, {"building", "library", "museum"}} {
		y := 84 + float64(i)*160
		c.Area(30, y, 230, 148, "Block")
		for j, n := range b {
			c.Box(44, y+36+float64(j)*36, 202, 33, draw.Source, n)
		}
		c.Across("", pt{X: 260, Y: y + 74}, 350)
		top := c.Box(420, y+10, 100, 40, draw.Agent, b[0])
		for j, n := range b[1:] {
			c.Box(350+float64(j)*130, y+84, 118, 40, draw.Agent, n)
			c.Arrow("", pt{X: 409 + float64(j)*130, Y: y + 84}, pt{X: 409 + float64(j)*130, Y: y + 67},
				pt{X: top.X + 35 + float64(j)*30, Y: y + 67}, pt{X: top.X + 35 + float64(j)*30, Y: y + 50})
		}
	}
	c.Across("", pt{X: 610, Y: 230}, 670)
	c.Box(670, 90, 260, 40, draw.Store, "building")
	for i, r := range []string{"building > library", "building > museum", "building > station",
		"building > station > bus station", "building > station > gas station"} {
		c.Box(670, 144+float64(i)*46, 260, 38, draw.Store, r)
	}
	return c
}

// blocksDiagramPhone is blocksDiagram for a phone.
func blocksDiagramPhone(p *phone) {
	p.Area(blockSteps[0][0], func() {
		p.Say(draw.Small, blockSteps[0][1])
		p.Pair(draw.Source, []string{"Block", "station, bus station, gas station"},
			[]string{"Block", "building, library, museum"})
	})
	p.Down("")
	p.Area(blockSteps[1][0], func() {
		p.Say(draw.Small, blockSteps[1][1])
		p.Pair(draw.Agent, []string{"station", "over bus station and gas station"},
			[]string{"building", "over library and museum"})
	})
	p.Down("")
	p.Area(blockSteps[2][0], func() {
		p.Say(draw.Small, blockSteps[2][1])
		p.Box(draw.Store, "building", "building > library", "building > museum", "building > station",
			"building > station > bus station", "building > station > gas station")
	})
}
