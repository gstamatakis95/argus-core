// The diagrams of docs/review.md: corrections, the order of the queue, what agents suggest, and alerts.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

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
