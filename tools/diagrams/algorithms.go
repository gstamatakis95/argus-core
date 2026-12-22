// The drawings of docs/algorithms.md: the eight steps with what can fill them, and what an algorithm may do.

package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// algorithmSteps lines up the steps, each with its algorithms and a free place.
func algorithmSteps() *canvas {
	c := draw.New(960, 640, "Eight steps, and the algorithms that can fill each one")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(390, 48, draw.Heading, "Standard")
	c.Text(590, 48, draw.Heading, "Also there")
	c.Text(780, 48, draw.Heading, "Yours")
	for i, s := range [][4]string{
		{"reader", "What does this text say?", "heuristic", "model"},
		{"discovery", "Which kinds and links are there?", "evidence", ""},
		{"population", "Which facts fit the ontology?", "mapping", ""},
		{"resolution", "Are these two the same thing?", "weighted", ""},
		{"contradiction", "Does this end an older fact?", "rules", "model"},
		{"dedupe", "Do we have this fact already?", "near", ""},
		{"summaries", "What do we know about it?", "template", "model"},
		{"review_order", "What should a person check first?", "learned", ""},
	} {
		y := 66 + float64(i)*69
		c.Text(30, y+24, draw.Strong, s[0])
		c.Text(30, y+45, draw.Small, s[1])
		c.Across("", pt{X: 300, Y: y + 28}, 390)
		c.Box(390, y, 180, 56, draw.Agent, s[2])
		if s[3] != "" {
			c.Box(590, y, 170, 56, draw.Agent, s[3])
		}
		c.Box(780, y, 150, 56, draw.Quiet, "any name")
	}
	return c
}

// algorithmDecides shows the line between deciding and saving.
func algorithmDecides() *canvas {
	c := draw.New(960, 290, "An algorithm decides, and shared code does the rest")
	in := c.Box(30, 86, 170, 96, draw.Store, "What is known", "for example two entities and their facts")
	c.Area(250, 30, 250, 212, "You can swap this")
	algo := c.Box(270, 86, 210, 96, draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	c.Area(550, 30, 380, 212, "This stays the same")
	for i, s := range [][2]string{
		{"Save it", "with its history"}, {"Ask a person", "when it is unsure"},
		{"Respect people", "what they fixed stays"}, {"Undo", "any change, any time"},
	} {
		c.Box(566+float64(i%2)*178, 76+float64(i/2)*78, 170, 66, draw.Plain, s[0], s[1])
	}
	c.Across("", in.Right(0), algo.X)
	c.Across("", algo.Right(0), 550)
	return c
}
