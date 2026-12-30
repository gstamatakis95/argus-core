// The diagrams about using what is there: the map of all features, correcting a fact, changing the ontology, history,
// and the files to take away.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// part is one box of a drawing: its colour, its name and what it says.
type part struct {
	tone       draw.Tone
	name, text string
}

// featureFlow is the way of the work through the features, from a source to a checked answer.
var featureFlow = []part{
	{draw.Source, "Bring it in", "Files, calls, spreadsheets, JSON, large loads, Kafka"},
	{draw.Agent, "Argus builds", "Ontology, facts, upkeep, clusters, taxonomies"},
	{draw.Store, "Find answers", "Ask, graph, time travel, live documents, reasoner, SPARQL"},
	{draw.People, "Keep it right", "Review, merging, glossary, alerts, automations, history"},
}

// featureBase is what carries all of that.
var featureBase = []part{
	{draw.Plain, "Agents and people", "MCP for your agents. Teams, roles and sign-in for everybody"},
	{draw.Plain, "Run it your way", "One program. Any model or none. Parts you can replace"},
}

// featuresMap shows all features in the order of the work.
func featuresMap() *canvas {
	c := draw.New(960, 390, "Every feature, in the order of the work")
	for i, s := range featureFlow {
		x := 30 + float64(i)*232
		c.Box(x, 40, 204, 124, s.tone, s.name, s.text)
		if i > 0 {
			c.Across("", pt{X: x - 28, Y: 102}, x)
		}
	}
	c.Arrow("Corrections teach it", pt{X: 828, Y: 164}, pt{X: 828, Y: 220}, pt{X: 364, Y: 220}, pt{X: 364, Y: 164})
	for i, s := range featureBase {
		c.Box(30+float64(i)*464, 270, 436, 84, s.tone, s.name, s.text)
	}
	return c
}

// featuresMapPhone is featuresMap for a phone.
func featuresMapPhone(p *phone) {
	for i, s := range featureFlow {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Say(draw.Small, "Corrections teach it")
	p.Skip()
	for _, s := range featureBase {
		p.Box(s.tone, s.name, s.text)
	}
}

// correctParts are the wrong fact, the person, and the three things that a correction does.
var correctParts = []part{
	{draw.Agent, "Globex, plan: Starter", "read by an agent, and wrong"},
	{draw.People, "You edit it", "The plan is Growth"},
	{draw.Store, "Globex, plan: Growth", "Counts at once, and is locked against the agents"},
	{draw.Quiet, "Globex, plan: Starter", "Kept as rejected, with who said so and why"},
	{draw.Agent, "The agents learn", "The same words are not read the old way again"},
}

// correctFact shows what one correction does.
func correctFact() *canvas {
	c := draw.New(960, 320, "What happens when you correct a fact")
	s := correctParts
	wrong := c.Box(30, 116, 250, 88, s[0].tone, s[0].name, s[0].text)
	you := c.Box(340, 116, 200, 88, s[1].tone, s[1].name, s[1].text)
	c.Across("", wrong.Right(0), you.X)
	for i, b := range s[2:] {
		to := c.Box(620, 24+float64(i)*96, 310, 80, b.tone, b.name, b.text)
		if i == 1 {
			c.Across("", you.Right(0), to.X)
			continue
		}
		c.Arrow("", you.Right(0), pt{X: 580, Y: 160}, pt{X: 580, Y: to.Left(0).Y}, to.Left(0))
	}
	return c
}

// correctFactPhone is correctFact for a phone.
func correctFactPhone(p *phone) {
	for i, s := range correctParts {
		if i == 1 || i == 2 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
}

// changeWays are the three ways to a new version of the ontology.
var changeWays = []part{
	{draw.Agent, "Agents find it", "A new kind of thing that enough texts speak for"},
	{draw.People, "You edit it", "On the map, in plain words or over the API"},
	{draw.People, "The team decides", "A proposal with its effect, a discussion and votes"},
}

// changeEnd is what each of them leads to.
var changeEnd = []part{
	{draw.Store, "A new version", "with who, when and why"},
	{draw.Store, "The data follows", "Entities and facts move. What no longer fits waits for a look"},
}

// ontologyWays shows how the ontology changes.
func ontologyWays() *canvas {
	c := draw.New(960, 330, "Three ways to change the ontology")
	version := c.Box(410, 112, 210, 84, changeEnd[0].tone, changeEnd[0].name, changeEnd[0].text)
	for i, s := range changeWays {
		b := c.Box(30, 24+float64(i)*92, 310, 76, s.tone, s.name, s.text)
		if i == 1 {
			c.Across("", b.Right(0), version.X)
			continue
		}
		c.Arrow("", b.Right(0), pt{X: 375, Y: b.Right(0).Y}, pt{X: 375, Y: 154}, version.Left(0))
	}
	data := c.Box(690, 104, 240, 100, changeEnd[1].tone, changeEnd[1].name, changeEnd[1].text)
	c.Across("", version.Right(0), data.X)
	c.Text(410, 296, draw.Small, "Undo makes one more version, and the data goes back with it.")
	return c
}

// ontologyWaysPhone is ontologyWays for a phone.
func ontologyWaysPhone(p *phone) {
	for _, s := range changeWays {
		p.Box(s.tone, s.name, s.text)
	}
	for _, s := range changeEnd {
		p.Down("")
		p.Box(s.tone, s.name, s.text)
	}
	p.Say(draw.Small, "Undo makes one more version, and the data goes back with it.")
}

// logViews are the views of the History screen.
var logViews = []part{
	{draw.Plain, "Ontology versions", "What did each version change?"},
	{draw.Plain, "Compare two versions", "What is different between them?"},
	{draw.Plain, "All changes", "What did agents and people do?"},
	{draw.Plain, "What people did", "Who did what?"},
}

// logParts are who writes the record, and the record.
var logParts = []part{
	{draw.Agent, "Agents", "read, join and end facts"},
	{draw.People, "People", "correct, merge and decide"},
	{draw.Store, "One record of changes", "Who, when, why, and what it was before. Lines are added, never erased"},
}

// historyViews shows that all views of history read one record.
func historyViews() *canvas {
	c := draw.New(960, 360, "One record of every change, seen four ways")
	agents := c.Box(30, 60, 220, 76, logParts[0].tone, logParts[0].name, logParts[0].text)
	people := c.Box(30, 176, 220, 76, logParts[1].tone, logParts[1].name, logParts[1].text)
	log := c.Box(320, 60, 250, 192, logParts[2].tone, logParts[2].name, logParts[2].text)
	c.Across("", agents.Right(0), log.X)
	c.Across("", people.Right(0), log.X)
	c.Arrow("", log.Right(0), pt{X: 610, Y: 156}, pt{X: 650, Y: 156})
	area := c.Area(650, 20, 280, 324, "History")
	for i, s := range logViews {
		c.Box(area.X+16, 54+float64(i)*70, 248, 62, s.tone, s.name, s.text)
	}
	c.Text(30, 310, draw.Small, "Undo adds a line of its own, so it can be undone too.")
	return c
}

// historyViewsPhone is historyViews for a phone.
func historyViewsPhone(p *phone) {
	p.Box(logParts[0].tone, logParts[0].name, logParts[0].text)
	p.Box(logParts[1].tone, logParts[1].name, logParts[1].text)
	p.Down("")
	p.Box(logParts[2].tone, logParts[2].name, logParts[2].text)
	p.Down("")
	p.Area("History", func() {
		for _, s := range logViews {
			p.Box(s.tone, s.name, s.text)
		}
	})
	p.Say(draw.Small, "Undo adds a line of its own, so it can be undone too.")
}

// takeAways pair a need with the files that serve it.
var takeAways = [][2]part{
	{
		{draw.People, "Open a list in a spreadsheet", ""},
		{draw.Plain, "CSV, JSON Lines", "entities, facts, the glossary"},
	},
	{{draw.People, "Fill a graph database", ""}, {draw.Plain, "Turtle, JSON-LD", "entities and facts"}},
	{{draw.People, "Check data from elsewhere", ""}, {draw.Plain, "SHACL, JSON Schema", "the rules of the ontology"}},
	{{draw.People, "Share the ontology", ""}, {draw.Plain, "OWL, LinkML, SSSOM", "with its matches to standards"}},
	{{draw.People, "Keep everything", ""}, {draw.Plain, "Turtle with history", "every version, with its dates"}},
}

// takeAway shows which file fits which need.
func takeAway() *canvas {
	c := draw.New(960, 430, "Which file to take for what")
	argus := c.Box(30, 40, 170, 354, draw.Store, "Your graph in Argus",
		"Ontology, entities, facts, and their whole past")
	for i, s := range takeAways {
		y := 40 + float64(i)*74
		file := c.Box(270, y, 290, 58, s[1].tone, s[1].name, s[1].text)
		need := c.Box(630, y, 300, 58, s[0].tone, s[0].name)
		c.Across("", pt{X: argus.X + argus.W, Y: y + 29}, file.X)
		c.Across("", file.Right(0), need.X)
	}
	return c
}

// takeAwayPhone is takeAway for a phone.
func takeAwayPhone(p *phone) {
	p.Box(draw.Store, "Your graph in Argus",
		"Ontology, entities, facts, and their whole past")
	p.Down("")
	for _, s := range takeAways {
		p.Card(draw.Plain, s[0].name, [2]string{s[1].name, s[1].text})
	}
}
