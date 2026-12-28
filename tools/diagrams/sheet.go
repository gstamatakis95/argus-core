// The diagram about spreadsheets: what each part of a sheet becomes.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// sheetParts are the parts of a sheet, what they look like, and what Argus makes of them.
var sheetParts = []struct {
	part, looks, becomes, how string
}{
	{"The first row", "Customer, Plan, Seats", "The words for kinds and links",
		"Customer is a kind of thing. Plan and Seats say something about one."},
	{"The first column", "Globex", "What the row is about", "Each row is about one customer."},
	{"The other cells", "Summit, 320", "One fact each, with the row as its quote",
		"Globex subscribes to Summit. Globex has 320 seats."},
	{"A long note", "“Globex moved to Slack in March...”", "A text under the table",
		"It is read like any other text."},
}

// sheetToFacts pairs each part of a sheet with what it becomes.
func sheetToFacts() *canvas {
	c := draw.New(960, 430, "What the parts of a sheet become")
	c.Text(30, 34, draw.Small, "In the sheet")
	c.Text(490, 34, draw.Small, "In Argus")
	for i, s := range sheetParts {
		y := 50 + float64(i)*94
		c.Box(30, y, 360, 78, draw.Source, s.part, s.looks)
		c.Box(490, y, 440, 78, draw.Agent, s.becomes, s.how)
		c.Across("", pt{X: 390, Y: y + 39}, 490)
	}
	return c
}

// sheetToFactsPhone is sheetToFacts for a phone.
func sheetToFactsPhone(p *phone) {
	p.Say(draw.Small, "In the sheet, and below it in Argus")
	for i, s := range sheetParts {
		if i > 0 {
			p.Skip()
		}
		p.Box(draw.Source, s.part, s.looks)
		p.Down("")
		p.Box(draw.Agent, s.becomes, s.how)
	}
}
