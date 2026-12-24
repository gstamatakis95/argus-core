// The diagrams about agents that work with Argus: connecting one, trying and undoing its changes, and how its
// work is tested.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// alone is what core needs around it.
const alone = "One binary on your machine or server. Nothing else is needed."

// connections are the ways to connect an agent, with what each needs.
var connections = [][3]string{
	{"Claude Code", "The plugin", "Tools and a skill that teaches them"},
	{"Cursor, Codex, others", "An address and a token", "The same tools over HTTP"},
	{"An agent on the same machine", "argus mcp", "No server and no token"},
}

// agentConnects shows the three ways to connect an agent.
func agentConnects() *canvas {
	c := draw.New(960, 310, "Three ways to connect an agent to Argus")
	core := c.Box(700, 30, 230, 250, draw.Store, "Argus core", alone)
	for i, x := range connections {
		y := 30 + float64(i)*89
		a := c.Box(30, y, 270, 72, draw.Agent, x[0])
		b := c.Box(360, y, 280, 72, draw.Plain, x[1], x[2])
		c.Across("", a.Right(0), b.X)
		c.Across("", b.Right(0), core.X)
	}
	return c
}

// agentConnectsPhone is agentConnects for a phone.
func agentConnectsPhone(p *phone) {
	for _, x := range connections {
		p.Box(draw.Agent, x[0])
		p.Down("")
		p.Box(draw.Plain, x[1], x[2])
		p.Skip()
	}
	p.Down("")
	p.Box(draw.Store, "Argus core", alone)
}

// counts are what a job of the agent test is scored on.
var counts = [][2]string{
	{"Right", "The answer, or the suggestion that waits"},
	{"Sourced", "Only by facts it has read"},
	{"Calls", "How many it took"},
	{"Tokens", "How much it had to read"},
}

// agentTest shows how the agent test works.
func agentTest() *canvas {
	c := draw.New(960, 380, "The agent test: the same jobs for a script and for a model")
	jobs := c.Box(30, 130, 180, 100, draw.People, "13 jobs", "What was true in spring? This is wrong, fix it.")
	script := c.Box(270, 45, 200, 100, draw.Plain, "A script", "The shortest way that works. Free.")
	model := c.Box(270, 215, 200, 100, draw.Agent, "A model", "Finds its own way, with the skill and without")
	core := c.Box(530, 130, 170, 100, draw.Store, "Argus core", "In memory, with sample data")
	c.Arrow("", jobs.Right(0), pt{X: 240, Y: 180}, pt{X: 240, Y: 95}, script.Left(0))
	c.Arrow("", jobs.Right(0), pt{X: 240, Y: 180}, pt{X: 240, Y: 265}, model.Left(0))
	c.Arrow("", script.Right(0), pt{X: 500, Y: 95}, pt{X: 500, Y: 180}, core.Left(0))
	c.Arrow("", model.Right(0), pt{X: 500, Y: 265}, pt{X: 500, Y: 180}, core.Left(0))
	c.Across("", core.Right(0), 760)
	for i, x := range counts {
		c.Box(760, 20+float64(i)*86, 170, 76, draw.Plain, x[0], x[1])
	}
	return c
}

// agentTestPhone is agentTest for a phone.
func agentTestPhone(p *phone) {
	p.Box(draw.People, "13 jobs", "What was true in spring? This is wrong, fix it.")
	p.Branch(func() {
		p.Box(draw.Plain, "A script", "The shortest way that works. Free.")
		p.Box(draw.Agent, "A model", "Finds its own way, with the skill and without")
	})
	p.Down("")
	p.Box(draw.Store, "Argus core", "In memory, with sample data")
	p.Down("")
	p.Card(draw.Plain, "", counts...)
}

// changing are the steps of a change that an agent tries first.
var changing = [][2]string{
	{"Try it", "preview shows what would change, and nothing does"},
	{"Make it", "The answer holds the call that undoes it"},
	{"Undo it", "Everything is as it was before"},
}

// agentUndo shows a change that is tried, made and undone.
func agentUndo() *canvas {
	c := draw.New(960, 250, "Try a change, make it, undo it")
	var last draw.Rect
	for i, x := range changing {
		b := c.Box(30+float64(i)*320, 30, 260, 90, draw.Agent, x[0], x[1])
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Box(350, 160, 260, 70, draw.Store, "Argus keeps", "What was before")
	return c
}

// agentUndoPhone is agentUndo for a phone.
func agentUndoPhone(p *phone) {
	for i, x := range changing {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Agent, x[0], x[1])
	}
	p.Skip()
	p.Box(draw.Store, "Argus keeps", "What was before")
}
