// The drawings of docs/pages/automations.html: from a change to an action, what a rule says, why no change is missed,
// where the borders are, and how a run can stand.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// ruleActs are the kinds of action.
var ruleActs = [][2]string{
	{"Write", "a log line, a Slack message, a web hook"},
	{"Ask a model", "one question about the change"},
	{"Send an agent", "it searches graph and documents"},
	{"Call a tool", "of a connected MCP server"},
}

// rulesPath follows one change to the message it causes.
func rulesPath() *canvas {
	c := draw.New(960, 310, "From a change in the graph to an action")
	change := c.Box(30, 30, 200, 96, draw.Store, "The graph changes", "Billing was owned by George. Now it is Maria.")
	match := c.Box(273, 30, 200, 96, draw.Agent, "Which rules fit?", "Looked up in memory while the change is saved.")
	run := c.Box(516, 30, 200, 96, draw.Agent, "The rule runs", "Step by step, with waits in between.")
	look := c.Box(759, 30, 171, 96, draw.Agent, "Still true?", "Asked again after every wait.")
	c.Across("", change.Right(0), match.X)
	c.Across("", match.Right(0), run.X)
	c.Across("", run.Right(0), look.X)
	for i, t := range ruleActs {
		c.Box(30+float64(i)*229, 196, 213, 84, draw.Plain, t[0], t[1])
	}
	c.Down("then it acts", pt{X: 844, Y: 126}, 196)
	return c
}

// ruleParts are the parts of a rule file and what they mean.
var ruleParts = []struct {
	tone             draw.Tone
	name, file, says string
}{
	{draw.Store, "When", "schedule: on: one: with:",
		"The kind of change, the class and the property. A condition if you like."},
	{draw.Agent, "Wait", "- pause: wait: PT5M", "Five minutes, thirty days, or a time worked out from the change."},
	{draw.Agent, "Act", "- tell: call: slack-post",
		"One action with its arguments. Values of the change go in with ${ }."},
	{draw.Agent, "Choose", "if: ${ .answer.unsure }", "A step can depend on what an earlier one found."},
}

// rulesFile sets the parts of a rule next to what they mean.
func rulesFile() *canvas {
	c := draw.New(960, 330, "A rule is a small file: when, and then what")
	for i, p := range ruleParts {
		y := 30 + float64(i)*70
		c.Box(30, y, 130, 56, p.tone, p.name)
		c.Box(180, y, 270, 56, draw.People, p.file)
		c.Note(480, y+33, 440, draw.Body, p.says)
	}
	return c
}

// deaths are the three points where a process can die, and what happens then.
var deaths = [][2]string{
	{"Dies before the end?", "Neither was saved. Nothing to do."},
	{"Dies after the save?", "The match waits and is taken at the next start."},
	{"Dies in a step?", "Repeat it if that is safe. If not, ask a person."},
}

// rulesSafe shows what is written before each point where a process can die.
func rulesSafe() *canvas {
	c := draw.New(960, 330, "Why no change is missed, also when a process dies")
	save := c.Area(30, 30, 270, 150, "One transaction")
	c.Box(46, 72, 238, 42, draw.Store, "The new fact")
	c.Box(46, 124, 238, 42, draw.Store, "Rule 7 has to start")
	run := c.Box(375, 72, 230, 94, draw.Store, "A run and its job", "Named after the match, so it is never made twice.")
	step := c.Box(680, 72, 250, 94, draw.Store, "Each step, written down", "Done steps are not done again.")
	c.Across("", pt{X: save.X + save.W, Y: 119}, run.X)
	c.Across("", run.Right(0), step.X)
	for i, t := range []struct{ x, w float64 }{{30, 270}, {375, 230}, {680, 250}} {
		c.Box(t.x, 222, t.w, 82, draw.Quiet, deaths[i][0], deaths[i][1])
		c.Rule(pt{X: t.x + t.w/2, Y: []float64{180, 166, 166}[i]}, pt{X: t.x + t.w/2, Y: 222})
	}
	return c
}

// rulesBorders shows the two interfaces of the rules service.
func rulesBorders() *canvas {
	c := draw.New(960, 370, "The rules service touches the graph and the world through two small interfaces")
	graph := c.Box(30, 126, 200, 118, draw.Store, "The graph", "facts, things and the words of the ontology")
	c.Area(330, 30, 300, 310, "The rules service")
	c.Box(350, 74, 260, 76, draw.Agent, "Rules", "text, versions, who changed what")
	c.Box(350, 162, 260, 76, draw.Agent, "Runs", "steps, waits, questions for you")
	c.Box(350, 250, 260, 76, draw.Store, "Connections", "addresses, and keys kept encrypted")
	acts := c.Area(730, 30, 200, 310, "Actions")
	for i, t := range []string{"log", "webhook", "slack-post", "ask-model", "investigate", "MCP tools"} {
		c.Box(746, 70+float64(i)*43, 168, 36, draw.Plain, t)
	}
	c.Across("Graph", pt{X: 330, Y: 185}, graph.X+graph.W)
	c.Across("Action", pt{X: 630, Y: 185}, acts.X)
	return c
}

// runEnds are the ways a run can stand after waiting.
var runEnds = []struct {
	tone       draw.Tone
	name, says string
}{
	{draw.Store, "Done", "Every step is through."},
	{draw.Quiet, "Not needed", "The change was taken back while the rule waited."},
	{draw.Quiet, "Failed", "A step was refused. Try again when it is repaired."},
	{draw.People, "Needs you", "Nobody knows whether a message went out. You say: it did, or send it again."},
}

// rulesStates shows how a run can stand and what a person can do about it.
func rulesStates() *canvas {
	c := draw.New(960, 330, "How a run can stand")
	wait := c.Box(30, 126, 190, 78, draw.Agent, "Waiting", "for a time, or for its turn")
	for i, e := range runEnds {
		y := 30 + float64(i)*70
		b := c.Box(330, y, 600, 58, e.tone, e.name, e.says)
		c.Arrow("", wait.Right(0), pt{X: 275, Y: 165}, pt{X: 275, Y: y + 29}, b.Left(0))
	}
	return c
}

// rulesPathPhone is rulesPath for a phone.
func rulesPathPhone(p *phone) {
	p.Box(draw.Store, "The graph changes", "Billing was owned by George. Now it is Maria.")
	p.Down("")
	p.Box(draw.Agent, "Which rules fit?", "Looked up in memory while the change is saved.")
	p.Down("")
	p.Box(draw.Agent, "The rule runs", "Step by step, with waits in between.")
	p.Down("")
	p.Box(draw.Agent, "Still true?", "Asked again after every wait.")
	p.Say(draw.Small, "then it acts")
	for _, a := range ruleActs {
		p.Box(draw.Plain, a[0], a[1])
	}
}

// rulesFilePhone is rulesFile for a phone.
func rulesFilePhone(p *phone) {
	for _, part := range ruleParts {
		p.Area(part.name, func() {
			p.Box(draw.People, part.file)
			p.Say(draw.Body, part.says)
		})
	}
}

// rulesSafePhone is rulesSafe for a phone.
func rulesSafePhone(p *phone) {
	p.Area("One transaction", func() {
		p.Pair(draw.Store, []string{"The new fact"}, []string{"Rule 7 has to start"})
	})
	p.Box(draw.Quiet, deaths[0][0], deaths[0][1])
	p.Down("")
	p.Box(draw.Store, "A run and its job", "Named after the match, so it is never made twice.")
	p.Box(draw.Quiet, deaths[1][0], deaths[1][1])
	p.Down("")
	p.Box(draw.Store, "Each step, written down", "Done steps are not done again.")
	p.Box(draw.Quiet, deaths[2][0], deaths[2][1])
}

// rulesBordersPhone is rulesBorders for a phone.
func rulesBordersPhone(p *phone) {
	p.Area("The rules service", func() {
		p.Box(draw.Agent, "Rules", "text, versions, who changed what")
		p.Box(draw.Agent, "Runs", "steps, waits, questions for you")
		p.Box(draw.Store, "Connections", "addresses, and keys kept encrypted")
	})
	p.Down("through the interface Graph")
	p.Box(draw.Store, "The graph", "facts, things and the words of the ontology")
	p.Skip()
	p.Box(draw.Agent, "The rules service")
	p.Down("through the interface Action")
	p.Area("Actions", func() {
		p.Pair(draw.Plain, []string{"log"}, []string{"webhook"})
		p.Pair(draw.Plain, []string{"slack-post"}, []string{"ask-model"})
		p.Pair(draw.Plain, []string{"investigate"}, []string{"MCP tools"})
	})
}

// rulesStatesPhone is rulesStates for a phone.
func rulesStatesPhone(p *phone) {
	p.Box(draw.Agent, "Waiting", "for a time, or for its turn")
	p.Branch(func() {
		for _, e := range runEnds {
			p.Box(e.tone, e.name, e.says)
		}
	})
}
