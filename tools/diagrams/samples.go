// The drawings of docs/samples.md: the year in the sample and how a sample comes and goes.

package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// sampleYear are the events of the sample on its line of time, by month.
var sampleYear = [][2]string{
	{"12 months ago", "Eight customers in a table"},
	{"6 months ago", "Juniper Labs moves to a bigger plan"},
	{"5 months ago", "Northgate Foods gets a new name"},
	{"4 months ago", "Pinecrest Media leaves"},
	{"3 weeks ago", "Two sources name two renewal dates"},
	{"In 9 days", "Saffron Hotels ends"},
}

// sampleStory sets the events on a line of time, above and below in turn.
func sampleStory() *canvas {
	c := draw.New(960, 330, "The year in the sample, which always ends today")
	const line = 165.0
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	for i, e := range sampleYear {
		x, tone := 30+float64(i)*134, draw.Source
		if i == len(sampleYear)-1 {
			tone = draw.Quiet
		}
		y, from := 36.0, 126.0
		if i%2 == 1 {
			y, from = 204, 204
		}
		c.Box(x, y, 230, 90, tone, e[1], e[0])
		c.Rule(pt{X: x + 115, Y: from}, pt{X: x + 115, Y: line})
		c.Dot(pt{X: x + 115, Y: line}, tone)
	}
	return c
}

// sampleStoryPhone is sampleStory for a phone. Time runs downwards.
func sampleStoryPhone(p *phone) {
	for i, e := range sampleYear {
		tone := draw.Source
		if i == len(sampleYear)-1 {
			tone = draw.Quiet
		}
		if i > 0 {
			p.Down("")
		}
		p.Box(tone, e[1], e[0])
	}
}

// sampleLife follows a sample from the button to its deletion.
func sampleLife() *canvas {
	c := draw.New(960, 330, "What happens when you explore a sample")
	you := c.Box(30, 80, 150, 96, draw.People, "You", "press Explore this sample")
	c.Area(220, 30, 440, 176, "A namespace of its own")
	read := c.Box(240, 80, 180, 96, draw.Agent, "Read, day by day", "33 sources, by rules only")
	kept := c.Box(460, 80, 180, 96, draw.Store, "A year of facts", "with history and alerts")
	tour := c.Box(720, 80, 210, 96, draw.People, "The tour", "nine stops, from a question to a new call")
	c.Across("", you.Right(0), read.X)
	c.Across("", read.Right(0), kept.X)
	c.Across("", kept.Right(0), tour.X)
	c.Box(30, 244, 390, 60, draw.Plain, "Your own data", "is in other namespaces and never touched")
	gone := c.Box(720, 244, 210, 60, draw.Quiet, "Deleted", "with everything in it")
	c.Dashed("one click", pt{X: 550, Y: 206}, pt{X: 550, Y: 274}, gone.Left(0))
	return c
}

// sampleLifePhone is sampleLife for a phone.
func sampleLifePhone(p *phone) {
	p.Box(draw.People, "You", "press Explore this sample")
	p.Down("")
	p.Area("A namespace of its own", func() {
		p.Box(draw.Agent, "Read, day by day", "33 sources, by rules only")
		p.Down("")
		p.Box(draw.Store, "A year of facts", "with history and alerts")
	})
	p.Down("")
	p.Box(draw.People, "The tour", "nine stops, from a question to a new call")
	p.Maybe("one click")
	p.Box(draw.Quiet, "Deleted", "with everything in it")
	p.Skip()
	p.Box(draw.Plain, "Your own data", "is in other namespaces and never touched")
}
