// The diagrams of the README and docs/pages/how-it-works.html. They follow one call from Globex, a made-up customer.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// overview follows one sentence of a call into facts, to the people who fix them, and out again.
func overview() *canvas {
	c := draw.New(960, 566, "How Argus works: a sentence from a call becomes facts that people can correct")
	c.Shape(30, 30, 900, 98, draw.Source, "call")
	c.Text(50, 58, draw.Small, "Dana from Globex, on a support call on 10 June")
	marks := c.Quote(50, 98, "“We [moved from Slack to Teams] in May, and we are [still on the Scale plan].”")
	agents := c.Box(30, 178, 900, 64, draw.Agent, "Agents read it",
		"They learn which kinds of things the text talks about, and write down each fact with the words it came from.")
	c.Box(30, 296, 280, 80, draw.Store, "Globex used Slack", "Until May 2026")
	c.Box(340, 296, 280, 80, draw.Store, "Globex uses Teams", "Since May 2026")
	c.Box(650, 296, 280, 80, draw.Store, "Globex is on the Scale plan", "Still true on 10 June 2026")
	for _, m := range marks {
		c.Down("", pt{X: m.X + m.W/2, Y: m.Y + m.H + 3}, agents.Y)
	}
	for _, x := range []float64{170, 480, 790} {
		c.Down("", pt{X: x, Y: 242}, 296)
	}
	c.Box(30, 452, 435, 84, draw.People, "People correct it, whenever they have time",
		"Their word is final. Agents never overwrite it, and they learn from it.")
	c.Box(495, 452, 435, 84, draw.Plain, "Everyone can use it, right away",
		"Ask questions, browse, get alerts, call the API, connect an agent, export.")
	c.Down("fix, merge, confirm", pt{X: 170, Y: 452}, 376)
	c.Down("facts with their quotes", pt{X: 790, Y: 376}, 452)
	return c
}

// ontologyAndFacts shows what the ontology is and what a fact is, one above the other.
func ontologyAndFacts() *canvas {
	c := draw.New(960, 430, "The ontology says which kinds of things exist, and facts fill it in")
	c.Area(30, 30, 900, 170, "The ontology: which kinds of things there are, and how they connect")
	tool := c.Box(60, 92, 200, 76, draw.Plain, "Tool", "a product a customer uses")
	account := c.Box(380, 92, 200, 76, draw.Plain, "Account", "a customer company")
	plan := c.Box(700, 92, 200, 76, draw.Plain, "Plan", "what they pay for")
	c.Across("uses", account.Left(0), tool.X+tool.W)
	c.Across("is on", account.Right(0), plan.X)
	c.Area(30, 235, 900, 170, "")
	c.Text(46, 386, draw.Strong, "The facts: actual things, each with its quote, its dates and its review status")
	teams := c.Box(60, 285, 200, 76, draw.Store, "Teams", "a Tool")
	globex := c.Box(380, 285, 200, 76, draw.Store, "Globex", "an Account")
	scale := c.Box(700, 285, 200, 76, draw.Store, "Scale", "a Plan")
	c.Across("since May", globex.Left(0), teams.X+teams.W)
	c.Across("today", globex.Right(0), scale.X)
	for _, b := range []draw.Rect{teams, globex, scale} {
		c.Dashed("", b.Top(0), pt{X: b.X + b.W/2, Y: 168})
	}
	return c
}

// stages are the four stages of reading a file, each with its steps.
var stages = []struct {
	name  string
	tone  draw.Tone
	steps [][2]string
}{
	{"1. Read", draw.Source, [][2]string{
		{"Open the file", "calls, PDF, Word, slides, HTML"},
		{"Hide personal data", "phones, emails, card numbers"},
		{"Cut into passages", "keeping who said what"},
	}},
	{"2. Learn the ontology", draw.Agent, [][2]string{
		{"Read openly", "note every kind of thing"},
		{"Vote", "three readings, majority wins"},
		{"Organise", "synonyms, hierarchy, rules"},
	}},
	{"3. Write the facts", draw.Agent, [][2]string{
		{"Extract", "only what the ontology allows"},
		{"Check the quote", "it must be in the source"},
		{"Match and score", "known names, confidence"},
	}},
	{"4. Keep it tidy", draw.Agent, [][2]string{
		{"Join duplicates", "two names, one thing"},
		{"End old facts", "when a newer source disagrees"},
		{"Summarise", "one paragraph per entity"},
	}},
}

// pipeline is every step from a file to a stored fact, in four stages.
func pipeline() *canvas {
	c := draw.New(960, 560, "The four stages: read, learn the ontology, write the facts, keep it tidy")
	for i, s := range stages {
		x := 30 + float64(i)*228
		c.Area(x, 30, 216, 336, s.name)
		for j, step := range s.steps {
			y := 70 + float64(j)*100
			b := c.Box(x+12, y, 192, 78, s.tone, step[0], step[1])
			if j > 0 {
				c.Down("", pt{X: b.X + 96, Y: y - 22}, y)
			}
		}
	}
	store := c.Box(30, 446, 900, 84, draw.Store, "Postgres keeps everything, and every earlier version of it",
		"Results are live as soon as a stage ends. A person's correction is locked: later runs work around it.")
	for i, label := range []string{"passages", "the ontology", "facts", "corrections"} {
		c.Down(label, pt{X: 100 + float64(i)*228, Y: 366}, store.Y)
	}
	return c
}

// readings are three readings of the same text, with what each of them found.
var readings = []struct {
	name  string
	found [3]string
}{
	{"First reading", [3]string{"works at", "Outage", "has type"}},
	{"Second reading", [3]string{"works for", "Outage", ""}},
	{"Third reading", [3]string{"works at", "", ""}},
}

// threeReadings shows why discovery reads everything three times.
func threeReadings() *canvas {
	c := draw.New(960, 380, "Three readings of the same documents, and a majority vote")
	for i, r := range readings {
		y := 30 + float64(i)*70
		c.Box(30, y, 180, 54, draw.Agent, r.name)
		for j, f := range r.found {
			x := 250 + float64(j)*232
			if f == "" {
				c.Box(x, y, 212, 54, draw.Quiet, "", "not found")
				continue
			}
			c.Box(x, y, 212, 54, draw.Plain, f)
		}
	}
	c.Box(30, 280, 180, 70, draw.Agent, "The vote")
	c.Box(250, 280, 212, 70, draw.Store, "Kept: works at", "one link, two wordings")
	c.Box(482, 280, 212, 70, draw.Store, "Kept: Outage", "two of three saw it")
	c.Box(714, 280, 212, 70, draw.Quiet, "Dropped", "only one reading saw it")
	for _, x := range []float64{120, 356, 588, 820} {
		c.Down("", pt{X: x, Y: 226}, 278)
	}
	return c
}

// evidence is what speaks for or against joining two names.
var evidence = [][2]string{
	{"Key", "the same account number"},
	{"Name", "a suffix, an acronym, a spelling"},
	{"Facts", "both use Teams and know Dana"},
	{"Against", "two different owners"},
}

// sameThing shows the evidence for joining two entities.
func sameThing() *canvas {
	c := draw.New(960, 330, "How Argus decides that two names are the same thing")
	a := c.Box(30, 60, 200, 70, draw.Store, "Globex Ltd", "from a call in February")
	b := c.Box(30, 200, 200, 70, draw.Store, "Globex", "from a wiki page")
	e := c.Area(300, 30, 330, 270, "The evidence")
	for i, t := range evidence {
		c.Box(316, 68+float64(i)*56, 298, 50, draw.Agent, t[0])
		c.Text(398, 98+float64(i)*56, draw.Body, t[1])
	}
	c.Arrow("", a.Right(0), pt{X: 265, Y: 95}, pt{X: 265, Y: 165}, e.Left(0))
	c.Arrow("", b.Right(0), pt{X: 265, Y: 235}, pt{X: 265, Y: 165}, e.Left(0))
	c.Box(710, 28, 220, 80, draw.Store, "Join them", "strong evidence, can be undone")
	c.Box(710, 125, 220, 80, draw.People, "Ask a person", "good evidence, or some against")
	c.Box(710, 222, 220, 80, draw.Quiet, "Leave them apart", "weak evidence")
	for _, y := range []float64{68, 165, 262} {
		c.Across("", pt{X: 630, Y: y}, 710)
	}
	return c
}

// overviewPhone is overview for a phone.
func overviewPhone(p *phone) {
	p.Quote(draw.Source, "Dana from Globex, on a support call on 10 June",
		"“We [moved from Slack to Teams] in May, and we are [still on the Scale plan].”", "")
	p.Down("")
	p.Box(draw.Agent, "Agents read it",
		"They learn which kinds of things the text talks about, and write down each fact with the words it came from.")
	p.Branch(func() {
		p.Box(draw.Store, "Globex used Slack", "Until May 2026")
		p.Box(draw.Store, "Globex uses Teams", "Since May 2026")
		p.Box(draw.Store, "Globex is on the Scale plan", "Still true on 10 June 2026")
	})
	p.Down("facts with their quotes")
	p.Box(draw.Plain, "Everyone can use it, right away",
		"Ask questions, browse, get alerts, call the API, connect an agent, export.")
	p.Box(draw.People, "People correct it, whenever they have time",
		"They fix, merge and confirm. Their word is final. Agents never overwrite it, and they learn from it.")
}

// ontologyAndFactsPhone is ontologyAndFacts for a phone.
func ontologyAndFactsPhone(p *phone) {
	p.Area("The ontology: which kinds of things there are, and how they connect", func() {
		p.Box(draw.Plain, "Account", "a customer company")
		p.Down("uses")
		p.Box(draw.Plain, "Tool", "a product a customer uses")
		p.Skip()
		p.Box(draw.Plain, "Account")
		p.Down("is on")
		p.Box(draw.Plain, "Plan", "what they pay for")
	})
	p.Maybe("filled in by")
	p.Area("The facts: actual things, each with its quote, its dates and its review status", func() {
		p.Box(draw.Store, "Globex", "an Account")
		p.Down("since May")
		p.Box(draw.Store, "Teams", "a Tool")
		p.Skip()
		p.Box(draw.Store, "Globex")
		p.Down("today")
		p.Box(draw.Store, "Scale", "a Plan")
	})
}

// pipelinePhone is pipeline for a phone.
func pipelinePhone(p *phone) {
	for i, s := range stages {
		if i > 0 {
			p.Down("")
		}
		p.Area(s.name, func() {
			for _, step := range s.steps {
				p.Box(s.tone, step[0], step[1])
			}
		})
	}
	p.Down("every stage saves its result")
	p.Box(draw.Store, "Postgres keeps everything, and every earlier version of it",
		"Results are live as soon as a stage ends. A person's correction is locked: later runs work around it.")
}

// threeReadingsPhone is threeReadings for a phone.
func threeReadingsPhone(p *phone) {
	for _, r := range readings {
		p.Area(r.name, func() {
			var found [][]string
			for _, f := range r.found {
				if f != "" {
					found = append(found, []string{f})
				}
			}
			p.Pair(draw.Plain, found...)
		})
	}
	p.Down("the vote")
	p.Box(draw.Store, "Kept: works at", "one link, two wordings")
	p.Box(draw.Store, "Kept: Outage", "two of three saw it")
	p.Box(draw.Quiet, "Dropped: has type", "only one reading saw it, two had not found it")
}

// sameThingPhone is sameThing for a phone.
func sameThingPhone(p *phone) {
	p.Box(draw.Store, "Globex Ltd", "from a call in February")
	p.Box(draw.Store, "Globex", "from a wiki page")
	p.Down("the same?")
	p.Area("The evidence", func() {
		for _, e := range evidence {
			p.Card(draw.Agent, "", e)
		}
	})
	p.Branch(func() {
		p.Box(draw.Store, "Join them", "strong evidence, can be undone")
		p.Box(draw.People, "Ask a person", "good evidence, or some against")
		p.Box(draw.Quiet, "Leave them apart", "weak evidence")
	})
}
