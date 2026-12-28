// The drawings of docs/pages/layers.html: the two layers, and what a new document sets off.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// layers stacks the knowledge base on a document store, with the one door between them.
func layers() *canvas {
	c := draw.New(960, 540, "Two layers with one door between them")
	c.Area(30, 30, 900, 160, "Knowledge base")
	for i, p := range [][2]string{
		{"Ontology", "kinds and links"},
		{"Facts", "with their quotes"},
		{"Entities", "who and what"},
		{"Answers", "ask, review, alerts"},
	} {
		c.Box(50+float64(i)*218, 74, 206, 64, draw.Agent, p[0], p[1])
	}
	c.Text(50, 170, draw.Small, "Uses rules or a model. Never reads a file or a table of documents itself.")
	door := c.Box(330, 234, 300, 60, draw.Plain, "ports/documents", "get, list, search, what changed")
	c.Down("asks", pt{X: 480, Y: 190}, door.Y)
	c.Area(30, 338, 900, 172, "Document store, one of these")
	c.Down("", door.Bottom(0), 338)
	c.Box(50, 384, 424, 82, draw.Store, "The one Argus comes with", "files in, text and passages kept, search by words",
		"and by meaning, every version readable")
	c.Box(486, 384, 206, 82, draw.Store, "In memory", "for tests and quick tries")
	c.Box(704, 384, 206, 82, draw.Quiet, "Yours", "a wiki, a search server, a records system")
	c.Text(50, 492, draw.Small, "Needs no model, and knows nothing of facts.")
	return c
}

// newDocument follows one new document up into the knowledge base.
func newDocument() *canvas {
	c := draw.New(960, 310, "How the knowledge base hears of a new document")
	file := c.Box(30, 40, 160, 80, draw.Source, "A new document", "in the document store")
	list := c.Box(240, 40, 190, 80, draw.Store, "The list of changes", "new, changed or deleted")
	job := c.Box(480, 40, 190, 80, draw.Agent, "A job reads it", "in the background")
	facts := c.Box(740, 40, 190, 80, draw.Store, "Facts", "each with a quote from it")
	c.Across("", file.Right(0), list.X)
	c.Across("", list.Right(0), job.X)
	c.Across("", job.Right(0), facts.X)
	gone := c.Box(480, 200, 190, 80, draw.Quiet, "It was deleted", "what was read from it goes too")
	c.Arrow("", list.Bottom(0), pt{X: 335, Y: 240}, gone.Left(0))
	c.Arrow("", gone.Right(0), pt{X: 835, Y: 240}, facts.Bottom(0))
	return c
}

// layersPhone is layers for a phone.
func layersPhone(p *phone) {
	p.Area("Knowledge base", func() {
		p.Pair(draw.Agent, []string{"Ontology", "kinds and links"}, []string{"Facts", "with their quotes"})
		p.Pair(draw.Agent, []string{"Entities", "who and what"}, []string{"Answers", "ask, review, alerts"})
		p.Say(draw.Small, "Uses rules or a model. Never reads a file or a table of documents itself.")
	})
	p.Down("asks")
	p.Box(draw.Plain, "ports/documents", "get, list, search, what changed")
	p.Down("")
	p.Area("Document store, one of these", func() {
		p.Box(draw.Store, "The one Argus comes with",
			"files in, text and passages kept, search by words and by meaning, every version readable")
		p.Box(draw.Store, "In memory", "for tests and quick tries")
		p.Box(draw.Quiet, "Yours", "a wiki, a search server, a records system")
		p.Say(draw.Small, "Needs no model, and knows nothing of facts.")
	})
}

// newDocumentPhone is newDocument for a phone.
func newDocumentPhone(p *phone) {
	p.Box(draw.Source, "A new document", "in the document store")
	p.Down("")
	p.Box(draw.Store, "The list of changes", "new, changed or deleted")
	p.Branch(func() {
		p.Box(draw.Agent, "A job reads it", "in the background")
		p.Down("")
		p.Box(draw.Store, "Facts", "each with a quote from it")
		p.Box(draw.Quiet, "It was deleted", "what was read from it goes too")
	})
}
