// The drawings about bringing order into many documents: the three ways to do it, and how well groups agree with those
// of people. They are in docs/pages/how-it-works.html, quality.html and clusters.html.

package main

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/tools/draw"
)

// sorts are the ways to sort documents: the name, what each answers, an example, and what the graph can get of it.
var sorts = [3][4]string{
	{"Clusters", "Which documents are alike right now?", "300 reports of one error",
		"a pattern or a topic that you pin"},
	{"Taxonomies", "What is each document about?", "Payments, and in it Refunds",
		"the subjects, when you switch it on"},
	{"Records", "What is in the fields of each JSON object?", "all alerts of host web-02",
		"the fields that name things or are facts"},
}

const sortsNote = "Clusters change with the settings and with new documents. Subjects stay, and one that you " +
	"touched changes only when you say so."

// sortingWays leads documents into each way, and each way to the graph.
func sortingWays() *canvas {
	c := draw.New(960, 420, "Three ways to bring order into many documents")
	docs := c.Box(30, 62, 150, 266, draw.Source, "Your documents", "calls, reports, tickets, entries, JSON")
	c.Text(230, 44, draw.Heading, "Sort them by")
	c.Text(540, 44, draw.Heading, "For example")
	c.Text(740, 44, draw.Heading, "The graph can get")
	for i, s := range sorts {
		y := 62 + float64(i)*92
		way := c.Box(230, y, 270, 82, draw.Agent, s[0], s[1])
		c.Across("", pt{X: docs.X + docs.W, Y: y + 41}, way.X)
		seen := c.Box(540, y, 160, 82, draw.Plain, "", s[2])
		c.Rule(way.Right(0), seen.Left(0))
		graph := c.Box(740, y, 190, 82, draw.Store, "", s[3])
		c.Across("", seen.Right(0), graph.X)
	}
	c.Box(30, 350, 900, 46, draw.Plain, "", sortsNote)
	return c
}

// sortingWaysPhone is sortingWays for a phone.
func sortingWaysPhone(p *phone) {
	p.Box(draw.Source, "Your documents", "calls, reports, tickets, entries, JSON")
	p.Down("")
	for _, s := range sorts {
		p.Card(draw.Agent, s[0], [2]string{"Sort them by", s[1]}, [2]string{"For example", s[2]},
			[2]string{"The graph can get", s[3]})
	}
	p.Box(draw.Plain, "", sortsNote)
}

// sorters are the ways to group texts that were scored, with the colour of each.
var sorters = [4]struct {
	name string
	tone draw.Tone
}{
	{"shared words", draw.Plain}, {"meaning, small model", draw.Source}, {"meaning, larger model", draw.Agent},
	{"labels by a language model", draw.Store},
}

// sorted are the scores of the sorters on public texts, as in the tables of docs/pages/clusters.html.
var sorted = [3]struct {
	name, what string
	scores     [4]float64
}{
	{"Newsgroup posts", "20 groups", [4]float64{0.18, 0.54, 0.64, 0.67}},
	{"Encyclopedia entries", "62 groups", [4]float64{0.35, 0.37, 0.44, 0.48}},
	{"Questions to a bank", "77 groups", [4]float64{0.33, 0.65, 0.83, 0.42}},
}

const sortedNote = "B-cubed F1, where 1.00 is the same groups as people made. 1,000 texts of each set, one run."

// sortingScores compares the groups with those of people.
func sortingScores() *canvas {
	c := draw.New(960, 430, "How well groups of texts agree with the groups that people made")
	x := 30.0
	for i, s := range sorters {
		c.Bar(x, 34, 14, 14, s.tone)
		c.Text(x+22, 46, draw.Body, s.name)
		x += [4]float64{150, 210, 215, 0}[i]
	}
	for i, r := range sorted {
		y := 78 + float64(i)*108
		c.Text(30, y+34, draw.Strong, r.name)
		c.Text(30, y+54, draw.Small, r.what)
		for j, v := range r.scores {
			c.Bar(230, y+float64(j)*22, v*640, 18, sorters[j].tone)
			c.Text(238+v*640, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 412, draw.Small, sortedNote)
	return c
}

// sortingScoresPhone is sortingScores for a phone.
func sortingScoresPhone(p *phone) {
	r := p.Reserve(100)
	for i, s := range sorters {
		y := r.Y + 2 + float64(i)*24
		p.Bar(r.X+2, y, 14, 14, s.tone)
		p.Text(r.X+24, y+12, draw.Body, s.name)
	}
	for _, g := range sorted {
		r := p.Reserve(138)
		p.Text(r.X+2, r.Y+16, draw.Strong, g.name)
		p.Text(r.X+2, r.Y+36, draw.Small, g.what)
		for j, v := range g.scores {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, sorters[j].tone)
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, sortedNote)
}
