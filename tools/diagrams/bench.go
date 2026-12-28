// The drawings of benchmarks/README.md: the loop of one change, several loops at once, and
// questions about long conversations.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// benchLoop goes round once: change, score, compare, decide.
func benchLoop() *canvas {
	c := draw.New(960, 390, "The loop: change the code, run make bench, read what moved")
	edit := c.Box(30, 40, 190, 96, draw.People, "Change the code", "you, or an agent working for you")
	run := c.Box(280, 40, 190, 96, draw.Agent, "make bench", "scores the change in about 5 seconds")
	diff := c.Box(530, 40, 400, 96, draw.Agent, "Compare",
		"every score of this run with the same score in benchmarks/results")
	c.Across("", edit.Right(0), run.X)
	c.Across("", run.Right(0), diff.X)
	worse := c.Box(280, 236, 190, 96, draw.Plain, "Something got worse", "exit code 1, with the scores that dropped")
	same := c.Box(530, 236, 185, 96, draw.Plain, "Nothing moved", "exit code 0, safe to commit")
	better := c.Box(745, 236, 185, 96, draw.Store, "Something got better", "make bench-save, then commit both")
	c.Arrow("", pt{X: 575, Y: 136}, pt{X: 575, Y: 186}, pt{X: 375, Y: 186}, worse.Top(0))
	c.Down("", pt{X: same.X + same.W/2, Y: 136}, same.Y)
	c.Down("", pt{X: better.X + better.W/2, Y: 136}, better.Y)
	c.Arrow("fix it and go again", worse.Left(0), pt{X: 125, Y: 284}, pt{X: 125, Y: 136})
	c.Text(30, 366, draw.Small,
		"No server, no model and no download. The same code always gives the same scores.")
	return c
}

// ideas are what the agents of the example try.
var ideas = []string{"stricter merging", "another way to read dates", "a new review order"}

// benchSideBySide shows agents that each try something in a checkout of their own.
func benchSideBySide() *canvas {
	c := draw.New(960, 370, "Several agents trying different ideas at the same time")
	start := c.Box(30, 129, 160, 80, draw.Store, "Your branch", "with its committed scores")
	pick := c.Box(770, 129, 160, 80, draw.People, "You", "keep the idea that scored best")
	c.Rule(pt{X: 190, Y: 169}, pt{X: 225, Y: 169})
	c.Rule(pt{X: 735, Y: 60}, pt{X: 735, Y: 278})
	c.Rule(pt{X: 225, Y: 60}, pt{X: 225, Y: 278})
	for i, idea := range ideas {
		y := 30 + float64(i)*109
		c.Box(260, y, 210, 60, draw.Quiet, "../argus-"+string(rune('a'+i)), "a checkout of its own")
		c.Box(500, y, 200, 60, draw.Agent, "make bench", idea)
		c.Across("", pt{X: 225, Y: y + 30}, 260)
		c.Across("", pt{X: 470, Y: y + 30}, 500)
		c.Rule(pt{X: 700, Y: y + 30}, pt{X: 735, Y: y + 30})
	}
	c.Across("", pt{X: 735, Y: start.Y + 40}, pick.X)
	c.Text(30, 346, draw.Small,
		"Each run keeps its data in its own memory, so the loops never wait for or disturb each other.")
	return c
}

// benchLoopPhone is benchLoop for a phone.
func benchLoopPhone(p *phone) {
	p.Narrow()
	edit := p.Box(draw.People, "Change the code", "you, or an agent working for you")
	p.Down("")
	p.Box(draw.Agent, "make bench", "scores the change in about 5 seconds")
	p.Down("")
	p.Box(draw.Agent, "Compare", "every score of this run with the same score in benchmarks/results")
	p.Branch(func() {
		p.Box(draw.Plain, "Something got worse",
			"exit code 1, with the scores that dropped. Fix it and go again.")
		p.Back(edit)
		p.Box(draw.Plain, "Nothing moved", "exit code 0, safe to commit")
		p.Box(draw.Store, "Something got better", "make bench-save, then commit both")
	})
	p.Say(draw.Small, "No server, no model and no download. The same code always gives the same scores.")
}

// benchSideBySidePhone is benchSideBySide for a phone.
func benchSideBySidePhone(p *phone) {
	p.Box(draw.Store, "Your branch", "with its committed scores")
	p.Branch(func() {
		for i, idea := range ideas {
			p.Box(draw.Agent, "../argus-"+string(rune('a'+i)), "a checkout of its own", "make bench: "+idea)
		}
	})
	p.Down("all three")
	p.Box(draw.People, "You", "keep the idea that scored best")
	p.Say(draw.Small, "Each run keeps its data in its own memory, so the loops never wait for or disturb each other.")
}

// benchLoCoMo shows a conversation going in chat by chat, and the questions about it.
func benchLoCoMo() *canvas {
	c := draw.New(960, 330, "Argus reads a long conversation, then answers questions about it")
	chats := c.Box(30, 40, 190, 96, draw.Plain, "Chats", "one after the other, in the order of their dates")
	learn := c.Box(290, 40, 280, 96, draw.Agent, "Argus learns",
		"classes and properties first, then facts, after every chat")
	known := c.Box(640, 40, 290, 96, draw.Store, "Ontology and facts", "their number is written down after each chat")
	c.Across("", chats.Right(0), learn.X)
	c.Across("", learn.Right(0), known.X)
	ask := c.Box(640, 200, 290, 96, draw.Agent, "Argus answers", "every question once, as on the Ask screen")
	judge := c.Box(290, 200, 280, 96, draw.Agent, "Answer tests", "a model holds each answer against the expected one")
	report := c.Box(30, 200, 190, 96, draw.People, "Report", "the score, why answers failed, how the ontology grew")
	c.Down("", known.Bottom(0), ask.Y)
	c.Arrow("", ask.Left(0), judge.Right(0))
	c.Arrow("", judge.Left(0), report.Right(0))
	return c
}

// benchLoCoMoPhone is benchLoCoMo for a phone.
func benchLoCoMoPhone(p *phone) {
	p.Box(draw.Plain, "Chats", "one after the other, in the order of their dates")
	p.Down("")
	p.Box(draw.Agent, "Argus learns", "classes and properties first, then facts, after every chat")
	p.Down("")
	p.Box(draw.Store, "Ontology and facts", "their number is written down after each chat")
	p.Down("")
	p.Box(draw.Agent, "Argus answers", "every question once, as on the Ask screen")
	p.Down("")
	p.Box(draw.Agent, "Answer tests", "a model holds each answer against the expected one")
	p.Down("")
	p.Box(draw.People, "Report", "the score, why answers failed, how the ontology grew")
}
