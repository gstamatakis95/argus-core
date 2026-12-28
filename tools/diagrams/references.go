// The diagrams of docs/pages/references.html: how a name with a number or a code becomes one of many things of a class,
// and how many of them are shown.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// refKinds sets what a source says beside what the graph makes of it.
func refKinds() *canvas {
	c := draw.New(960, 400, "A name with a number is one thing of a class. A code nobody talks about is text.")
	rows := []struct {
		tone                draw.Tone
		said, note, is, why string
	}{
		{draw.Store, "#incident-123, INC-123", "two ways to write it",
			"One Incident", "joined, because number and kind agree"},
		{draw.Store, "#incident-124", "another number",
			"Another Incident", "never joined with 123, however alike"},
		{draw.Store, "device 3f2a91c4-77de", "a code people talk about",
			"One Device", "the word before it says what it is"},
		{draw.Quiet, "trace 9f86d081884c", "a code nobody says a thing about",
			"Text of the source", "found by search, no entity"},
	}
	c.Text(30, 36, draw.Heading, "What a source says")
	c.Text(530, 36, draw.Heading, "What the graph holds")
	for i, r := range rows {
		y := 56 + float64(i)*84
		from := c.Box(30, y, 370, 62, draw.Source, r.said, r.note)
		c.Box(530, y, 400, 62, r.tone, r.is, r.why)
		c.Across("", from.Right(0), 530)
	}
	return c
}

// refKindsPhone is refKinds for a phone.
func refKindsPhone(p *phone) {
	p.Say(draw.Body, "What a source says, and what the graph holds.")
	p.Box(draw.Source, "#incident-123, INC-123", "two ways to write it")
	p.Down("")
	p.Box(draw.Store, "One Incident", "joined, because number and kind agree")
	p.Skip()
	p.Box(draw.Source, "#incident-124", "another number")
	p.Down("")
	p.Box(draw.Store, "Another Incident", "never joined with 123, however alike")
	p.Skip()
	p.Box(draw.Source, "device 3f2a91c4-77de", "a code people talk about")
	p.Down("")
	p.Box(draw.Store, "One Device", "the word before it says what it is")
	p.Skip()
	p.Box(draw.Source, "trace 9f86d081884c", "a code nobody says a thing about")
	p.Down("")
	p.Box(draw.Quiet, "Text of the source", "found by search, no entity")
}

// refFold draws the same incidents one by one and as one node.
func refFold() *canvas {
	c := draw.New(960, 380, "Many incidents are one node on the screen until you open it")
	c.Text(30, 36, draw.Heading, "What is stored")
	c.Text(560, 36, draw.Heading, "What you see first")
	for i, name := range []string{"#incident-123", "#incident-124", "#incident-125"} {
		c.Box(30, 60+float64(i)*66, 180, 46, draw.Store, name)
	}
	c.Text(30, 284, draw.Small, "to #incident-462")
	service := c.Box(310, 126, 150, 46, draw.Store, "Checkout")
	for i := range 3 {
		y := 83 + float64(i)*66
		c.Arrow("", pt{X: 210, Y: y}, pt{X: 260, Y: y}, pt{X: 260, Y: 149}, pt{X: service.X, Y: 149})
	}
	many := c.Box(560, 126, 170, 46, draw.Agent, "Incident (340)")
	c.Box(800, 126, 130, 46, draw.Store, "Checkout")
	c.Across("", many.Right(0), 800)
	c.Note(560, 210, 370, draw.Body, "Open it to see them one by one. Each keeps its own facts, sources and history.")
	c.Text(30, 350, draw.Small, "Nothing is dropped. Search, Ask and exports always work on every single one.")
	return c
}

// refFoldPhone is refFold for a phone.
func refFoldPhone(p *phone) {
	p.Say(draw.Heading, "What is stored")
	p.Box(draw.Store, "#incident-123", "affects Checkout")
	p.Box(draw.Store, "#incident-124", "affects Checkout")
	p.Say(draw.Small, "and #incident-125 to 462")
	p.Skip()
	p.Say(draw.Heading, "What you see first")
	p.Box(draw.Agent, "Incident (340)")
	p.Down("affects")
	p.Box(draw.Store, "Checkout")
	p.Say(draw.Body, "Open it to see them one by one. Each keeps its own facts, sources and history.")
	p.Say(draw.Small, "Nothing is dropped. Search, Ask and exports always work on every single one.")
}
