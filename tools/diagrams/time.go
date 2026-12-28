// The diagrams of docs/pages/time.html: when something was true, and when we knew it.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// months are the columns of the time axis.
var months = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul"}

// twoTimes draws which chat tool Globex used, on both time axes.
func twoTimes() *canvas {
	c := draw.New(960, 440, "What we believed about Globex's chat tool, before and after the call of 10 June")
	const left, month = 230, 98.0
	c.Text(left, 48, draw.Strong, "When it was true in the world")
	for i, m := range months {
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

// twoTimesPhone is twoTimes for a phone. Its months run over the same scale.
func twoTimesPhone(p *phone) {
	p.Say(draw.Strong, "When it was true in the world")
	r := p.Reserve(290)
	month := r.W / 7
	at := func(m int) float64 { return r.X + float64(m)*month }
	for i, m := range months {
		p.Text(at(i)+4, r.Y+14, draw.Small, m)
		p.Rule(pt{X: at(i), Y: r.Y}, pt{X: at(i), Y: r.Y + 26})
	}
	p.Rule(pt{X: r.X, Y: r.Y + 26}, pt{X: r.X + r.W, Y: r.Y + 26})
	p.Text(r.X, r.Y+58, draw.Strong, "What we knew in April")
	p.Text(r.X, r.Y+78, draw.Small, "after a call on 1 February")
	p.Canvas.Box(at(1), r.Y+92, 6*month, 62, draw.Store, "Slack", "from 1 February, no end in sight")
	p.Text(r.X, r.Y+190, draw.Strong, "What we know today")
	p.Text(r.X, r.Y+210, draw.Small, "after the call on 10 June")
	p.Canvas.Box(at(1), r.Y+224, 3*month-3, 62, draw.Store, "Slack", "until 1 May")
	p.Canvas.Box(at(4)+3, r.Y+224, 3*month-3, 62, draw.Store, "Teams", "from 1 May")
	p.Skip()
	p.Box(draw.Plain, "“Which tool did they use on 20 May?”",
		"Teams. This asks about the world, with what we know today.")
	p.Box(draw.Plain, "“What did we believe on 20 May?”",
		"Slack. This asks about our knowledge, and nothing was overwritten.")
}

// changeOrCorrectionPhone is changeOrCorrection for a phone.
func changeOrCorrectionPhone(p *phone) {
	p.Area("The world changed", func() {
		p.Quote(draw.Source, "", "“We moved to Scale on 1 March.”", "")
		p.Down("")
		p.Pair(draw.Store, []string{"Starter", "until 1 March"}, []string{"Scale", "from 1 March"})
		p.Say(draw.Body, "Both are true, each in its own time. The history of the world has two entries.")
	})
	p.Area("We were wrong", func() {
		p.Quote(draw.People, "", "“It was never Starter, it was Scale.”", "")
		p.Branch(func() {
			p.Box(draw.Quiet, "Starter", "believed until today")
			p.Box(draw.Store, "Scale", "all along")
		})
		p.Say(draw.Body, "Only one is true. The old belief stays readable for questions about the past.")
	})
}

// changelogEntries are the four entries of the example, oldest first: what happened, the day, the value and the reason.
var changelogEntries = []struct {
	tone              draw.Tone
	title, day, value string
	reason            string
}{
	{draw.Source, "First recorded", "1 February", "Starter", "a call says so"},
	{draw.Source, "Confirmed", "14 February", "Starter", "a second call says the same"},
	{draw.Source, "Changed", "10 March", "Starter to Scale", "a call: “we moved to Scale”"},
	{draw.People, "Corrected", "12 March", "Scale to Summit", "Dana read the contract"},
}

// changelog draws how the versions of three facts read as one list of changes.
func changelog() *canvas {
	c := draw.New(960, 330, "The plan of Globex, as a changelog")
	c.Rule(pt{X: 30, Y: 70}, pt{X: 930, Y: 70})
	for i, e := range changelogEntries {
		x := 30 + float64(i)*230
		c.Dot(pt{X: x + 105, Y: 70}, e.tone)
		c.Center(x+105, 48, draw.Small, e.day)
		c.Box(x, 92, 210, 100, e.tone, e.title, e.value, e.reason)
	}
	c.Box(30, 236, 440, 64, draw.Store, "Starter", "one fact, two sources")
	c.Box(490, 236, 210, 64, draw.Quiet, "Scale", "rejected, still readable")
	c.Box(720, 236, 210, 64, draw.Store, "Summit", "what holds now")
	for i := range changelogEntries {
		x := 135 + float64(i)*230
		c.Arrow("", pt{X: x, Y: 236}, pt{X: x, Y: 192})
	}
	return c
}

// changelogPhone is changelog for a phone.
func changelogPhone(p *phone) {
	for i, e := range changelogEntries {
		if i > 0 {
			p.Down("")
		}
		p.Box(e.tone, e.title, e.day, e.value, e.reason)
	}
	p.Skip()
	p.Say(draw.Strong, "Read from the versions of three facts")
	p.Box(draw.Store, "Starter", "one fact, two sources")
	p.Box(draw.Quiet, "Scale", "rejected, still readable")
	p.Box(draw.Store, "Summit", "what holds now")
}
