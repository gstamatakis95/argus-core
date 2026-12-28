// The drawings of docs/pages/cloning.html: what a clone holds and how it is made.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// learnings are the three facts of the example, with the day each was learned.
var learnings = [][2]string{
	{"1 October", "Globex uses Slack"},
	{"3 November", "Acme is on Scale"},
	{"5 December", "Globex uses Teams"},
}

// cloneMoments sets one namespace on a line of time, with a clone from each of two moments.
func cloneMoments() *canvas {
	c := draw.New(960, 440, "Two clones of one namespace, each from its own moment")
	c.Text(30, 48, draw.Heading, "support, the namespace you are in")
	const line = 156.0
	for i, e := range learnings {
		x := 30 + float64(i)*315
		c.Box(x, 66, 230, 58, draw.Store, e[1], "learned on "+e[0])
		c.Rule(pt{X: x + 115, Y: 124}, pt{X: x + 115, Y: line})
		c.Dot(pt{X: x + 115, Y: line}, draw.Store)
	}
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	c.Down("15 October", pt{X: 303, Y: line}, 230)
	c.Down("30 November", pt{X: 618, Y: line}, 230)
	c.Box(30, 230, 315, 96, draw.Store, "support-october", "Globex uses Slack")
	c.Box(375, 230, 325, 96, draw.Store, "support-november", "Globex uses Slack", "Acme is on Scale")
	c.Note(730, 252, 200, draw.Body, "Neither clone knows about Teams. That was learned later.")
	c.Box(30, 354, 900, 58, draw.Plain, "From here on they change apart",
		"An edit or a deletion in one namespace never reaches another.")
	return c
}

// cloneSteps follows the background job of one clone.
func cloneSteps() *canvas {
	c := draw.New(960, 400, "What happens after you ask for a clone")
	ask := c.Box(30, 86, 150, 96, draw.People, "You", "name the clones and their moments")
	c.Area(220, 30, 500, 212, "One background job per clone")
	docs := c.Box(240, 86, 140, 96, draw.Agent, "1. Documents", "sources and their text")
	know := c.Box(400, 86, 140, 96, draw.Agent, "2. Knowledge", "ontology, facts, reviews")
	find := c.Box(560, 86, 140, 96, draw.Agent, "3. Search", "indexed anew")
	c.Center(470, 218, draw.Small, "The clone says cloning until all three are done")
	ready := c.Box(770, 86, 160, 96, draw.Store, "Ready", "open it from the namespace menu")
	c.Across("", ask.Right(0), docs.X)
	c.Across("", docs.Right(0), know.X)
	c.Across("", know.Right(0), find.X)
	c.Across("", find.Right(0), ready.X)
	failed := c.Box(770, 290, 160, 80, draw.Quiet, "Failed", "start it again under the same name")
	c.Dashed("a step keeps failing", pt{X: 470, Y: 242}, pt{X: 470, Y: 330}, failed.Left(0))
	return c
}

// cloneMomentsPhone is cloneMoments for a phone. Time runs downwards.
func cloneMomentsPhone(p *phone) {
	p.Say(draw.Heading, "support, the namespace you are in")
	learned := func(e [2]string) { p.Box(draw.Store, e[1], "learned on "+e[0]) }
	learned(learnings[0])
	p.Down("15 October")
	p.Area("A clone", func() { p.Box(draw.Store, "support-october", "Globex uses Slack") })
	p.Skip()
	learned(learnings[1])
	p.Down("30 November")
	p.Area("A clone", func() { p.Box(draw.Store, "support-november", "Globex uses Slack", "Acme is on Scale") })
	p.Skip()
	learned(learnings[2])
	p.Say(draw.Body, "Neither clone knows about Teams. That was learned later.")
	p.Box(draw.Plain, "From here on they change apart",
		"An edit or a deletion in one namespace never reaches another.")
}

// cloneStepsPhone is cloneSteps for a phone.
func cloneStepsPhone(p *phone) {
	p.Box(draw.People, "You", "name the clones and their moments")
	p.Down("")
	p.Area("One background job per clone", func() {
		p.Box(draw.Agent, "1. Documents", "sources and their text")
		p.Down("")
		p.Box(draw.Agent, "2. Knowledge", "ontology, facts, reviews")
		p.Down("")
		p.Box(draw.Agent, "3. Search", "indexed anew")
		p.Say(draw.Small, "The clone says cloning until all three are done")
	})
	p.Branch(func() {
		p.Box(draw.Store, "Ready", "open it from the namespace menu")
		p.Box(draw.Quiet, "Failed", "A step keeps failing: start it again under the same name")
	})
}
