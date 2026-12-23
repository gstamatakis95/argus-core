// The drawings of docs/algorithms.md: the nine steps with what can fill them, and what an algorithm may do.

package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// algorithmRows are the steps, the question each answers, and its algorithms.
var algorithmRows = [][4]string{
	{"reader", "What does this text say?", "heuristic", "model"},
	{"discovery", "Which kinds and links are there?", "evidence", ""},
	{"population", "Which facts fit the ontology?", "mapping", ""},
	{"resolution", "Are these two the same thing?", "weighted", ""},
	{"contradiction", "Does this end an older fact?", "rules", "model"},
	{"dedupe", "Do we have this fact already?", "near", ""},
	{"summaries", "What do we know about it?", "template", "model"},
	{"review_order", "What should a person check first?", "learned", ""},
	{"reranker", "Which result comes first?", "words", "model and 4 more"},
}

// algorithmSteps lines up the steps, each with its algorithms and a free place.
func algorithmSteps() *canvas {
	c := draw.New(960, 710, "Nine steps, and the algorithms that can fill each one")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(390, 48, draw.Heading, "Standard")
	c.Text(590, 48, draw.Heading, "Also there")
	c.Text(780, 48, draw.Heading, "Yours")
	for i, s := range algorithmRows {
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

// algorithmStepsPhone is algorithmSteps for a phone.
func algorithmStepsPhone(p *phone) {
	for _, s := range algorithmRows {
		pairs := [][2]string{{"Standard", s[2]}}
		if s[3] != "" {
			pairs = append(pairs, [2]string{"Also there", s[3]})
		}
		p.Area(s[0], func() {
			p.Say(draw.Small, s[1])
			p.Card(draw.Agent, "", pairs...)
		})
	}
	p.Box(draw.Quiet, "Yours", "Each step also takes one of your own, under any name.")
}

// algorithmDecidesPhone is algorithmDecides for a phone.
func algorithmDecidesPhone(p *phone) {
	p.Box(draw.Store, "What is known", "for example two entities and their facts")
	p.Down("")
	p.Area("You can swap this", func() {
		p.Box(draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	})
	p.Down("")
	p.Area("This stays the same", func() {
		p.Pair(draw.Plain, []string{"Save it", "with its history"}, []string{"Ask a person", "when it is unsure"})
		p.Pair(draw.Plain, []string{"Respect people", "what they fixed stays"},
			[]string{"Undo", "any change, any time"})
	})
}
