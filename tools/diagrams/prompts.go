// The diagram of the prompts: from a file to what a model is sent.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// prompts shows where the words of a request to a model come from.
func prompts() *canvas {
	c := draw.New(960, 330, "From a file to a model")
	own := c.Box(30, 40, 260, 86, draw.Source, "Your folder", "only the prompts you changed, named in argus.yaml")
	built := c.Box(30, 200, 260, 86, draw.Store, "prompts/", "one file per prompt, built into Argus")
	pick := c.Box(400, 120, 200, 86, draw.Agent, "Argus starts", "yours wins, file by file")
	ask := c.Box(710, 120, 220, 86, draw.Agent, "A step asks a model", "Argus fills in {question}, {sources}")
	c.Arrow("", own.Right(0), pt{X: 345, Y: 83}, pt{X: 345, Y: 148}, pick.Left(-15))
	c.Arrow("", built.Right(0), pt{X: 345, Y: 243}, pt{X: 345, Y: 178}, pick.Left(15))
	c.Across("", pick.Right(0), ask.X)
	return c
}

// promptsPhone is prompts for a phone.
func promptsPhone(p *phone) {
	p.Box(draw.Store, "prompts/", "one file per prompt, built into Argus")
	p.Box(draw.Source, "Your folder", "only the prompts you changed, named in argus.yaml")
	p.Down("")
	p.Box(draw.Agent, "Argus starts", "yours wins, file by file")
	p.Down("")
	p.Box(draw.Agent, "A step asks a model", "Argus fills in {question}, {sources}")
}
