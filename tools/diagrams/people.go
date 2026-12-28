// The diagrams of docs/pages/review.html: corrections, the order of the queue, what agents suggest, and alerts.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// verdicts are what a person can say about a fact, and what follows.
var verdicts = []struct {
	say, name, means string
	tone             draw.Tone
}{
	{"“That is right.”", "Accepted", "Live and locked. Agents leave it alone.", draw.Store},
	{"“Almost, it is Scale.”", "Reviewed", "Live and locked, with the person's value.", draw.Store},
	{"“That is wrong.”", "Rejected", "Gone from view, kept for the record. Agents may not add it again.",
		draw.Quiet},
}

// review shows the four review statuses and what each means for the agents.
func review() *canvas {
	c := draw.New(960, 350, "A fact is live from the start, and a person's verdict decides what agents may still do")
	live := c.Box(30, 136, 230, 78, draw.Agent, "Unreviewed", "live, written by an agent, may still change")
	for i, v := range verdicts {
		y := 30 + float64(i)*106
		say := c.Box(330, y, 230, 78, draw.People, v.say)
		c.Box(630, y, 300, 78, v.tone, v.name, v.means)
		c.Arrow("", live.Right(0), pt{X: 295, Y: 175}, pt{X: 295, Y: y + 39}, say.Left(0))
		c.Across("", say.Right(0), 630)
	}
	return c
}

// learning is the loop that orders the review queue.
func learning() *canvas {
	c := draw.New(960, 280, "Each verdict teaches Argus which facts to show next")
	a := c.Box(30, 30, 260, 86, draw.Agent, "Score every open fact",
		"How likely is it wrong, and how much depends on it?")
	b := c.Box(350, 30, 260, 86, draw.Plain, "Show the most useful one", "Now and then a random one, as a spot check.")
	p := c.Box(670, 30, 260, 86, draw.People, "A person decides", "Accept, edit or reject. It takes a few seconds.")
	c.Across("", a.Right(0), b.X)
	c.Across("", b.Right(0), p.X)
	l := c.Box(350, 176, 260, 74, draw.Store, "Learn from the verdict", "Facts like this one get a new score.")
	c.Arrow("", p.Bottom(0), pt{X: 800, Y: 213}, l.Right(0))
	c.Arrow("", l.Left(0), pt{X: 160, Y: 213}, a.Bottom(0))
	return c
}

// suggestions follows a suggestion of an agent to a person's yes or no.
func suggestions() *canvas {
	c := draw.New(960, 300, "An agent suggests a fact, and a person accepts or rejects it")
	agent := c.Box(30, 101, 200, 96, draw.Agent, "An agent", "suggests a fact, or reports a wrong answer")
	wait := c.Box(290, 101, 200, 96, draw.Plain, "Waiting", "The graph does not change. Nobody sees it as a fact.")
	you := c.Box(550, 101, 130, 96, draw.People, "You decide")
	yes := c.Box(740, 25, 190, 96, draw.Store, "Accepted", "In the graph, locked, with the agent's name on it.")
	no := c.Box(740, 177, 190, 96, draw.Quiet, "Rejected", "No fact changes. It does not come back.")
	c.Across("", agent.Right(0), wait.X)
	c.Across("", wait.Right(0), you.X)
	c.Arrow("", you.Right(0), pt{X: 710, Y: 149}, pt{X: 710, Y: 73}, yes.Left(0))
	c.Arrow("", you.Right(0), pt{X: 710, Y: 149}, pt{X: 710, Y: 225}, no.Left(0))
	return c
}

// alerts shows how one change finds the people who care.
func alerts() *canvas {
	c := draw.New(960, 330, "How a change in the graph reaches the people who care about it")
	src := c.Box(30, 126, 240, 78, draw.Store, "Something changed", "A new version of a fact is in the version log.")
	kinds := c.Area(330, 30, 260, 270, "What kind of change?")
	for i, t := range [][2]string{
		{"Contradiction", "a newer source disagrees"},
		{"Ending", "its end date is near"},
		{"Change", "a new value or a new name"},
	} {
		c.Box(346, 70+float64(i)*74, 228, 62, draw.Agent, t[0], t[1])
	}
	c.Across("", src.Right(0), kinds.X)
	for i, t := range [][2]string{
		{"Whoever watches it", "the entity, its class or a property"},
		{"Whoever confirmed it", "their word may be out of date"},
		{"Whoever owns it", "or has it assigned"},
	} {
		y := 30 + float64(i)*96
		c.Box(660, y, 270, 78, draw.People, t[0], t[1])
		c.Across("", pt{X: 590, Y: y + 39}, 660)
	}
	return c
}

// reviewPhone is review for a phone.
func reviewPhone(p *phone) {
	p.Box(draw.Agent, "Unreviewed", "live, written by an agent, may still change")
	p.Branch(func() {
		for _, v := range verdicts {
			p.Box(draw.People, v.say)
			p.Down("")
			p.Box(v.tone, v.name, v.means)
		}
	})
}

// learningPhone is learning for a phone.
func learningPhone(p *phone) {
	p.Narrow()
	first := p.Box(draw.Agent, "Score every open fact", "How likely is it wrong, and how much depends on it?")
	p.Down("")
	p.Box(draw.Plain, "Show the most useful one", "Now and then a random one, as a spot check.")
	p.Down("")
	p.Box(draw.People, "A person decides", "Accept, edit or reject. It takes a few seconds.")
	p.Down("")
	p.Box(draw.Store, "Learn from the verdict", "Facts like this one get a new score.")
	p.Back(first)
}

// suggestionsPhone is suggestions for a phone.
func suggestionsPhone(p *phone) {
	p.Box(draw.Agent, "An agent", "suggests a fact, or reports a wrong answer")
	p.Down("")
	p.Box(draw.Plain, "Waiting", "The graph does not change. Nobody sees it as a fact.")
	p.Down("")
	p.Box(draw.People, "You decide")
	p.Branch(func() {
		p.Box(draw.Store, "Accepted", "In the graph, locked, with the agent's name on it.")
		p.Box(draw.Quiet, "Rejected", "No fact changes. It does not come back.")
	})
}

// alertsPhone is alerts for a phone.
func alertsPhone(p *phone) {
	p.Box(draw.Store, "Something changed", "A new version of a fact is in the version log.")
	p.Down("")
	p.Area("What kind of change?", func() {
		p.Box(draw.Agent, "Contradiction", "a newer source disagrees")
		p.Box(draw.Agent, "Ending", "its end date is near")
		p.Box(draw.Agent, "Change", "a new value or a new name")
	})
	p.Branch(func() {
		p.Box(draw.People, "Whoever watches it", "the entity, its class or a property")
		p.Box(draw.People, "Whoever confirmed it", "their word may be out of date")
		p.Box(draw.People, "Whoever owns it", "or has it assigned")
	})
}

// builds are the steps of an agent that builds the graph, up to what a person sees.
var builds = [][2]string{
	{"Reads a page", "one that is there, or one it adds"},
	{"Hands in facts", "each with the words that say it"},
}

// kept is what a person can do with a fact of an agent, and what follows.
var kept = [][2]string{
	{"You accept or correct it", "Yours and locked. Agents work around it."},
	{"You have no time", "It goes on counting, marked as not reviewed."},
}

// agentBuilds shows an agent that adds facts on its own, and what a person's word does to them.
func agentBuilds() *canvas {
	c := draw.New(960, 330, "An agent builds the graph on its own, and a person's word stays")
	agent := c.Area(30, 40, 230, 250, "Your agent")
	for i, b := range builds {
		c.Box(46, 84+float64(i)*98, 198, 82, draw.Agent, b[0], b[1])
	}
	c.Down("", pt{X: 145, Y: 166}, 182)
	live := c.Box(400, 109, 220, 112, draw.Store, "Live at once", "not reviewed yet, recorded as “Hermes, for Dana”")
	c.Across("quotes checked", agent.Right(0), live.X)
	for i, k := range kept {
		y := 40 + float64(i)*134
		tone := []draw.Tone{draw.People, draw.Plain}[i]
		box := c.Box(690, y, 240, 116, tone, k[0], k[1])
		c.Arrow("", live.Right(0), pt{X: 655, Y: 165}, pt{X: 655, Y: y + 58}, box.Left(0))
	}
	return c
}

// agentBuildsPhone is agentBuilds for a phone.
func agentBuildsPhone(p *phone) {
	p.Area("Your agent", func() {
		for _, b := range builds {
			p.Box(draw.Agent, b[0], b[1])
		}
	})
	p.Down("quotes checked")
	p.Box(draw.Store, "Live at once", "not reviewed yet, recorded as “Hermes, for Dana”")
	p.Branch(func() {
		p.Box(draw.People, kept[0][0], kept[0][1])
		p.Box(draw.Plain, kept[1][0], kept[1][1])
	})
}

// agentWays are what an agent does, what comes of it, and what is left for a person.
var agentWays = [][3]string{
	{"Asks", "It reads the graph and gets the sources with each answer.", "Nothing to do."},
	{"Suggests", "The graph does not change. The suggestion waits.", "You accept or reject it."},
	{"Changes", "It is live at once, under the agent's name.", "You can correct or undo it."},
}

// agentTones are the colours of what comes of it.
var agentTones = []draw.Tone{draw.Store, draw.Plain, draw.Store}

// agentWaysWide shows the three things an agent does and what is left for a person.
func agentWaysWide() *canvas {
	c := draw.New(960, 330, "An agent asks, suggests or changes")
	agent := c.Box(30, 127, 170, 76, draw.Agent, "Your agent", "its role decides")
	for i, w := range agentWays {
		y := 30 + float64(i)*96
		way := c.Box(260, y, 130, 78, draw.Agent, w[0])
		if i == 1 {
			c.Across("", agent.Right(0), way.X)
		} else {
			c.Arrow("", agent.Right(0), pt{X: 230, Y: 165}, pt{X: 230, Y: y + 39}, way.Left(0))
		}
		out := c.Box(450, y, 250, 78, agentTones[i], "", w[1])
		c.Across("", way.Right(0), out.X)
		you := c.Box(760, y, 170, 78, draw.People, "", w[2])
		c.Across("", out.Right(0), you.X)
	}
	return c
}

// agentWaysPhone is agentWaysWide for a phone.
func agentWaysPhone(p *phone) {
	p.Box(draw.Agent, "Your agent", "its role decides")
	p.Branch(func() {
		for i, w := range agentWays {
			p.Box(draw.Agent, w[0])
			p.Down("")
			p.Box(agentTones[i], "", w[1])
			p.Down("")
			p.Box(draw.People, "", w[2])
			p.Skip()
		}
	})
}

// agentChecks shows that a person's click and an agent's operation go through the same checks.
func agentChecks() *canvas {
	c := draw.New(960, 320, "A person and an agent go through the same checks")
	person := c.Box(30, 40, 200, 86, draw.People, "A person", "clicks on the workbench")
	agent := c.Box(30, 194, 200, 86, draw.Agent, "An agent", "runs an operation over MCP")
	door := c.Area(310, 30, 300, 260, "One door")
	for i, t := range [][2]string{
		{"Who is it?", "the token they came with"},
		{"May they?", "their role in the namespace"},
		{"Does it fit?", "limits and valid values"},
	} {
		c.Box(326, 70+float64(i)*72, 268, 60, draw.Plain, t[0], t[1])
	}
	c.Across("", person.Right(0), door.X)
	c.Across("", agent.Right(0), door.X)
	yes := c.Box(690, 40, 240, 86, draw.Store, "Done", "and kept under their name")
	no := c.Box(690, 194, 240, 86, draw.Quiet, "Refused", "with the reason")
	c.Across("", pt{X: door.X + door.W, Y: 83}, yes.X)
	c.Dashed("", pt{X: door.X + door.W, Y: 237}, no.Left(0))
	return c
}

// agentChecksPhone is agentChecks for a phone.
func agentChecksPhone(p *phone) {
	p.Pair(draw.Plain, []string{"A person", "clicks on the workbench"},
		[]string{"An agent", "runs an operation over MCP"})
	p.Down("")
	p.Area("One door", func() {
		p.Box(draw.Plain, "Who is it?", "the token they came with")
		p.Box(draw.Plain, "May they?", "their role in the namespace")
		p.Box(draw.Plain, "Does it fit?", "limits and valid values")
	})
	p.Branch(func() {
		p.Box(draw.Store, "Done", "and kept under their name")
		p.Box(draw.Quiet, "Refused", "with the reason")
	})
}
