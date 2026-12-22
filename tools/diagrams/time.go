// The diagrams of docs/time.md: when something was true, and when we knew it.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// twoTimes draws which chat tool Globex used, on both time axes.
func twoTimes() *canvas {
	c := draw.New(960, 440, "What we believed about Globex's chat tool, before and after the call of 10 June")
	const left, month = 230, 98.0
	c.Text(left, 48, draw.Strong, "When it was true in the world")
	for i, m := range []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul"} {
		x := left + float64(i)*month
		c.Text(x+6, 78, draw.Small, m)
		c.Rule(pt{X: x, Y: 66}, pt{X: x, Y: 296})
	}
	c.Text(30, 122, draw.Strong, "What we knew in April")
	c.Text(30, 143, draw.Small, "after a call on 1 February")
	c.Box(left+month, 98, 6*month, 64, draw.Store, "Slack", "from 1 February, no end in sight")
	c.Text(30, 226, draw.Strong, "What we know today")
	c.Text(30, 247, draw.Small, "after the call on 10 June")
	c.Box(left+month, 202, 3*month-3, 64, draw.Store, "Slack", "1 February until 1 May")
	c.Box(left+4*month+3, 202, 3*month-3, 64, draw.Store, "Teams", "from 1 May")
	c.Box(30, 330, 435, 80, draw.Plain, "“Which tool did they use on 20 May?”",
		"Teams. This asks about the world, with what we know today.")
	c.Box(495, 330, 435, 80, draw.Plain, "“What did we believe on 20 May?”",
		"Slack. This asks about our knowledge, and nothing was overwritten.")
	return c
}

// changeOrCorrection sets the two reasons a fact gets a new version side by side.
func changeOrCorrection() *canvas {
	c := draw.New(960, 330, "A change in the world keeps both facts, a correction replaces one")
	c.Area(30, 30, 435, 270, "The world changed")
	c.Shape(50, 70, 395, 48, draw.Source, "change")
	c.Quote(64, 101, "“We moved to Scale on 1 March.”")
	c.Box(50, 164, 186, 64, draw.Store, "Starter", "until 1 March")
	c.Box(259, 164, 186, 64, draw.Store, "Scale", "from 1 March")
	c.Down("", pt{X: 143, Y: 118}, 164)
	c.Down("", pt{X: 352, Y: 118}, 164)
	c.Note(50, 260, 395, draw.Body, "Both are true, each in its own time. The history of the world has two entries.")
	c.Area(495, 30, 435, 270, "We were wrong")
	c.Shape(515, 70, 395, 48, draw.People, "correction")
	c.Quote(529, 101, "“It was never Starter, it was Scale.”")
	c.Box(515, 164, 186, 64, draw.Quiet, "Starter", "believed until today")
	c.Box(724, 164, 186, 64, draw.Store, "Scale", "all along")
	c.Down("", pt{X: 608, Y: 118}, 164)
	c.Down("", pt{X: 817, Y: 118}, 164)
	c.Note(515, 260, 395, draw.Body, "Only one is true. The old belief stays readable for questions about the past.")
	return c
}
