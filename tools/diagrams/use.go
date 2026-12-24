// The diagrams about using the graph: asking, reasoning, adding files, and standards.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// askSteps are the five steps from a question to its facts.
var askSteps = [][2]string{
	{"1. Anchor", "Find Globex by name or alias"},
	{"2. Search", "Only if no name matched"},
	{"3. Expand", "Follow its links, as of March"},
	{"4. Rank", "Best match to the words first"},
	{"5. Read", "Exact rows and their quotes"},
}

// ask follows one question through the five steps of retrieval to a cited answer.
func ask() *canvas {
	c := draw.New(960, 470, "How a question becomes an answer with quotes")
	c.Shape(30, 30, 900, 62, draw.People, "question")
	marks := c.Quote(50, 69, "“Which [chat tool] did [Globex] use [in March]?”")
	c.Center(marks[0].X+marks[0].W/2, 122, draw.Small, "a kind of link")
	c.Center(marks[1].X+marks[1].W/2, 122, draw.Small, "a thing")
	c.Center(marks[2].X+marks[2].W/2+12, 122, draw.Small, "a time in the world")
	for i, s := range askSteps {
		x := 30 + float64(i)*184
		c.Box(x, 160, 164, 96, askTone(i), s[0], s[1])
		if i > 0 {
			c.Across("", pt{X: x - 20, Y: 208}, x)
		}
	}
	c.Text(30, 284, draw.Small, "Green steps read Postgres, which is always exact. Blue steps use the search index.")
	c.Box(30, 320, 435, 120, draw.Plain, "Globex used Slack in March 2026. [1]",
		"Every sentence of an answer points at a fact on record. If there is none, the answer says so.")
	c.Shape(495, 320, 435, 120, draw.Source, "receipt")
	c.Text(515, 350, draw.Small, "[1] Call with Globex, 1 February 2026")
	c.Quote(515, 388, "“[Our alerts all go to Slack.]”")
	c.Text(515, 420, draw.Small, "Click it to open the call at this sentence.")
	return c
}

// proof shows an answer of the reasoner with the reasons under it.
func proof() *canvas {
	c := draw.New(960, 400, "A proof: why a piston is part of a vehicle")
	top := c.Box(280, 30, 400, 76, draw.Agent, "Is a piston part of a vehicle? Yes.",
		"Every car is a vehicle, so parts of cars count.")
	mid := c.Box(110, 162, 400, 66, draw.Agent, "A piston is part of a car", "A part of a part is a part.")
	kind := c.Box(630, 294, 300, 76, draw.Store, "A car is a kind of vehicle", "from the ontology")
	c.Box(30, 294, 270, 76, draw.Store, "A piston is part of an engine", "stated by Ana")
	c.Box(320, 294, 270, 76, draw.Store, "An engine is part of a car", "stated by Ana")
	c.Down("", pt{X: 395, Y: 162}, top.Y+top.H)
	c.Arrow("", kind.Top(0), pt{X: 780, Y: 134}, pt{X: 565, Y: 134}, pt{X: 565, Y: 106})
	c.Down("", pt{X: 205, Y: 294}, mid.Y+mid.H)
	c.Down("", pt{X: 415, Y: 294}, mid.Y+mid.H)
	c.Text(30, 60, draw.Small, "Blue follows from")
	c.Text(30, 78, draw.Small, "what is below it.")
	return c
}

// fileSteps are the stages of a dropped file.
var fileSteps = []struct {
	name, text string
	tone       draw.Tone
}{
	{"Drop", "PDF, Word, slides, HTML, Markdown, calls", draw.People},
	{"Store", "The bytes are safe and a job is waiting", draw.Store},
	{"Read", "Headings, tables and speakers are kept", draw.Source},
	{"Learn", "New kinds of things join the ontology", draw.Agent},
	{"Extract", "Facts appear, each with its quote", draw.Agent},
}

// files shows what happens to a file dropped on the workbench.
func files() *canvas {
	c := draw.New(960, 300, "What happens to a file dropped on the workbench")
	for i, s := range fileSteps {
		x := 30 + float64(i)*184
		c.Box(x, 40, 164, 110, s.tone, s.name, s.text)
		if i > 0 {
			c.Across("", pt{X: x - 20, Y: 95}, x)
		}
	}
	c.Box(30, 200, 435, 70, draw.Quiet, "Refused, with the reason", "A scan without text, a password, an old .doc file")
	c.Box(495, 200, 435, 70, draw.Quiet, "Recognised", "The same file adds nothing. A changed one is a new revision.")
	c.Dashed("", pt{X: 440, Y: 150}, pt{X: 440, Y: 200})
	c.Dashed("", pt{X: 520, Y: 150}, pt{X: 520, Y: 200})
	return c
}

// standards shows how a word of the customer is tied to public vocabularies.
func standards() *canvas {
	c := draw.New(960, 330, "Tying the words of a customer to public standards")
	own := c.Box(30, 118, 260, 96, draw.Store, "Account", "“an organisation that pays for a subscription”")
	sig := c.Box(350, 118, 220, 96, draw.Agent, "The matcher", "compares names, definitions and neighbours")
	c.Across("", own.Right(0), sig.X)
	good := c.Box(650, 30, 280, 74, draw.Plain, "Organization", "schema.org and FIBO: a good match")
	c.Box(650, 129, 280, 74, draw.Quiet, "Account", "FIBO: same name, other meaning")
	c.Arrow("", sig.Right(-14), pt{X: 610, Y: 152}, pt{X: 610, Y: 67}, good.Left(0))
	c.Across("", pt{X: 570, Y: 166}, 650)
	p := c.Box(350, 254, 580, 46, draw.People, "A person accepts, changes or rules out each suggestion")
	c.Dashed("", pt{X: 880, Y: p.Y}, pt{X: 880, Y: 203})
	c.Text(30, 274, draw.Small, "Only accepted matches")
	c.Text(30, 292, draw.Small, "are exported.")
	return c
}

// takeOver shows what a matched class can get from the standard, and that it is one change.
func takeOver() *canvas {
	c := draw.New(960, 330, "Taking properties and kinds over from a standard")
	std := c.Area(30, 30, 270, 270, "schema.org has")
	name := c.Box(50, 72, 230, 60, draw.Plain, "legalName", "of Organization")
	mail := c.Box(50, 146, 230, 60, draw.Plain, "email", "of Organization")
	ngo := c.Box(50, 220, 230, 60, draw.Plain, "NGO", "a kind of Organization")
	you := c.Box(370, 72, 180, 208, draw.People, "You tick them", "and may change the name and what it holds")
	c.Area(620, std.Y, 310, 270, "Your Account gets")
	for i, b := range []draw.Rect{name, mail, ngo} {
		c.Across("", b.Right(0), you.X)
		s := [][2]string{{"legal name", "new, matched to legalName"}, {"email", "yours already, now matched"},
			{"NGO", "a new kind, matched to NGO"}}[i]
		c.Box(640, b.Y, 270, 60, draw.Store, s[0], s[1])
		c.Across("", pt{X: 550, Y: b.Right(0).Y}, 640)
	}
	return c
}

// takeOverPhone is takeOver for a phone.
func takeOverPhone(p *phone) {
	p.Say(draw.Small, "schema.org has")
	p.Box(draw.Plain, "legalName", "of Organization")
	p.Box(draw.Plain, "email", "of Organization")
	p.Box(draw.Plain, "NGO", "a kind of Organization")
	p.Down("")
	p.Box(draw.People, "You tick them", "and may change the name and what it holds")
	p.Down("")
	p.Say(draw.Small, "Your Account gets")
	p.Box(draw.Store, "legal name", "new, matched to legalName")
	p.Box(draw.Store, "email", "yours already, now matched")
	p.Box(draw.Store, "NGO", "a new kind, matched to NGO")
}

// askTone is green for a step that reads Postgres and blue for one that uses the search index.
func askTone(step int) draw.Tone {
	if step == 1 || step == 3 {
		return draw.Agent
	}
	return draw.Store
}

// askPhone is ask for a phone.
func askPhone(p *phone) {
	p.Quote(draw.People, "", "“Which [chat tool] did [Globex] use [in March]?”", "")
	p.Card(draw.Plain, "", [2]string{"chat tool", "a kind of link"}, [2]string{"Globex", "a thing"},
		[2]string{"in March", "a time in the world"})
	for i, s := range askSteps {
		p.Down("")
		p.Box(askTone(i), s[0], s[1])
	}
	p.Down("")
	p.Box(draw.Plain, "Globex used Slack in March 2026. [1]",
		"Every sentence of an answer points at a fact on record. If there is none, the answer says so.")
	p.Down("")
	p.Quote(draw.Source, "[1] Call with Globex, 1 February 2026", "“[Our alerts all go to Slack.]”",
		"Click it to open the call at this sentence.")
	p.Say(draw.Small, "Green steps read Postgres, which is always exact. Blue steps use the search index.")
}

// proofPhone is proof for a phone.
func proofPhone(p *phone) {
	p.Box(draw.Agent, "Is a piston part of a vehicle? Yes.", "Every car is a vehicle, so parts of cars count.")
	p.Say(draw.Small, "because")
	p.Box(draw.Store, "A car is a kind of vehicle", "from the ontology")
	p.Box(draw.Agent, "A piston is part of a car", "A part of a part is a part.")
	p.Say(draw.Small, "because")
	p.Box(draw.Store, "A piston is part of an engine", "stated by Ana")
	p.Box(draw.Store, "An engine is part of a car", "stated by Ana")
	p.Say(draw.Small, "Blue follows from what is below it.")
}

// filesPhone is files for a phone.
func filesPhone(p *phone) {
	for i, s := range fileSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Skip()
	p.Say(draw.Small, "Some files go no further than Read:")
	p.Box(draw.Quiet, "Refused, with the reason", "A scan without text, a password, an old .doc file")
	p.Box(draw.Quiet, "Recognised", "The same file adds nothing. A changed one is a new revision.")
}

// standardsPhone is standards for a phone.
func standardsPhone(p *phone) {
	p.Box(draw.Store, "Account", "“an organisation that pays for a subscription”")
	p.Down("")
	p.Box(draw.Agent, "The matcher", "compares names, definitions and neighbours")
	p.Branch(func() {
		p.Box(draw.Plain, "Organization", "schema.org and FIBO: a good match")
		p.Box(draw.Quiet, "Account", "FIBO: same name, other meaning")
	})
	p.Down("each of them")
	p.Box(draw.People, "A person accepts, changes or rules out each suggestion")
	p.Say(draw.Small, "Only accepted matches are exported.")
}

// doors are the ways into Argus: who comes, through what, and what for.
var doors = [][3]string{
	{"A person", "The workbench", "look, ask, correct"},
	{"Your agent", "MCP", "ask, suggest, change what its role allows"},
	{"Your program", "REST and gRPC", "add files, read facts, follow changes"},
	{"An exact question", "SPARQL", "at any day, now or in the past"},
	{"Another system", "Exports", "OWL, SHACL, JSON Schema, LinkML"},
}

// waysIn shows who reaches Argus through what. All of them see the same live data.
func waysIn() *canvas {
	c := draw.New(960, 440, "Five ways into the same live data")
	for i, d := range doors {
		y := 30 + float64(i)*66
		tone := draw.Plain
		if i == 0 {
			tone = draw.People
		}
		if i == 1 {
			tone = draw.Agent
		}
		a := c.Box(30, y, 220, 54, tone, d[0])
		b := c.Box(320, y, 220, 54, draw.Plain, d[1])
		c.Across("", a.Right(0), b.X)
		c.Text(566, y+32, draw.Body, d[2])
	}
	c.Box(30, 366, 900, 46, draw.Store, "The same facts with the same history, whichever way you come in")
	return c
}

// waysInPhone is waysIn for a phone.
func waysInPhone(p *phone) {
	for _, d := range doors {
		p.Card(draw.Plain, d[0], [2]string{"comes through", d[1]}, [2]string{"to", d[2]})
	}
	p.Down("")
	p.Box(draw.Store, "The same facts with the same history, whichever way you come in")
}

// screenGroups sorts the screens of the workbench by what a person wants to do.
var screenGroups = []struct {
	want    string
	tone    draw.Tone
	screens [][2]string
}{
	{"Look around", draw.Store, [][2]string{
		{"Overview", "counts, what is open"}, {"Ontology, Glossary", "the kinds and links"},
		{"Entities, Facts", "every single thing"}, {"Graph", "the facts as a picture"},
		{"Sources", "the texts, marked"}}},
	{"Ask", draw.Agent, [][2]string{
		{"Ask", "in plain words"}, {"Reasoner", "with a proof"}, {"Timeline", "the graph on a day"},
		{"Time", "between two days"}, {"Answer tests", "your own questions"}}},
	{"Correct", draw.People, [][2]string{
		{"Review", "what to check next"}, {"Proposals", "changes to talk over"}, {"Prompts", "what models are told"},
		{"Merge, Standards", "same thing, other words"}, {"History", "every version, undo"}}},
	{"Work together", draw.Plain, [][2]string{
		{"Inbox, Discussions", "what waits for you"}, {"Alerts", "what changed"}, {"Automations", "rules that act"},
		{"Team", "who may do what"}, {"Quality, Learning", "how far you are"}}},
}

// screens is the map of the workbench.
func screens() *canvas {
	c := draw.New(960, 526, "The screens of the workbench, by what you want to do")
	for i, g := range screenGroups {
		x := 30 + float64(i)*228
		c.Area(x, 30, 216, 466, g.want)
		for j, s := range g.screens {
			c.Box(x+10, 70+float64(j)*84, 196, 76, g.tone, s[0], s[1])
		}
	}
	return c
}

// screensPhone is screens for a phone.
func screensPhone(p *phone) {
	for _, g := range screenGroups {
		p.Area(g.want, func() { p.Card(g.tone, "", g.screens...) })
	}
}

// replies are the three answers of the reasoner to a yes or no question.
var replies = []struct {
	tone              draw.Tone
	name, when, proof string
}{
	{draw.Store, "Yes", "It follows from what is on record.", "with the proof, step by step"},
	{draw.Plain, "No", "It would contradict what is on record.", "with the reason why it cannot be"},
	{draw.Quiet, "Not known", "Neither follows. Something is missing.", "with what would make it a yes"},
}

// threeReplies shows that something missing is never a no.
func threeReplies() *canvas {
	c := draw.New(960, 300, "The reasoner answers yes, no or not known")
	q := c.Box(30, 111, 220, 78, draw.Plain, "“Is a piston part of a vehicle?”")
	for i, r := range replies {
		y := 30 + float64(i)*84
		b := c.Box(330, y, 340, 72, r.tone, r.name, r.when)
		c.Arrow("", q.Right(0), pt{X: 290, Y: 150}, pt{X: 290, Y: y + 36}, b.Left(0))
		c.Text(694, y+41, draw.Small, r.proof)
	}
	return c
}

// threeRepliesPhone is threeReplies for a phone.
func threeRepliesPhone(p *phone) {
	p.Box(draw.Plain, "“Is a piston part of a vehicle?”")
	p.Branch(func() {
		for _, r := range replies {
			p.Box(r.tone, r.name, r.when, "It comes "+r.proof+".")
		}
	})
}
