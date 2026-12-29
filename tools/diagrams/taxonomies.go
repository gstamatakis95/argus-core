// The drawings of docs/pages/taxonomies.html: a tree with its documents, how it is made and kept, how a document finds
// its place, who decides about a change, what an
// algorithm of your own decides, and how a model drafts from the top down.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

const (
	treeMany   = "A document can be under up to three subjects. One that fits nowhere stays in Fits nowhere yet."
	treeModel  = "No step needs a language model. Each can use one when you switch it on."
	placePeers = "At every level only the subjects beside each other are compared."
	upkeepUndo = "Every change is in the history, and can be undone."
)

// treeLetters are documents of the example, each under a subject.
var treeLetters = []struct{ quote, subject string }{
	{"“My invoice has the wrong amount”", "Invoices"},
	{"“When does the refund reach my bank?”", "Refunds"},
	{"“The parcel never arrived”", "Delivery"},
}

// taxonomyTree is a small tree with a document under each narrow subject.
func taxonomyTree() *canvas {
	c := draw.New(960, 386, "A taxonomy goes from broad to narrow, and documents are filed under its subjects")
	c.Text(30, 44, draw.Heading, "Broad")
	c.Text(300, 44, draw.Heading, "Narrow")
	c.Text(600, 44, draw.Heading, "Documents")
	pay := c.Box(30, 108, 190, 60, draw.Store, "Payments")
	var at []draw.Rect
	for i, l := range treeLetters {
		y := 62 + float64(i)*90
		x := 300.0
		if i == 2 {
			x = 30
		}
		b := c.Box(x, y, 190, 60, draw.Store, l.subject)
		d := c.Box(600, y, 330, 60, draw.Source, l.quote)
		c.Rule(b.Right(0), d.Left(0))
		at = append(at, b)
	}
	c.Rule(pay.Right(-10), at[0].Left(0))
	c.Rule(pay.Right(10), at[1].Left(0))
	c.Box(30, 326, 900, 42, draw.Plain, treeMany)
	return c
}

// taxonomyTreePhone is taxonomyTree for a phone.
func taxonomyTreePhone(p *phone) {
	p.Say(draw.Small, "Broad subjects hold narrow ones, and documents are filed under them.")
	p.Area("Payments", func() {
		for _, l := range treeLetters[:2] {
			p.Box(draw.Store, l.subject)
			p.Down("")
			p.Box(draw.Source, l.quote)
			p.Skip()
		}
	})
	p.Skip()
	p.Box(draw.Store, treeLetters[2].subject)
	p.Down("")
	p.Box(draw.Source, treeLetters[2].quote)
	p.Box(draw.Plain, treeMany)
}

// treeSteps are the four steps of the work: what each is called, what it does, and what a model adds.
var treeSteps = [4][3]string{
	{"Draft", "Groups documents that use the same words, then groups again inside each group",
		"arranges the groups to fit the purpose"},
	{"Name", "Takes the words that tell a subject from its neighbours", "writes names and definitions"},
	{"File", "Puts each new document where its words fit", "reads what the words could not place"},
	{"Keep", "Looks for subjects that are too full, too alike or missing", "judges each finding and says why"},
}

// taxonomyWork shows the four steps, with and without a model.
func taxonomyWork() *canvas {
	c := draw.New(960, 356, "The four steps of the work on a taxonomy")
	for i, s := range treeSteps {
		x := 30 + float64(i)*232
		b := c.Box(x, 30, 204, 132, draw.Agent, s[0], s[1])
		m := c.Box(x, 196, 204, 84, draw.Plain, "With a model", s[2])
		c.Rule(b.Bottom(0), m.Top(0))
		if i < 3 {
			c.Across("", b.Right(0), x+232)
		}
	}
	c.Box(30, 300, 900, 40, draw.Plain, treeModel)
	return c
}

// taxonomyWorkPhone is taxonomyWork for a phone.
func taxonomyWorkPhone(p *phone) {
	for i, s := range treeSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Agent, s[0], s[1], "With a model: "+s[2])
	}
	p.Box(draw.Plain, treeModel)
}

// taxonomyPlace follows one document down the tree.
func taxonomyPlace() *canvas {
	c := draw.New(960, 350, "A document goes down the tree, one level at a time")
	doc := c.Box(30, 112, 230, 100, draw.Source, "A new letter", "“When does the refund reach my bank?”")
	c.Text(330, 44, draw.Heading, "First level")
	c.Text(670, 44, draw.Heading, "Second level")
	pay := c.Box(330, 62, 220, 64, draw.Store, "Payments", "fits best")
	c.Box(330, 138, 220, 50, draw.Plain, "Sign-in")
	c.Box(330, 200, 220, 50, draw.Plain, "Delivery")
	c.Arrow("", doc.Right(0), pt{X: 295, Y: 162}, pt{X: 295, Y: 94}, pay.Left(0))
	ref := c.Box(670, 62, 260, 64, draw.Store, "Refunds", "fits best, filed here")
	c.Box(670, 138, 260, 50, draw.Plain, "Invoices")
	c.Across("", pay.Right(0), ref.X)
	c.Box(30, 284, 900, 42, draw.Plain, placePeers)
	return c
}

// taxonomyPlacePhone is taxonomyPlace for a phone.
func taxonomyPlacePhone(p *phone) {
	p.Box(draw.Source, "A new letter", "“When does the refund reach my bank?”")
	p.Down("")
	p.Area("First level", func() {
		p.Box(draw.Store, "Payments", "fits best")
		p.Pair(draw.Plain, []string{"Sign-in"}, []string{"Delivery"})
	})
	p.Down("")
	p.Area("Second level", func() {
		p.Box(draw.Store, "Refunds", "fits best, filed here")
		p.Box(draw.Plain, "Invoices")
	})
	p.Box(draw.Plain, placePeers)
}

// taxonomyUpkeep shows who decides about a change that argus finds.
func taxonomyUpkeep() *canvas {
	c := draw.New(960, 330, "Who decides about a change that Argus finds")
	found := c.Box(30, 90, 220, 90, draw.Agent, "Argus finds a change", "18 letters about gift cards fit nowhere")
	ask := c.Box(330, 90, 230, 90, draw.Agent, "Has a person touched these subjects?")
	c.Across("", found.Right(0), ask.X)
	made := c.Box(700, 30, 230, 74, draw.Store, "Argus makes it", "and says so")
	wait := c.Box(700, 166, 230, 74, draw.People, "It waits for you", "accept it or turn it down")
	c.Arrow("no", ask.Right(-23), pt{X: 630, Y: 112}, pt{X: 630, Y: 67}, made.Left(0))
	c.Arrow("yes", ask.Right(23), pt{X: 630, Y: 158}, pt{X: 630, Y: 203}, wait.Left(0))
	c.Box(30, 270, 900, 42, draw.Plain, upkeepUndo)
	return c
}

// taxonomyUpkeepPhone is taxonomyUpkeep for a phone.
func taxonomyUpkeepPhone(p *phone) {
	p.Box(draw.Agent, "Argus finds a change", "18 letters about gift cards fit nowhere")
	p.Down("")
	p.Box(draw.Agent, "Has a person touched these subjects?")
	p.Branch(func() {
		p.Down("no")
		p.Box(draw.Store, "Argus makes it", "and says so")
		p.Down("yes")
		p.Box(draw.People, "It waits for you", "accept it or turn it down")
	})
	p.Box(draw.Plain, upkeepUndo)
}

// swapSteps are the four steps as an algorithm sees them: what it answers with, and what Argus does with that.
var swapSteps = [4][4]string{
	{"Builder", "a tree of subjects", "Shared code", "checks it and keeps it"},
	{"Namer", "names", "Shared code", "keeps the names people gave"},
	{"Filer", "places for each document", "Shared code", "puts what people decided first, finds the quotes"},
	{"Keeper", "changes that would help", "Shared code", "makes or suggests each, with undo"},
}

// swapAgain says when documents are filed again.
const swapAgain = "Name another filer in the settings, and every document is filed again."

// taxonomySwap shows what an algorithm decides, and what stays when it is swapped.
func taxonomySwap() *canvas {
	c := draw.New(960, 350, "An algorithm only answers, and shared code does the rest")
	for i, s := range swapSteps {
		x := 30 + float64(i)*232
		a := c.Box(x, 30, 204, 84, draw.Source, s[0], s[1])
		b := c.Box(x, 160, 204, 108, draw.Agent, s[2], s[3])
		c.Down("", a.Bottom(0), b.Y)
	}
	c.Box(30, 292, 900, 40, draw.Plain, swapAgain)
	return c
}

// taxonomySwapPhone is taxonomySwap for a phone.
func taxonomySwapPhone(p *phone) {
	for _, s := range swapSteps {
		p.Box(draw.Source, s[0], s[1])
		p.Down("")
		p.Box(draw.Agent, s[2], s[3])
		p.Skip()
	}
	p.Box(draw.Plain, swapAgain)
}

// downSteps are the steps of a draft from the top down.
var downSteps = [3][2]string{
	{"Read a sample", "Each document gets a topic, in the words of the model"},
	{"Make one level", "Topics that belong together become a subject"},
	{"Look for the rest", "Many documents without a place get more subjects"},
}

const (
	downAgain = "The same again inside each subject with many documents, until the tree is as deep as you want"
	downOther = "The other documents are filed by words, without a model."
)

// taxonomyTopDown shows how a model drafts a tree from the top down.
func taxonomyTopDown() *canvas {
	c := draw.New(960, 330, "A draft from the top down, one level at a time")
	var at []draw.Rect
	for i, s := range downSteps {
		x := 30 + float64(i)*306
		at = append(at, c.Box(x, 30, 288, 96, draw.Agent, s[0], s[1]))
		if i > 0 {
			c.Across("", at[i-1].Right(0), x)
		}
	}
	again := c.Box(183, 184, 594, 60, draw.Agent, downAgain)
	c.Down("", at[2].Bottom(-100), again.Y)
	c.Arrow("", again.Left(0), pt{X: 120, Y: 214}, at[0].Bottom(-54))
	c.Box(30, 272, 900, 40, draw.Plain, downOther)
	return c
}

// taxonomyTopDownPhone is taxonomyTopDown for a phone.
func taxonomyTopDownPhone(p *phone) {
	for _, s := range downSteps {
		p.Box(draw.Agent, s[0], s[1])
		p.Down("")
	}
	p.Box(draw.Agent, downAgain)
	p.Box(draw.Plain, downOther)
}
