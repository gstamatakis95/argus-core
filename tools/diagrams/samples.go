// The drawings of docs/pages/samples.html: the story in the sample and how a sample comes and goes.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// samplePlans is what NASA said over the years about Artemis III, by the month of each document.
var samplePlans = [][2]string{
	{"September 2020", "Lands on the Moon in 2024"},
	{"November 2021", "Lands no earlier than 2025"},
	{"January 2024", "Lands in September 2026"},
	{"December 2024", "Lands in mid-2027"},
	{"February 2026", "Stays in low Earth orbit, 2027"},
	{"June 2026", "Randy Bresnik commands it"},
}

// sampleStory sets the plans on a line of time, above and below in turn.
func sampleStory() *canvas {
	c := draw.New(960, 330, "What NASA said about Artemis III, year by year")
	const line = 165.0
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	for i, e := range samplePlans {
		x, y, from := 30+float64(i)*134, 36.0, 126.0
		if i%2 == 1 {
			y, from = 204, 204
		}
		c.Box(x, y, 230, 90, draw.Source, e[1], e[0])
		c.Rule(pt{X: x + 115, Y: from}, pt{X: x + 115, Y: line})
		c.Dot(pt{X: x + 115, Y: line}, draw.Source)
	}
	return c
}

// sampleStoryPhone is sampleStory for a phone. Time runs downwards.
func sampleStoryPhone(p *phone) {
	for i, e := range samplePlans {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Source, e[1], e[0])
	}
}

// sampleLife follows a sample from the first start to its deletion.
func sampleLife() *canvas {
	c := draw.New(960, 330, "What happens to the sample")
	you := c.Box(30, 80, 150, 96, draw.People, "Something new", "Argus, or a workspace")
	c.Area(220, 30, 440, 176, "A namespace of its own")
	read := c.Box(240, 80, 180, 96, draw.Agent, "Read, day by day", "releases, photos and a spreadsheet, no model")
	kept := c.Box(460, 80, 180, 96, draw.Store, "Every feature", "has something to show")
	tour := c.Box(720, 80, 210, 96, draw.People, "The tour", "34 stops in five parts")
	c.Across("", you.Right(0), read.X)
	c.Across("", read.Right(0), kept.X)
	c.Across("", kept.Right(0), tour.X)
	c.Box(30, 244, 390, 60, draw.Plain, "Your own namespace", "starts empty and is never touched")
	gone := c.Box(720, 244, 210, 60, draw.Quiet, "Deleted", "and stays away")
	c.Dashed("one click", pt{X: 550, Y: 206}, pt{X: 550, Y: 274}, gone.Left(0))
	return c
}

// sampleLifePhone is sampleLife for a phone.
func sampleLifePhone(p *phone) {
	p.Box(draw.People, "Something new", "Argus, or a workspace")
	p.Down("")
	p.Area("A namespace of its own", func() {
		p.Box(draw.Agent, "Read, day by day", "releases, photos and a spreadsheet, no model")
		p.Down("")
		p.Box(draw.Store, "Every feature", "has something to show")
	})
	p.Down("")
	p.Box(draw.People, "The tour", "34 stops in five parts")
	p.Maybe("one click")
	p.Box(draw.Quiet, "Deleted", "and stays away")
	p.Skip()
	p.Box(draw.Plain, "Your own namespace", "starts empty and is never touched")
}

// sampleHolds is what is in the sample, by where it is from, and where it is seen.
var sampleHolds = [][3]string{
	{"28 releases", "NASA, 2020 to 2026", "Facts, Ask, Timeline, Alerts"},
	{"121 photo records", "images.nasa.gov", "Records, Clusters, Taxonomies"},
	{"40 facilities", "data.nasa.gov, a spreadsheet", "Entities, Facts"},
	{"A made-up team", "marked as part of the sample", "Review, Proposals, Discussions"},
	{"What it set up", "live documents, tests, rules", "Live documents, Quality, Automations"},
}

// sampleParts shows what the sample holds and which screens show it.
func sampleParts() *canvas {
	c := draw.New(960, 420, "What is in the sample and where you see it")
	for i, h := range sampleHolds {
		y, tone := 24+float64(i)*78, draw.Source
		if i > 2 {
			tone = draw.People
		}
		from := c.Box(30, y, 330, 60, tone, h[0], h[1])
		to := c.Box(520, y, 410, 60, draw.Store, h[2])
		c.Across("", from.Right(0), to.X)
	}
	return c
}

// samplePartsPhone is sampleParts for a phone.
func samplePartsPhone(p *phone) {
	for i, h := range sampleHolds {
		if i > 0 {
			p.Skip()
		}
		tone := draw.Source
		if i > 2 {
			tone = draw.People
		}
		p.Box(tone, h[0], h[1])
		p.Down("")
		p.Box(draw.Store, h[2])
	}
}
