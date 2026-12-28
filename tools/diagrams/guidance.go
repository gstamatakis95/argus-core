// The drawing of docs/pages/guidance.html: whose words a model gets, from the widest to the narrowest, and what stays.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// guides are the layers that can say something about a part of the work.
var guides = []struct {
	tone       draw.Tone
	name, says string
}{
	{draw.Store, "Standard text", "ships with Argus, one per part"},
	{draw.People, "For all namespaces", "argus.yaml: “We sell booking software.”"},
	{draw.People, "Your namespace", "“Always note prices.”"},
	{draw.People, "One question", "“Answer in Greek.”"},
}

// guidanceLayers shows the four layers going into one call.
func guidanceLayers() *canvas {
	c := draw.New(960, 400, "Whose words a model gets")
	ask := c.Box(480, 128, 200, 90, draw.Agent, "A step asks a model", "all of them together, in this order")
	for i, g := range guides {
		b := c.Box(30, 30+float64(i)*86, 330, 66, g.tone, g.name, g.says)
		c.Rule(b.Right(0), pt{X: 410, Y: b.Right(0).Y})
	}
	c.Rule(pt{X: 410, Y: 63}, pt{X: 410, Y: 321})
	c.Across("", pt{X: 410, Y: 173}, ask.X)
	out := c.Box(740, 128, 190, 90, draw.Store, "Facts or an answer", "each with its quote")
	c.Across("", ask.Right(0), out.X)
	c.Box(480, 278, 450, 76, draw.Plain, "What nobody can change here", "quotes, sources and the form of the answer")
	return c
}

// guidanceLayersPhone is guidanceLayers for a phone.
func guidanceLayersPhone(p *phone) {
	for _, g := range guides {
		p.Box(g.tone, g.name, g.says)
	}
	p.Down("")
	p.Box(draw.Agent, "A step asks a model", "all of them together, in this order")
	p.Down("")
	p.Box(draw.Store, "Facts or an answer", "each with its quote")
	p.Box(draw.Plain, "What nobody can change here", "quotes, sources and the form of the answer")
}
