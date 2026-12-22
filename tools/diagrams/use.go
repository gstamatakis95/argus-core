// The diagrams about using the graph: asking, reasoning, adding files, and standards.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// ask follows one question through the five steps of retrieval to a cited answer.
func ask() *canvas {
	c := draw.New(960, 470, "How a question becomes an answer with quotes")
	c.Shape(30, 30, 900, 62, draw.People, "question")
	marks := c.Quote(50, 69, "“Which [chat tool] did [Globex] use [in March]?”")
	c.Center(marks[0].X+marks[0].W/2, 122, draw.Small, "a kind of link")
	c.Center(marks[1].X+marks[1].W/2, 122, draw.Small, "a thing")
	c.Center(marks[2].X+marks[2].W/2+12, 122, draw.Small, "a time in the world")
	steps := [][2]string{
		{"1. Anchor", "Find Globex by name or alias"},
		{"2. Search", "Only if no name matched"},
		{"3. Expand", "Follow its links, as of March"},
		{"4. Rank", "Best match to the words first"},
		{"5. Read", "Exact rows and their quotes"},
	}
	for i, s := range steps {
		x := 30 + float64(i)*184
		tone := draw.Store
		if i == 1 || i == 3 {
			tone = draw.Agent
		}
		c.Box(x, 160, 164, 96, tone, s[0], s[1])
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

// files shows what happens to a file dropped on the workbench.
func files() *canvas {
	c := draw.New(960, 300, "What happens to a file dropped on the workbench")
	steps := []struct {
		name, text string
		tone       draw.Tone
	}{
		{"Drop", "PDF, Word, slides, HTML, Markdown, calls", draw.People},
		{"Store", "The bytes are safe and a job is waiting", draw.Store},
		{"Read", "Headings, tables and speakers are kept", draw.Source},
		{"Learn", "New kinds of things join the ontology", draw.Agent},
		{"Extract", "Facts appear, each with its quote", draw.Agent},
	}
	for i, s := range steps {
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
