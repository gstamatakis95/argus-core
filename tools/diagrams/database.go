// The drawings about the tables in Postgres: what a schema is made of, and how the database of an earlier release
// becomes one of today.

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

// upgradeSteps follows one schema of an earlier release.
func upgradeSteps() *canvas {
	c := draw.New(960, 400, "What the first start of a new argus does with the tables of an earlier one")
	was := c.Box(30, 86, 150, 96, draw.Store, "Before", "tables of v0.3.0")
	c.Area(220, 30, 500, 212, "One transaction for each schema")
	aside := c.Box(240, 86, 140, 96, draw.Plain, "1. Move aside", "nobody can write to it")
	fresh := c.Box(400, 86, 140, 96, draw.Plain, "2. New tables", "as in an empty database")
	rows := c.Box(560, 86, 140, 96, draw.Plain, "3. Copy rows", "history included")
	c.Center(470, 218, draw.Small, "Then the old tables go")
	now := c.Box(770, 86, 160, 96, draw.Store, "After", "the same data in fewer tables")
	c.Across("", was.Right(0), aside.X)
	c.Across("", aside.Right(0), fresh.X)
	c.Across("", fresh.Right(0), rows.X)
	c.Across("", rows.Right(0), now.X)
	failed := c.Box(770, 290, 160, 80, draw.Quiet, "As before", "nothing was changed or lost")
	c.Dashed("any step fails", pt{X: 470, Y: 242}, pt{X: 470, Y: 330}, failed.Left(0))
	return c
}

// upgradeStepsPhone is upgradeSteps for a phone.
func upgradeStepsPhone(p *phone) {
	p.Box(draw.Store, "Before", "tables of v0.3.0")
	p.Down("")
	p.Area("One transaction for each schema", func() {
		p.Box(draw.Plain, "1. Move aside", "nobody can write to it")
		p.Down("")
		p.Box(draw.Plain, "2. New tables", "as in an empty database")
		p.Down("")
		p.Box(draw.Plain, "3. Copy rows", "history included")
		p.Say(draw.Small, "Then the old tables go")
	})
	p.Branch(func() {
		p.Box(draw.Store, "After", "the same data in fewer tables")
		p.Box(draw.Quiet, "As before", "Any step fails: nothing was changed or lost")
	})
}
