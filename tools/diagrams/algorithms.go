// The drawings of docs/pages/algorithms.html: the twenty-three steps with what can fill them, what an algorithm may do,
// and how the profile discovery works.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// algorithmRows are the steps, the question each answers, and its algorithms.
var algorithmRows = [][4]string{
	{"reader", "What does this text say?", "heuristic", "model"},
	{"discovery", "Which kinds and links are there?", "evidence", "profile"},
	{"population", "Which facts fit the ontology?", "mapping", ""},
	{"resolution", "Are these two the same thing?", "weighted", ""},
	{"contradiction", "Does this end an older fact?", "rules", "model"},
	{"dedupe", "Do we have this fact already?", "near", ""},
	{"summaries", "What do we know about it?", "template", "model"},
	{"review_order", "What should a person check first?", "learned", ""},
	{"patterns", "Which documents say the same?", "shared_words", ""},
	{"topics", "Which are about the same?", "kmeans", ""},
	{"cluster_names", "What is a topic called?", "words", "model"},
	{"cluster_labels", "Which label fits it?", "model", ""},
	{"cluster_map", "Where is it on the map?", "stress", ""},
	{"pattern_fields", "What do the places mean?", "words", "model"},
	{"cluster_explain", "What is a cluster about?", "numbers", "model"},
	{"cluster_check", "What may be wrong with it?", "distances", "model"},
	{"cluster_regroup", "Which topics go together?", "words", "model"},
	{"cluster_news", "What changed?", "numbers", "model"},
	{"taxonomy_build", "Which subjects are there?", "groups", "model, topdown"},
	{"taxonomy_names", "What is a subject called?", "words", "model"},
	{"taxonomy_filing", "Which subjects is it about?", "words", "model"},
	{"taxonomy_upkeep", "Does the tree still fit?", "counts", "model"},
	{"reranker", "Which result comes first?", "words", "model and 4 more"},
}

// algorithmSteps lines up the steps, each with its algorithms and a free place.
func algorithmSteps() *canvas {
	c := draw.New(960, 1676, "Twenty-three steps, and the algorithms that can fill each one")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(390, 48, draw.Heading, "Standard")
	c.Text(590, 48, draw.Heading, "Also there")
	c.Text(780, 48, draw.Heading, "Yours")
	for i, s := range algorithmRows {
		y := 66 + float64(i)*69
		c.Text(30, y+24, draw.Strong, s[0])
		c.Text(30, y+45, draw.Small, s[1])
		c.Across("", pt{X: 300, Y: y + 28}, 390)
		c.Box(390, y, 180, 56, draw.Agent, s[2])
		if s[3] != "" {
			c.Box(590, y, 170, 56, draw.Agent, s[3])
		}
		c.Box(780, y, 150, 56, draw.Quiet, "any name")
	}
	return c
}

// algorithmDecides shows the line between deciding and saving.
func algorithmDecides() *canvas {
	c := draw.New(960, 290, "An algorithm decides, and shared code does the rest")
	in := c.Box(30, 86, 170, 96, draw.Store, "What is known", "for example two entities and their facts")
	c.Area(250, 30, 250, 212, "You can swap this")
	algo := c.Box(270, 86, 210, 96, draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	c.Area(550, 30, 380, 212, "This stays the same")
	for i, s := range [][2]string{
		{"Save it", "with its history"}, {"Ask a person", "when it is unsure"},
		{"Respect people", "what they fixed stays"}, {"Undo", "any change, any time"},
	} {
		c.Box(566+float64(i%2)*178, 76+float64(i/2)*78, 170, 66, draw.Plain, s[0], s[1])
	}
	c.Across("", in.Right(0), algo.X)
	c.Across("", algo.Right(0), 550)
	return c
}

// algorithmStepsPhone is algorithmSteps for a phone.
func algorithmStepsPhone(p *phone) {
	for _, s := range algorithmRows {
		pairs := [][2]string{{"Standard", s[2]}}
		if s[3] != "" {
			pairs = append(pairs, [2]string{"Also there", s[3]})
		}
		p.Area(s[0], func() {
			p.Say(draw.Small, s[1])
			p.Card(draw.Agent, "", pairs...)
		})
	}
	p.Box(draw.Quiet, "Yours", "Each step also takes one of your own, under any name.")
}

// algorithmDecidesPhone is algorithmDecides for a phone.
func algorithmDecidesPhone(p *phone) {
	p.Box(draw.Store, "What is known", "for example two entities and their facts")
	p.Down("")
	p.Area("You can swap this", func() {
		p.Box(draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	})
	p.Down("")
	p.Area("This stays the same", func() {
		p.Pair(draw.Plain, []string{"Save it", "with its history"}, []string{"Ask a person", "when it is unsure"})
		p.Pair(draw.Plain, []string{"Respect people", "what they fixed stays"},
			[]string{"Undo", "any change, any time"})
	})
}

// profileSteps are the steps of the profile discovery, each with what it does.
var profileSteps = [][2]string{
	{"Read once", "things, their types and what they do"},
	{"Count", "which relations each word takes part in"},
	{"Group", "words that do the same are one class"},
	{"Connect", "one relation for each pair of kinds"},
	{"Read again", "with the draft ontology in hand"},
	{"Propose", "shared checks, then saved for review"},
}

// profileSides are what two words that mean the same and one that does not take part in.
var profileSides = [][2]string{
	{"client", "subscribes to a plan, reports a defect"},
	{"customer", "subscribes to a plan, reports a defect"},
	{"reseller", "sells a plan, operates a store"},
}

// profileDiagram lines up the steps, with the way back from the second reading, over an example of the grouping.
func profileDiagram() *canvas {
	c := draw.New(960, 470, "Profile reads twice and decides from counts in between")
	for i, s := range profileSteps {
		tone := draw.Agent
		if i == len(profileSteps)-1 {
			tone = draw.Store
		}
		b := c.Box(24+float64(i)*155, 40, 135, 112, tone, s[0], s[1])
		if i < len(profileSteps)-1 {
			c.Across("", b.Right(0), b.X+155)
		}
	}
	c.Arrow("what it adds goes through the counts again", pt{X: 711, Y: 152}, pt{X: 711, Y: 204}, pt{X: 246, Y: 204},
		pt{X: 246, Y: 152})
	c.Area(24, 244, 912, 200, "Grouping, by example")
	for i, s := range profileSides {
		c.Box(44, 284+float64(i)*50, 150, 40, draw.Source, s[0])
		c.Text(214, 309+float64(i)*50, draw.Small, s[1])
	}
	c.Box(640, 284, 276, 90, draw.Store, "One class", "client, also called customer")
	c.Box(640, 384, 276, 40, draw.Store, "A class of its own: reseller")
	c.Across("", pt{X: 480, Y: 329}, 640)
	c.Across("", pt{X: 480, Y: 404}, 640)
	return c
}

// profileDiagramPhone is profileDiagram for a phone.
func profileDiagramPhone(p *phone) {
	for i, s := range profileSteps {
		tone := draw.Agent
		if i == len(profileSteps)-1 {
			tone = draw.Store
		}
		p.Box(tone, s[0], s[1])
		if s[0] == "Read again" {
			p.Say(draw.Small, "what it adds goes through the counts again")
		}
		if i < len(profileSteps)-1 {
			p.Down("")
		}
	}
	p.Area("Grouping, by example", func() {
		for _, s := range profileSides {
			p.Box(draw.Source, s[0], s[1])
		}
		p.Down("")
		p.Box(draw.Store, "One class", "client, also called customer")
		p.Box(draw.Store, "A class of its own: reseller")
	})
}
