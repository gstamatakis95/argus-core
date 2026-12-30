// The drawing of what a schema in Postgres is made of.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// schemaParts are what the store adds to the tables of a domain, with the schemas that have it.
var schemaParts = [][3]string{
	{"kv", "what it remembers", "most schemas"},
	{"versions", "every version of every row", "schemas with a history"},
	{"blobs", "long texts, once each", "documents only"},
}

// schemaTables shows what one schema is made of.
func schemaTables() *canvas {
	c := draw.New(960, 330, "What the schema of one domain is made of")
	c.Area(30, 30, 900, 200, "One schema, such as knowledge")
	c.Box(50, 86, 230, 110, draw.Store, "Its own tables", "facts, entities, evidence", "as they are now")
	for i, p := range schemaParts {
		x := 310 + float64(i)*205
		c.Box(x, 86, 190, 76, draw.Plain, p[0], p[1])
		c.Center(x+95, 188, draw.Small, p[2])
	}
	c.Box(30, 252, 900, 58, draw.Quiet, "Row-level security",
		"Postgres shows a request the rows of its own workspace and namespace only.")
	return c
}

// schemaTablesPhone is schemaTables for a phone.
func schemaTablesPhone(p *phone) {
	p.Area("One schema, such as knowledge", func() {
		p.Box(draw.Store, "Its own tables", "facts, entities, evidence", "as they are now")
		for _, s := range schemaParts {
			p.Box(draw.Plain, s[0], s[1])
			p.Say(draw.Small, s[2])
		}
	})
	p.Skip()
	p.Box(draw.Quiet, "Row-level security",
		"Postgres shows a request the rows of its own workspace and namespace only.")
}
