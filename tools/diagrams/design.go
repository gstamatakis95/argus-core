// The drawings of docs/pages/design.html: which screens serve which job, what a screen is made of, when the workbench
// asks, and how a person works through a list, and how a control without a test is found. The first is in
// docs/pages/workbench.html too.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// screenJobs sorts the screens of the workbench by the job a person came to do.
var screenJobs = []struct {
	job     string
	tone    draw.Tone
	screens [][2]string
}{
	{"Get data in", draw.Source, [][2]string{
		{"Overview", "what to do next"}, {"Sources, Records", "files and their fields"},
		{"Connect an agent", "a name and a token"}, {"Automations", "rules that act"}}},
	{"Check it", draw.People, [][2]string{
		{"Review", "what to check next"}, {"Inbox", "what waits for you"},
		{"Quality", "how far you are"}, {"History", "who changed what"}}},
	{"Find an answer", draw.Agent, [][2]string{
		{"Ask", "in plain words"}, {"Entities, Facts", "every single thing"},
		{"Graph, Timeline", "in pictures"}, {"Clusters, Live documents", "groups and pages"}}},
	{"Shape the ontology", draw.Store, [][2]string{
		{"Map, Glossary", "the kinds and links"}, {"Merge", "two that are one"},
		{"Standards", "words of others"}, {"Proposals", "talked over first"}}},
	{"Set up the team", draw.Plain, [][2]string{
		{"People", "who looks after what"}, {"Teams and roles", "what each may do"},
		{"Guidance", "what models are told"}, {"Discussions", "what was said"}}},
}

// screens is the map of the workbench.
func screens() *canvas {
	c := draw.New(960, 442, "The screens of the workbench, by the job you came to do")
	for i, g := range screenJobs {
		x := 20 + float64(i)*186
		c.Area(x, 30, 176, 392, g.job)
		for j, s := range g.screens {
			c.Box(x+8, 74+float64(j)*86, 160, 78, g.tone, s[0], s[1])
		}
	}
	return c
}

// screensPhone is screens for a phone.
func screensPhone(p *phone) {
	for _, g := range screenJobs {
		p.Area(g.job, func() { p.Card(g.tone, "", g.screens...) })
	}
}

// layersOfScreen are the parts of a screen from top to bottom.
var layersOfScreen = [][2]string{
	{"Tabs", "The screens that share one place in the menu"},
	{"Header", "One title, one sentence, and the main action at the right"},
	{"Filters", "One row. They stay in the address, so a link shows the same list"},
	{"Content", "The list, the picture or the page. Or it says what is missing and how it gets here"},
}

// screenParts is what every screen is made of.
func screenParts() *canvas {
	c := draw.New(960, 412, "The parts of a screen, from top to bottom")
	c.Box(30, 30, 190, 352, draw.Plain, "Menu", "18 places in the order of the work")
	for i, l := range layersOfScreen {
		c.Box(240, 30+float64(i)*91, 440, 79, draw.Store, l[0], l[1])
	}
	c.Box(700, 30, 230, 170, draw.Agent, "Drawer", "One fact or quote, next to the list it came from")
	c.Box(700, 212, 230, 170, draw.People, "Message", "What just happened, with Undo")
	return c
}

// screenPartsPhone is screenParts for a phone.
func screenPartsPhone(p *phone) {
	p.Box(draw.Plain, "Menu", "18 places in the order of the work")
	for _, l := range layersOfScreen {
		p.Box(draw.Store, l[0], l[1])
	}
	p.Box(draw.Agent, "Drawer", "One fact or quote, next to the list it came from")
	p.Box(draw.People, "Message", "What just happened, with Undo")
}

// actOrAsk is the one question that decides whether the workbench asks first.
func actOrAsk() *canvas {
	c := draw.New(960, 270, "Can it be undone? Then act at once. If not, ask first.")
	c.Box(30, 90, 200, 90, draw.People, "You press a button")
	q := c.Box(300, 90, 210, 90, draw.Plain, "Can it be undone?")
	c.Across("", pt{X: 230, Y: 135}, q.X)
	yes := c.Box(640, 30, 290, 90, draw.Agent, "It happens at once", "The message offers Undo for ten seconds")
	no := c.Box(640, 150, 290, 90, draw.Source, "A dialog asks first", "Its button names what will happen")
	c.Arrow("Yes", q.Right(-15), pt{X: 575, Y: 120}, pt{X: 575, Y: 75}, yes.Left(0))
	c.Arrow("No", q.Right(15), pt{X: 575, Y: 150}, pt{X: 575, Y: 195}, no.Left(0))
	return c
}

// actOrAskPhone is actOrAsk for a phone.
func actOrAskPhone(p *phone) {
	p.Box(draw.People, "You press a button")
	p.Down("")
	p.Box(draw.Plain, "Can it be undone?")
	p.Skip()
	p.Area("Yes", func() {
		p.Box(draw.Agent, "It happens at once", "The message offers Undo for ten seconds")
	})
	p.Skip()
	p.Area("No", func() { p.Box(draw.Source, "A dialog asks first", "Its button names what will happen") })
}

// reviewSteps are the steps of checking a list without a mouse.
var reviewSteps = []struct {
	tone       draw.Tone
	name, more string
}{
	{draw.Source, "Read", "The fact, its quote and why it is shown"},
	{draw.People, "Decide", "a accepts, x rejects"},
	{draw.Store, "It is saved", "u or Undo takes it back"},
	{draw.Agent, "The next one", "is the current one already"},
}

// reviewFlow is how a person works through a list.
func reviewFlow() *canvas {
	c := draw.New(960, 216, "Working through a list: read, decide, saved, next")
	var last draw.Rect
	for i, s := range reviewSteps {
		b := c.Box(30+float64(i)*234, 30, 198, 100, s.tone, s.name, s.more)
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Arrow("", last.Bottom(0), pt{X: 831, Y: 180}, pt{X: 129, Y: 180}, pt{X: 129, Y: 130})
	return c
}

// reviewFlowPhone is reviewFlow for a phone.
func reviewFlowPhone(p *phone) {
	for i, s := range reviewSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.more)
	}
}

// coverSteps are how a control without a test is found.
var coverSteps = []struct {
	tone       draw.Tone
	name, more string
}{
	{draw.Source, "Every control", "Each button, field, link and key in the source"},
	{draw.Store, "A copy that tells", "Each control reports when it is used"},
	{draw.People, "The suites use it", "They click, type and drag as a person does"},
	{draw.Agent, "What is left", "A control nobody used fails the run"},
}

// uiCover is how the browser suites are held to using every control.
func uiCover() *canvas {
	c := draw.New(960, 170, "A new control without a test fails the run")
	var last draw.Rect
	for i, s := range coverSteps {
		b := c.Box(30+float64(i)*234, 30, 198, 110, s.tone, s.name, s.more)
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	return c
}

// uiCoverPhone is uiCover for a phone.
func uiCoverPhone(p *phone) {
	for i, s := range coverSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.more)
	}
}
