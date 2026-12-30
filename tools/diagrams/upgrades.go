// The drawings about upgrades: the way from one version to the next, what happens to the tables, what an older argus
// does on a database that a newer one changed, and how a change of the tables is spread over two releases.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// upgradeStages are what a person does, in order.
var upgradeStages = [][]string{
	{"1. Read the notes", "what changes, and", "is there a way back"},
	{"2. Check", "what would change,", "without changing it"},
	{"3. Back up", "the database holds", "everything"},
	{"4. Stop and start", "the new one brings", "the database along"},
	{"5. Look", "/readyz says 200", "and the new version"},
}

// upgradeWay shows the steps, and the way back.
func upgradeWay() *canvas {
	c := draw.New(960, 300, "Five steps from one version to the next, and the way back")
	var boxes []draw.Rect
	for i, s := range upgradeStages {
		tone := draw.Plain
		if i == 3 {
			tone = draw.Agent
		}
		boxes = append(boxes, c.Box(30+float64(i)*184, 40, 164, 96, tone, s[0], s[1:]...))
		if i > 0 {
			c.Across("", boxes[i-1].Right(0), boxes[i].X)
		}
	}
	back := c.Box(214, 210, 716, 60, draw.Quiet, "The way back",
		"Restore the backup and start the old version. After additions only, the old version just starts.")
	c.Dashed("", boxes[4].Bottom(0), pt{X: boxes[4].Bottom(0).X, Y: back.Y})
	return c
}

// upgradeWayPhone is upgradeWay for a phone.
func upgradeWayPhone(p *phone) {
	for i, s := range upgradeStages {
		tone := draw.Plain
		if i == 3 {
			tone = draw.Agent
		}
		p.Box(tone, s[0], s[1:]...)
		if i < len(upgradeStages)-1 {
			p.Down("")
		}
	}
	p.Maybe("")
	p.Box(draw.Quiet, "The way back",
		"Restore the backup and start the old version. After additions only, the old version just starts.")
}

// upgradeSteps follows a database through one upgrade.
func upgradeSteps() *canvas {
	c := draw.New(960, 400, "What the first start of a new argus does with the database")
	was := c.Box(30, 86, 150, 96, draw.Store, "Before", "the tables of the", "version before")
	c.Area(220, 30, 500, 212, "One transaction for the whole database")
	compare := c.Box(240, 86, 140, 96, draw.Plain, "1. Compare", "which files did", "not run here yet")
	run := c.Box(400, 86, 140, 96, draw.Plain, "2. Run them", "schema after", "schema, in order")
	note := c.Box(560, 86, 140, 96, draw.Plain, "3. Note them", "with the version", "that ran them")
	c.Center(470, 218, draw.Small, "Other processes that start meanwhile wait")
	now := c.Box(770, 86, 160, 96, draw.Store, "After", "the same data in", "the new tables")
	c.Across("", was.Right(0), compare.X)
	c.Across("", compare.Right(0), run.X)
	c.Across("", run.Right(0), note.X)
	c.Across("", note.Right(0), now.X)
	failed := c.Box(770, 290, 160, 80, draw.Quiet, "As before", "nothing was", "changed or lost")
	c.Dashed("any step fails", pt{X: 470, Y: 242}, pt{X: 470, Y: 330}, failed.Left(0))
	return c
}

// upgradeStepsPhone is upgradeSteps for a phone.
func upgradeStepsPhone(p *phone) {
	p.Box(draw.Store, "Before", "the tables of the version before")
	p.Down("")
	p.Area("One transaction for the whole database", func() {
		p.Box(draw.Plain, "1. Compare", "which files did not run here yet")
		p.Down("")
		p.Box(draw.Plain, "2. Run them", "schema by schema, in order")
		p.Down("")
		p.Box(draw.Plain, "3. Note them", "with the version that ran them")
		p.Say(draw.Small, "Other processes that start meanwhile wait")
	})
	p.Branch(func() {
		p.Box(draw.Store, "After", "the same data in the new tables")
		p.Box(draw.Quiet, "As before", "Any step fails: nothing was changed or lost")
	})
}

// olderArgus shows what an argus does on a database with files that it does not know.
func olderArgus() *canvas {
	c := draw.New(960, 330, "What an older argus does on a database that a newer one changed")
	old := c.Box(30, 116, 190, 96, draw.Agent, "An older argus", "starts, or opens", "a new connection")
	ask := c.Box(300, 116, 220, 96, draw.Plain, "Files it does not know?",
		"The notes in the database", "say what each one did")
	on := c.Box(690, 40, 240, 96, draw.Store, "It goes on", "They only added tables,", "indexes or columns")
	stop := c.Box(690, 194, 240, 96, draw.Quiet, "It stops", "and says which version", "to start instead")
	c.Across("", old.Right(0), ask.X)
	up, down := ask.Right(-24), ask.Right(24)
	c.Arrow("additions", up, pt{X: 650, Y: up.Y}, pt{X: 650, Y: on.Left(0).Y}, on.Left(0))
	c.Dashed("anything else", down, pt{X: 650, Y: down.Y}, pt{X: 650, Y: stop.Left(0).Y}, stop.Left(0))
	return c
}

// olderArgusPhone is olderArgus for a phone.
func olderArgusPhone(p *phone) {
	p.Box(draw.Agent, "An older argus", "starts, or opens a new connection")
	p.Down("")
	p.Box(draw.Plain, "Files it does not know?", "The notes in the database say what each one did")
	p.Branch(func() {
		p.Box(draw.Store, "It goes on", "They only added tables, indexes or columns")
		p.Box(draw.Quiet, "It stops", "They did anything else, and it says which version to start instead")
	})
}

// twoReleases shows how a column is replaced while there is a way back all the time.
func twoReleases() *canvas {
	c := draw.New(960, 330, "Replacing a column in two releases")
	names := [][]string{{"Version 1", "name"}, {"Version 2", "name", "label"}, {"Version 3", "label"}}
	says := []string{"reads and writes name", "writes both, reads label", "name is dropped"}
	var boxes []draw.Rect
	for i, n := range names {
		x := 30 + float64(i)*330
		boxes = append(boxes, c.Area(x, 30, 240, 180, n[0]))
		for j, col := range n[1:] {
			c.Box(x+20+float64(j)*102, 82, 98, 54, draw.Store, col)
		}
		c.Center(x+120, 180, draw.Small, says[i])
		if i > 0 {
			c.Across("", boxes[i-1].Right(0), boxes[i].X)
		}
	}
	c.Box(30, 240, 570, 60, draw.Agent, "An addition", "Version 1 still runs on this database.")
	c.Box(690, 240, 240, 60, draw.Quiet, "One way", "Version 1 is stopped.")
	return c
}

// twoReleasesPhone is twoReleases for a phone.
func twoReleasesPhone(p *phone) {
	p.Area("Version 1", func() {
		p.Box(draw.Store, "name")
		p.Say(draw.Small, "reads and writes name")
	})
	p.Down("")
	p.Area("Version 2", func() {
		p.Pair(draw.Store, []string{"name"}, []string{"label"})
		p.Say(draw.Small, "writes both, reads label")
	})
	p.Box(draw.Agent, "An addition", "Version 1 still runs on this database.")
	p.Down("")
	p.Area("Version 3", func() {
		p.Box(draw.Store, "label")
		p.Say(draw.Small, "name is dropped")
	})
	p.Box(draw.Quiet, "One way", "Version 1 is stopped.")
}

// keptThings are what a person has, and what an upgrade does with each.
var keptThings = [][]string{
	{"Postgres", "upgraded in place,", "all of it or nothing"},
	{"Search documents", "built again from Postgres", "when their form changed"},
	{"argus.yaml", "read before anything else,", "a gone setting is named"},
	{"Files and vocabularies", "stay as they are"},
}

// upgradeTouches shows what an upgrade does with everything that outlives a process.
func upgradeTouches() *canvas {
	c := draw.New(960, 280, "What an upgrade does with everything that you keep")
	top := c.Box(360, 24, 240, 60, draw.Agent, "The new argus", "starts for the first time")
	c.Rule(top.Bottom(0), pt{X: 480, Y: 118})
	c.Rule(pt{X: 135, Y: 118}, pt{X: 825, Y: 118})
	for i, k := range keptThings {
		tone := draw.Store
		if i == 2 {
			tone = draw.Source
		}
		b := c.Box(30+float64(i)*230, 160, 210, 92, tone, k[0], k[1:]...)
		c.Down("", pt{X: b.Top(0).X, Y: 118}, b.Y)
	}
	return c
}

// upgradeTouchesPhone is upgradeTouches for a phone.
func upgradeTouchesPhone(p *phone) {
	p.Box(draw.Agent, "The new argus", "starts for the first time")
	p.Branch(func() {
		for i, k := range keptThings {
			tone := draw.Store
			if i == 2 {
				tone = draw.Source
			}
			p.Box(tone, k[0], k[1:]...)
		}
	})
}
