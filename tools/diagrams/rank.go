// The diagrams of how a search is put in order, and of what stands in for a model.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// reordered are three things a search found, in its order, and the place the reranker gives each.
var reordered = []struct {
	text string
	to   int
	tone draw.Tone
}{
	{"Acme Corp", 1, draw.Plain},
	{"Summit costs 40 dollars", 2, draw.Plain},
	{"Acme Corp subscribes to Summit", 0, draw.Store},
}

// rerankers are the algorithms that can order results: the name, what comes first, and what it needs.
var rerankers = [][3]string{
	{"words", "what covers the question", "no model"},
	{"none", "keeps the order", "no model"},
	{"diverse", "new things before repeats", "no model"},
	{"near", "few links away", "no model"},
	{"model", "what a model prefers", "a model, else words"},
	{"service", "what your service prefers", "a service, else words"},
}

// reranker follows a question from the search methods over one joined list to the order people see.
func reranker() *canvas {
	c := draw.New(960, 500, "The reranker puts what the search found in the best order for the question")
	c.Box(30, 30, 900, 50, draw.People, "“Which plan does Acme Corp subscribe to?”")
	c.Text(30, 116, draw.Heading, "The search found")
	c.Text(620, 116, draw.Heading, "People see")
	c.Area(400, 132, 160, 190, "Reranker")
	c.Note(414, 188, 132, draw.Body, "Reads the question next to every result.")
	for i, r := range reordered {
		y := 132 + float64(i)*66
		b := c.Box(30, y, 310, 54, r.tone, r.text)
		c.Across("", b.Right(0), 400)
		to := c.Box(620, 132+float64(r.to)*66, 310, 54, r.tone, r.text)
		c.Across("", pt{X: 560, Y: to.Y + 27}, to.X)
	}
	c.Text(30, 366, draw.Strong, "Pick one. If it fails, the search keeps its own order.")
	for i, r := range rerankers {
		c.Box(30+float64(i)*151, 384, 145, 96, rerankTone(r), r[0], r[1])
	}
	return c
}

// rerankTone marks what runs without a model.
func rerankTone(r [3]string) draw.Tone {
	if r[2] == "no model" {
		return draw.Agent
	}
	return draw.Quiet
}

// rerankerPhone is reranker for a phone.
func rerankerPhone(p *phone) {
	p.Box(draw.People, "“Which plan does Acme Corp subscribe to?”")
	p.Down("")
	p.Area("The search found", func() {
		for _, r := range reordered {
			p.Box(r.tone, r.text)
		}
	})
	p.Down("")
	p.Box(draw.Agent, "Reranker", "Reads the question next to every result.")
	p.Down("")
	p.Area("People see", func() {
		for to := range reordered {
			for _, r := range reordered {
				if r.to == to {
					p.Box(r.tone, r.text)
				}
			}
		}
	})
	p.Say(draw.Strong, "Pick one. If it fails, the search keeps its own order.")
	for _, r := range rerankers {
		p.Card(rerankTone(r), r[0], [2]string{"First", r[1]}, [2]string{"Needs", r[2]})
	}
}

// standIns are the steps that can ask a model, and what runs when there is none.
var standIns = [][3]string{
	{"Read texts", "understands free wording", "patterns and word lists"},
	{"End old facts", "judges unclear wording", "phrases such as “moved from”"},
	{"Summarise", "writes the sentences", "fixed sentences, same citations"},
	{"Search", "finds similar meanings", "finds similar spellings"},
	{"Order results", "scores the first 20", "compares the words"},
	{"Answer", "words the answer", "fixed wording, same facts and quotes"},
	{"Grade answers", "judges free text", "checks facts, gaps and queries"},
	{"Group documents", "by meaning, with names", "by shared words, a field or a subject"},
	{"File by subject", "reads what words miss", "by the words of each subject"},
}

// What has no rules, and what happens there.
const (
	withoutRules     = "Two actions of automations and the labels of clusters have no rules"
	withoutRulesText = "They say that no model is switched on. Everything else goes on."
)

// withoutModel puts each step next to the rules that stand in for the model.
func withoutModel() *canvas {
	c := draw.New(960, 720, "Every step from a file to an answer has rules that need no model")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(220, 48, draw.Heading, "A model")
	c.Text(570, 48, draw.Heading, "Without one, rules")
	for i, s := range standIns {
		y := 64 + float64(i)*60
		c.Text(30, y+31, draw.Strong, s[0])
		a := c.Box(220, y, 270, 50, draw.Quiet, "", s[1])
		b := c.Box(570, y, 360, 50, draw.Agent, "", s[2])
		c.Across("", a.Right(0), b.X)
	}
	c.Box(30, 620, 900, 74, draw.Plain, withoutRules, withoutRulesText)
	return c
}

// withoutModelPhone is withoutModel for a phone.
func withoutModelPhone(p *phone) {
	p.Say(draw.Small, "What a model does at each step, and which rules do it without one")
	for _, s := range standIns {
		p.Card(draw.Agent, s[0], [2]string{"A model", s[1]}, [2]string{"Without one, rules", s[2]})
	}
	p.Box(draw.Plain, withoutRules, withoutRulesText)
}

// packages are the layers of the code from the top, each with its packages. A layer imports only what is below it.
var packages = []struct {
	name, text string
	tone       draw.Tone
	parts      [][2]string
}{
	{"Start", "the binary and the library", draw.Plain, [][2]string{{"cmd/argus", ""}, {"server", ""}}},
	{"Put together", "", draw.Plain, [][2]string{{"internal/rest", "only HTTP"},
		{"internal/demo", "sample data"}, {"internal/core", "opens and wires the parts"}}},
	{"Parts", "never import what is above", draw.Agent, [][2]string{
		{"internal/registry, extraction, knowledge, review, search, ask and the others", "one per subject"}}},
	{"Tools", "know no part", draw.Store, [][2]string{{"internal/algo", "algorithms by name"},
		{"internal/kit", "database, jobs, RDF, settings"}, {"ports", "what a host can plug in"}}},
}

// packageLayers shows which package may import which.
func packageLayers() *canvas {
	c := draw.New(960, 500, "The packages of core: each layer imports only what is below it")
	for i, l := range packages {
		y := 30 + float64(i)*114
		c.Area(30, y, 900, 98, "")
		c.Text(46, y+38, draw.Strong, l.name)
		c.Text(46, y+58, draw.Small, l.text)
		w := (660 - float64(len(l.parts)-1)*12) / float64(len(l.parts))
		for j, p := range l.parts {
			c.Box(254+float64(j)*(w+12), y+11, w, 76, l.tone, p[0], lines(p[1])...)
		}
		if i > 0 {
			c.Down("", pt{X: 130, Y: y - 16}, y)
		}
	}
	return c
}

// lines is a text as the lines of a box, none for an empty one.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return []string{text}
}

// packageLayersPhone is packageLayers for a phone.
func packageLayersPhone(p *phone) {
	for i, l := range packages {
		if i > 0 {
			p.Down("may import")
		}
		p.Area(l.name, func() {
			if l.text != "" {
				p.Say(draw.Small, l.text)
			}
			for _, x := range l.parts {
				p.Box(l.tone, x[0], lines(x[1])...)
			}
		})
	}
}
