// The diagrams of docs/ontology-versions.md: how an ontology is read and written without replaying its history.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// ontologyRead follows one read of the ontology, from the usual case to the rarest.
func ontologyRead() *canvas {
	c := draw.New(960, 330, "One read of the ontology")
	read := c.Box(30, 60, 170, 80, draw.Plain, "A read", "“the ontology, please”")
	mem := c.Box(270, 60, 270, 80, draw.Store, "Copy in memory", "the whole ontology, as last read")
	ask := c.Box(630, 60, 300, 80, draw.Agent, "Ask the change log", "Is there anything after change 1,204?")
	c.Across("", read.Right(0), mem.X)
	c.Across("", mem.Right(0), ask.X)
	c.Box(30, 210, 270, 90, draw.Plain, "Nothing new", "The copy is the answer. This is nearly every read.")
	c.Box(345, 210, 270, 90, draw.Plain, "A few new changes", "Apply only those, keep the result for the next read.")
	c.Box(660, 210, 270, 90, draw.Plain, "No copy in memory", "Load the stored copy from Postgres, then the same.")
	c.Rule(pt{X: 795, Y: 140}, pt{X: 795, Y: 175}, pt{X: 165, Y: 175})
	for _, x := range []float64{165, 480, 795} {
		c.Down("", pt{X: x, Y: 175}, 210)
	}
	return c
}

// ontologyCopies shows the change log and which full copies of the ontology are kept beside it.
func ontologyCopies() *canvas {
	c := draw.New(960, 340, "Every change stores the whole ontology, and older copies thin out")
	c.Text(30, 74, draw.Strong, "Change log")
	c.Text(30, 95, draw.Small, "kept for good")
	for i := range 30 {
		c.Shape(190+float64(i)*24.8, 56, 18, 44, draw.Plain, "change")
	}
	c.Text(30, 184, draw.Strong, "Full copies")
	c.Text(30, 205, draw.Small, "made with the change")
	for i := range 3 {
		c.Box(190+float64(i)*248, 156, 116, 60, draw.Store, "Kept")
	}
	c.Box(814, 156, 116, 60, draw.Store, "Newest")
	for _, x := range []float64{199, 447, 695, 918} {
		c.Down("", pt{X: x, Y: 100}, 156)
	}
	c.Box(30, 250, 435, 64, draw.Plain, "Reading today's version", "The newest copy is the answer.")
	c.Box(495, 250, 435, 64, draw.Plain, "Reading an old version", "The kept copy before it, plus a few changes.")
	return c
}

// ontologySpeed compares the time of one read before and after, on a scale where each step is ten times the last.
func ontologySpeed() *canvas {
	c := draw.New(960, 372, "Time to read the latest ontology, before and after")
	const left, decade = 250, 132.0
	for i, l := range []string{"0.1 ms", "1 ms", "10 ms", "100 ms", "1 s", "10 s"} {
		x := left + float64(i)*decade
		c.Text(x+5, 50, draw.Small, l)
		c.Rule(pt{X: x, Y: 38}, pt{X: x, Y: 316})
	}
	rows := []struct {
		name          string
		before, after float64
		was, is       string
	}{
		{"100 changes", 1.68, 0.77, "5 ms", "0.6 ms"},
		{"1,000 changes", 3.08, 0.98, "120 ms", "1 ms"},
		{"10,000 changes", 5.04, 1.42, "11 s", "2.6 ms"},
	}
	for i, r := range rows {
		y := 66 + float64(i)*84
		c.Text(30, y+36, draw.Strong, r.name)
		c.Bar(left, y, r.before*decade, 26, draw.People)
		c.Bar(left, y+32, r.after*decade, 26, draw.Store)
		c.Text(170, y+18, draw.Small, r.was)
		c.Text(170, y+50, draw.Small, r.is)
	}
	c.Note(30, 346, 900, draw.Small, "Rose is before, green is after. Each step to the right is ten times longer.")
	return c
}

// plannedChange shows an edit that would clash with a change planned for a later day.
func plannedChange() *canvas {
	c := draw.New(960, 336, "An edit that clashes with a planned change")
	c.Text(200, 48, draw.Strong, "June")
	c.Text(605, 48, draw.Strong, "From 1 July")
	c.Rule(pt{X: 590, Y: 34}, pt{X: 590, Y: 206})
	c.Text(30, 98, draw.Strong, "Planned")
	c.Box(200, 66, 380, 60, draw.Store, "Customer")
	c.Box(600, 66, 330, 60, draw.Store, "Account", "the class gets a new name")
	c.Text(30, 170, draw.Strong, "Later edit")
	c.Box(200, 144, 380, 60, draw.Agent, "Add a class “Account”", "fine today")
	c.Box(600, 144, 330, 60, draw.Quiet, "Two classes “Account”", "not allowed")
	c.Box(200, 236, 380, 70, draw.Plain, "The edit is refused", "Whoever made it is told why, right away.")
	c.Box(600, 236, 330, 70, draw.People, "An agent's edit goes to review", "A person has the last word.")
	c.Down("", pt{X: 390, Y: 204}, 236)
	c.Across("", pt{X: 580, Y: 271}, 600)
	return c
}
