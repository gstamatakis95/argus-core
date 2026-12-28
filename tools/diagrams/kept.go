// The diagrams of what is stored and what is counted: the records behind a fact, how the budget cap holds, and how a
// replacement for a part is checked.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// records follows one fact down to the words it came from and up to the ontology it fits.
func records() *canvas {
	c := draw.New(960, 470, "What is stored for one fact")
	c.Area(30, 30, 900, 110, "")
	c.Text(46, 90, draw.Strong, "Ontology")
	class := c.Box(230, 50, 200, 70, draw.Store, "Class", "Account")
	prop := c.Box(480, 50, 200, 70, draw.Store, "Property", "uses")
	kind := c.Box(710, 50, 200, 70, draw.Store, "Class", "Tool")
	c.Area(30, 176, 900, 130, "")
	c.Text(46, 246, draw.Strong, "Knowledge")
	who := c.Box(230, 206, 170, 70, draw.Store, "Entity", "Globex")
	fact := c.Box(450, 196, 260, 90, draw.Store, "Fact", "true since May, known since 10 June, unreviewed")
	what := c.Box(760, 206, 150, 70, draw.Store, "Entity", "Teams")
	c.Area(30, 342, 900, 110, "")
	c.Text(46, 402, draw.Strong, "Documents")
	doc := c.Box(230, 362, 170, 70, draw.Source, "Document", "the call")
	part := c.Box(450, 362, 200, 70, draw.Source, "Passage", "what Dana said")
	quote := c.Box(700, 362, 210, 70, draw.Source, "Quote", "the exact words")
	c.Down("", who.Top(0), class.Y+class.H)
	c.Down("", fact.Top(0), prop.Y+prop.H)
	c.Down("", what.Top(0), kind.Y+kind.H)
	c.Across("", fact.Left(0), who.X+who.W)
	c.Across("", fact.Right(0), what.X)
	c.Arrow("", pt{X: 680, Y: 286}, pt{X: 680, Y: 324}, pt{X: 805, Y: 324}, quote.Top(0))
	c.Across("", quote.Left(0), part.X+part.W)
	c.Across("", part.Left(0), doc.X+doc.W)
	return c
}

// recordsPhone is records for a phone.
func recordsPhone(p *phone) {
	p.Area("Ontology", func() {
		p.Card(draw.Store, "", [2]string{"Class", "Account"}, [2]string{"Property", "uses"},
			[2]string{"Class", "Tool"})
	})
	p.Down("says what can exist")
	p.Area("Knowledge", func() {
		p.Pair(draw.Store, []string{"Entity", "Globex"}, []string{"Entity", "Teams"})
		p.Box(draw.Store, "Fact", "Globex uses Teams", "true since May, known since 10 June, unreviewed")
	})
	p.Down("points at")
	p.Area("Documents", func() {
		p.Box(draw.Source, "Quote", "the exact words")
		p.Down("in")
		p.Box(draw.Source, "Passage", "what Dana said")
		p.Down("of")
		p.Box(draw.Source, "Document", "the call")
	})
}

// budget shows the three things that can happen to a call when there is a cap.
func budget() *canvas {
	c := draw.New(960, 372, "A cap of 10 dollars, and three calls that want to start")
	const left, dollar = 200, 73.0
	c.Shape(left, 60, 10*dollar, 46, draw.Plain, "cap")
	c.Bar(left, 60, 6*dollar, 46, draw.Store)
	c.Bar(left+6*dollar+2, 60, 2*dollar-2, 46, draw.Agent)
	c.Text(30, 88, draw.Strong, "The cap")
	c.Text(left, 48, draw.Small, "$6 spent")
	c.Text(left+6*dollar, 48, draw.Small, "$2 set aside")
	c.Text(left+8*dollar+10, 48, draw.Small, "$2 free")
	for i, r := range budgetCalls {
		y := 140 + float64(i)*72
		c.Text(30, y+34, draw.Strong, r.name)
		c.Box(left, y, 10*dollar, 58, r.tone, r.what, r.why)
	}
	return c
}

// budgetCalls are three calls by the most they can cost, and what happens to each.
var budgetCalls = []struct {
	name, what, why string
	tone            draw.Tone
}{
	{"At most $1", "It is made", "$1 is set aside, until the real cost takes its place.", draw.Store},
	{"At most $3", "It waits", "It fits once the call under way turns out cheaper than planned.", draw.Agent},
	{"At most $5", "It is refused", "It would not fit even alone. The error says what was spent.", draw.Quiet},
}

// budgetPhone is budget for a phone.
func budgetPhone(p *phone) {
	r := p.Reserve(96)
	dollar := r.W / 10
	p.Text(r.X, r.Y+16, draw.Strong, "The cap")
	p.Shape(r.X, r.Y+28, r.W, 36, draw.Plain, "cap")
	p.Bar(r.X, r.Y+28, 6*dollar, 36, draw.Store)
	p.Bar(r.X+6*dollar+2, r.Y+28, 2*dollar-2, 36, draw.Agent)
	p.Text(r.X, r.Y+84, draw.Small, "$6 spent")
	p.Text(r.X+4.6*dollar, r.Y+84, draw.Small, "$2 set aside")
	p.Text(r.X+8.2*dollar, r.Y+84, draw.Small, "$2 free")
	for _, call := range budgetCalls {
		p.Box(call.tone, call.name+": "+call.what, call.why)
	}
}

// sameTests shows that one test suite decides whether a part fits.
func sameTests() *canvas {
	c := draw.New(960, 300, "One set of tests for every version of a part")
	face := c.Box(30, 111, 200, 78, draw.Plain, "The interface", "for example search.Index")
	for i, v := range versions {
		y := 30 + float64(i)*84
		b := c.Box(310, y, 250, 72, v.tone, v.name, v.text)
		c.Arrow("", face.Right(0), pt{X: 270, Y: 150}, pt{X: 270, Y: y + 36}, b.Left(0))
		c.Across("", b.Right(0), 640)
	}
	c.Box(640, 30, 290, 240, draw.Agent, "The same tests", "They ask only for what the interface promises.",
		"When they pass, the rest of Argus works on it.")
	return c
}

// versions are three implementations of one interface.
var versions = []struct {
	name, text string
	tone       draw.Tone
}{
	{"In memory", "comes with core", draw.Store},
	{"On a server", "comes with argus-platform", draw.Store},
	{"Yours", "whatever you run already", draw.Quiet},
}

// sameTestsPhone is sameTests for a phone.
func sameTestsPhone(p *phone) {
	p.Box(draw.Plain, "The interface", "for example search.Index")
	p.Branch(func() {
		for _, v := range versions {
			p.Box(v.tone, v.name, v.text)
		}
	})
	p.Down("each has to pass")
	p.Box(draw.Agent, "The same tests", "They ask only for what the interface promises.",
		"When they pass, the rest of Argus works on it.")
}

// rateLimits follows a call past the limits that count it, to its provider.
func rateLimits() *canvas {
	c := draw.New(960, 330, "The limits a call passes on its way to a model")
	call := c.Box(30, 60, 130, 90, draw.Agent, "A call", "from any process")
	from, end := call.Right(0), call.X+call.W
	for i, g := range limitGates {
		b := c.Box(200+float64(i)*180, 60, 150, 90, draw.Store, g.name, g.text)
		c.Across("", from, b.X)
		from, end = b.Right(0), b.X+b.W
	}
	p := c.Box(end+50, 60, 170, 90, draw.Source, "The provider", "answers")
	c.Across("", from, p.X)
	pause := c.Box(560, 220, 370, 80, draw.Quiet, "The model pauses, for all processes",
		"as long as the provider asks, else 5 seconds and longer each time")
	c.Dashed("", p.Bottom(0), pt{X: p.X + p.W/2, Y: pause.Y})
	c.Text(p.X-92, 190, draw.Small, "or refuses: too many calls")
	c.Note(200, 214, 320, draw.Body, limitsNote)
	return c
}

// limitGates are the limits in the order a call passes them.
var limitGates = []struct{ name, text string }{
	{"Namespace", "waits for its turn here"},
	{"Workspace", "then here"},
	{"Everybody", "and last here"},
}

// limitsNote says why the order matters.
const limitsNote = "A workspace that waits for its own limit does not hold up the others."

// rateLimitsPhone is rateLimits for a phone.
func rateLimitsPhone(p *phone) {
	p.Box(draw.Agent, "A call", "from any process")
	for _, g := range limitGates {
		p.Down("")
		p.Box(draw.Store, g.name, g.text)
	}
	p.Down("")
	p.Box(draw.Source, "The provider", "answers")
	p.Maybe("or refuses: too many calls")
	p.Box(draw.Quiet, "The model pauses, for all processes",
		"as long as the provider asks, else 5 seconds and longer each time")
	p.Say(draw.Body, limitsNote)
}
