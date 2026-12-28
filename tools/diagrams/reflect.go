// The diagrams of Reflect, and of the options a question can have.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// looks are the kinds of sources Reflect starts from.
var looks = [][2]string{
	{"Summaries", "of the things you name"},
	{"Logic", "what follows from facts"},
	{"Passages", "of the documents"},
	{"Facts", "with their quotes"},
}

// reflectSearches are the tools of the model.
var reflectSearches = [][2]string{
	{"Search facts", "also in a period"},
	{"Search passages", "for what is no fact"},
	{"Read one entity", "all that is known"},
	{"Read around a source", "the text beside it"},
}

// reflectSays are the statements of an answer: the sentence, its mark, and when it is used.
var reflectSays = [][3]string{
	{"Globex left Slack in June. [1]", "stated", "a source says it"},
	{"The price was the likely reason. [2] [3]", "concluded", "worked out from its sources"},
	{"Who decided it is not known.", "missing", "nothing found says it"},
}

const (
	reflectQuestion = "“Why did Globex leave Slack?”"
	reflectAgain    = "Up to 6 rounds. Then it has to answer."
	reflectWall     = "Every search keeps to the two dates of the question, whatever the model asks for."
)

// reflects follows a question through the first look, the rounds and the marked answer.
func reflects() *canvas {
	c := draw.New(960, 640, "Reflect searches several times before it answers")
	c.Box(30, 30, 900, 50, draw.People, reflectQuestion)
	c.Text(30, 118, draw.Heading, "1. Argus takes a first look")
	for i, s := range looks {
		c.Box(30+float64(i)*230, 134, 210, 70, draw.Store, s[0], s[1])
	}
	c.Down("", pt{X: 480, Y: 204}, 236)
	c.Area(30, 236, 900, 176, "2. A model searches, reads and searches again")
	for i, s := range reflectSearches {
		c.Box(50+float64(i)*218, 284, 206, 70, draw.Agent, s[0], s[1])
	}
	c.Text(50, 388, draw.Small, reflectAgain+" "+reflectWall)
	c.Down("", pt{X: 480, Y: 412}, 444)
	c.Text(30, 466, draw.Heading, "3. The answer")
	for i, s := range reflectSays {
		y := 480 + float64(i)*50
		c.Box(30, y, 480, 42, draw.Plain, s[0])
		c.Text(540, y+26, draw.Strong, s[1])
		c.Text(660, y+26, draw.Body, s[2])
	}
	return c
}

// reflectsPhone is reflects for a phone.
func reflectsPhone(p *phone) {
	p.Box(draw.People, reflectQuestion)
	p.Down("")
	p.Area("1. Argus takes a first look", func() {
		for _, s := range looks {
			p.Box(draw.Store, s[0], s[1])
		}
	})
	p.Down("")
	p.Area("2. A model searches, reads and searches again", func() {
		for _, s := range reflectSearches {
			p.Box(draw.Agent, s[0], s[1])
		}
	})
	p.Say(draw.Small, reflectAgain+" "+reflectWall)
	p.Down("")
	p.Area("3. The answer", func() {
		for _, s := range reflectSays {
			p.Card(draw.Plain, s[0], [2]string{s[1], s[2]})
		}
	})
}

// askChoices are the groups of options, what is in each, and what holds without them.
var askChoices = [][3]string{
	{"Who answers", "rules, a model, or Reflect", "rules"},
	{"What it may rest on", "facts, passages, summaries, logic, facts held for review",
		"facts, passages where they help"},
	{"How much", "facts, passages, rounds, a budget in tokens or dollars", "a few of the best, no budget"},
	{"How searches rank", "a recipe and a reranker", "the settings"},
	{"Which time", "a day in the world, a moment of knowledge", "what the question says"},
}

// askOptions puts each group of options next to what holds without it.
func askOptions() *canvas {
	c := draw.New(960, 480, "A question alone is enough, and every option can be added to it")
	c.Box(30, 30, 900, 50, draw.People, "“What do we know about Globex?”")
	c.Text(30, 118, draw.Heading, "You can choose")
	c.Text(650, 118, draw.Heading, "If you do not")
	for i, s := range askChoices {
		y := 134 + float64(i)*66
		a := c.Box(30, y, 560, 56, draw.Agent, s[0], s[1])
		b := c.Box(650, y, 280, 56, draw.Quiet, "", s[2])
		c.Across("", a.Right(0), b.X)
	}
	return c
}

// askOptionsPhone is askOptions for a phone.
func askOptionsPhone(p *phone) {
	p.Box(draw.People, "“What do we know about Globex?”")
	for _, s := range askChoices {
		p.Card(draw.Agent, s[0], [2]string{"You can choose", s[1]}, [2]string{"If you do not", s[2]})
	}
}
