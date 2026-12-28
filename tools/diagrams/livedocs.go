// The drawings of docs/pages/live-documents.html: what a document is made of, how it stays current, and its versions.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

const (
	livedocName  = "“About Globex”"
	livedocAsks  = "“What to know about Globex before a call.”"
	livedocAlone = "Every section is written on its own, so a change to one leaves the others alone."
	livedocNoLLM = "The check asks no model, so a change that touches nothing costs nothing."
)

// livedocSections are the sections of the example: the title, a sentence of it, and what that rests on.
var livedocSections = [][3]string{
	{"In short", "Globex is on Scale with 379 seats. [1] [2]", "2 facts"},
	{"People", "Ana Silva runs the account. [3]", "1 fact and its quote"},
	{"Open points", "They asked for single sign-on in May. [4]", "1 passage of a call"},
}

// livedocParts puts the description, the written sections and their sources side by side.
func livedocParts() *canvas {
	c := draw.New(960, 390, "You describe a document, and Argus writes it with its sources")
	c.Text(30, 48, draw.Heading, "You say")
	c.Text(290, 48, draw.Heading, "Argus writes")
	c.Text(740, 48, draw.Heading, "It rests on")
	you := c.Box(30, 64, 210, 100, draw.People, livedocName, livedocAsks)
	for i, s := range livedocSections {
		y := 64 + float64(i)*88
		b := c.Box(290, y, 390, 72, draw.Agent, s[0], s[1])
		from := c.Box(740, y, 190, 72, draw.Store, s[2])
		c.Rule(b.Right(0), from.Left(0))
	}
	c.Across("", you.Right(-14), 290)
	c.Box(30, 332, 900, 40, draw.Plain, livedocAlone)
	return c
}

// livedocPartsPhone is livedocParts for a phone.
func livedocPartsPhone(p *phone) {
	p.Say(draw.Heading, "You say")
	p.Box(draw.People, livedocName, livedocAsks)
	p.Down("")
	p.Area("Argus writes", func() {
		for _, s := range livedocSections {
			p.Box(draw.Agent, s[0], s[1], "It rests on "+s[2])
		}
	})
	p.Box(draw.Plain, livedocAlone)
}

// livedocRefresh follows a change of the knowledge to the sections it touches.
func livedocRefresh() *canvas {
	c := draw.New(960, 444, "How a change reaches the text")
	change := c.Box(30, 60, 170, 100, draw.People, "Something changes", "a fact, a source or a review")
	wait := c.Box(250, 60, 170, 100, draw.Agent, "Wait half a minute", "many changes, one check")
	check := c.Box(470, 60, 200, 100, draw.Agent, "Compare", "the sources of each section, then and now")
	same := c.Box(740, 60, 190, 100, draw.Quiet, "All the same", "nothing happens")
	c.Across("", change.Right(0), wait.X)
	c.Across("", wait.Right(0), check.X)
	c.Dashed("", check.Right(0), same.Left(0))
	stale := c.Box(470, 216, 200, 100, draw.Plain, "Out of date", "the page says what changed")
	c.Down("differs", check.Bottom(0), stale.Y)
	own := c.Box(740, 216, 190, 100, draw.People, "Your own words", "stay, with the mark")
	c.Across("", stale.Right(0), own.X)
	write := c.Box(250, 216, 170, 100, draw.Agent, "Write again", "only these sections, within the budget")
	c.Arrow("", stale.Left(0), write.Right(0))
	c.Arrow("", write.Left(0), pt{X: 200, Y: write.Left(0).Y})
	c.Box(30, 216, 170, 100, draw.Store, "Current again", "the old text stays as a version")
	c.Box(30, 356, 900, 58, draw.Plain, livedocNoLLM)
	return c
}

// livedocRefreshPhone is livedocRefresh for a phone.
func livedocRefreshPhone(p *phone) {
	p.Box(draw.People, "Something changes", "a fact, a source or a review")
	p.Down("")
	p.Box(draw.Agent, "Wait half a minute", "many changes, one check")
	p.Down("")
	p.Box(draw.Agent, "Compare", "the sources of each section, then and now")
	p.Branch(func() {
		p.Box(draw.Quiet, "All the same", "nothing happens")
		p.Area("differs", func() {
			p.Box(draw.Plain, "Out of date", "the page says what changed")
			p.Down("")
			p.Box(draw.Agent, "Write again", "only these sections, within the budget")
			p.Down("")
			p.Box(draw.Store, "Current again", "the old text stays as a version")
			p.Skip()
			p.Box(draw.People, "Your own words", "stay, with the mark")
		})
	})
	p.Box(draw.Plain, livedocNoLLM)
}

// livedocTexts are the versions of the example: the day, why it was written, and what it says.
var livedocTexts = [][3]string{
	{"3 March", "first written", "Globex is on Launch."},
	{"9 June", "a fact changed", "Globex is on Scale."},
	{"2 October", "a call was added", "Globex is on Scale and wants to leave."},
}

// livedocVersions sets the versions of a document on a line of time, with the two ways to look back.
func livedocVersions() *canvas {
	c := draw.New(960, 400, "Two ways to look back")
	const line = 170.0
	for i, v := range livedocTexts {
		x := 30 + float64(i)*310
		c.Box(x, 30, 280, 84, draw.Store, v[2], v[1])
		c.Rule(pt{X: x + 140, Y: 114}, pt{X: x + 140, Y: line})
		c.Dot(pt{X: x + 140, Y: line}, draw.Store)
		c.Center(x+140, line+26, draw.Strong, v[0])
	}
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	c.Box(30, 240, 435, 130, draw.Plain, "What did it say on 1 July?",
		"The text of 9 June, word for word as it was kept.")
	c.Box(495, 240, 435, 130, draw.Agent, "How would it read about 1 April?",
		"Written now from the facts that held on that day. It is shown and not kept.")
	return c
}

// livedocVersionsPhone is livedocVersions for a phone. Time runs downwards.
func livedocVersionsPhone(p *phone) {
	for i, v := range livedocTexts {
		if i > 0 {
			p.Down("")
		}
		p.Card(draw.Store, v[2], [2]string{v[0], v[1]})
	}
	p.Skip()
	p.Box(draw.Plain, "What did it say on 1 July?", "The text of 9 June, word for word as it was kept.")
	p.Box(draw.Agent, "How would it read about 1 April?",
		"Written now from the facts that held on that day. It is shown and not kept.")
}
