// The drawings of docs/pages/clusters.html: the two levels, what the measures say, what pinning does, and what a
// language model adds.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

const (
	clusterDiffer = "[…] stands where the documents of a pattern differ. " +
		"A document that is like no other stays on its own."
	clusterWrites = "Moving the settings writes nothing to the graph. Only a pin does, and it can be taken back."
)

// clusterEvents are documents of the example, with the pattern of each.
var clusterEvents = []struct {
	docs    [2]string
	pattern string
}{
	{[2]string{"Access denied for user amara", "Access denied for user bruno"}, "Access denied for user […]"},
	{[2]string{"chen was locked out for 15 minutes", "emil was locked out for 30 minutes"},
		"[…] was locked out for […] minutes"},
	{[2]string{"edge-1 blocked a scan of 60 ports", "edge-3 blocked a scan of 220 ports"},
		"[…] blocked a scan of […] ports"},
}

// clusterTopics are the topics of the example, and what each holds.
var clusterTopics = [2][2]string{{"Sign-in", "2 patterns"}, {"Network", "1 pattern"}}

// clusterLevels goes from documents to patterns to topics.
func clusterLevels() *canvas {
	c := draw.New(960, 460, "Documents with the same wording form a pattern, and those with the same meaning a topic")
	c.Text(30, 44, draw.Heading, "Documents")
	c.Text(390, 44, draw.Heading, "Patterns, the same wording")
	c.Text(716, 44, draw.Heading, "Topics, the same meaning")
	var to []draw.Rect
	for i, e := range clusterEvents {
		y := 62 + float64(i)*110
		p := c.Box(390, y+16, 260, 60, draw.Agent, e.pattern)
		for j, d := range e.docs {
			b := c.Box(30, y+float64(j)*48, 310, 42, draw.Source, d)
			c.Rule(b.Right(0), p.Left(-10+float64(j)*20))
		}
		to = append(to, p)
	}
	one := c.Box(720, 112, 210, 80, draw.Store, clusterTopics[0][0], clusterTopics[0][1])
	two := c.Box(720, 288, 210, 80, draw.Store, clusterTopics[1][0], clusterTopics[1][1])
	c.Rule(to[0].Right(0), one.Left(-14))
	c.Rule(to[1].Right(0), one.Left(14))
	c.Rule(to[2].Right(0), two.Left(0))
	c.Box(30, 396, 900, 42, draw.Plain, clusterDiffer)
	return c
}

// clusterLevelsPhone is clusterLevels for a phone.
func clusterLevelsPhone(p *phone) {
	p.Say(draw.Small, "Documents with the same wording form patterns, and patterns with the same meaning topics.")
	event := func(i int) {
		e := clusterEvents[i]
		p.Box(draw.Source, e.docs[0])
		p.Box(draw.Source, e.docs[1])
		p.Down("")
		p.Box(draw.Agent, e.pattern)
	}
	p.Area(clusterTopics[0][0]+", "+clusterTopics[0][1], func() {
		event(0)
		p.Skip()
		event(1)
	})
	p.Area(clusterTopics[1][0]+", "+clusterTopics[1][1], func() { event(2) })
	p.Box(draw.Plain, clusterDiffer)
}

// clusterSources are what topics can come from: the name, and what a topic is then.
var clusterSources = [5][3]string{
	{"Subjects", "A subject of your taxonomy", "From one level of its tree"},
	{"Meaning", "About the same thing", "Argus finds it with an embedding model"},
	{"Shared words", "The same telling words", "Argus finds it without a model"},
	{"A field", "One value of the field", "Such as severity high"},
	{"Labels", "A label from a language model", "By your own criterion, when you start it"},
}

const (
	clusterSame = "Patterns, pictures and measures work the same for all of them"
	clusterInto = "Look inside one subject or value, and choose again for its documents alone"
)

// clusterFrom shows the things that topics can come from, and what is the same for all.
func clusterFrom() *canvas {
	c := draw.New(960, 502, "Topics come from subjects, meaning, words, a field or labels, and all else is the same")
	c.Text(30, 44, draw.Heading, "Topics come from")
	c.Text(300, 44, draw.Heading, "A topic is then")
	for i, s := range clusterSources {
		y := 62 + float64(i)*72
		b := c.Box(30, y, 200, 56, draw.Source, s[0])
		t := c.Box(300, y, 340, 56, draw.Store, s[1], s[2])
		c.Arrow("", b.Right(0), t.Left(0))
		c.Rule(t.Right(0), pt{X: 700, Y: 234})
	}
	c.Box(700, 166, 230, 136, draw.Agent, clusterSame)
	c.Box(30, 438, 900, 42, draw.Plain, clusterInto)
	return c
}

// clusterFromPhone is clusterFrom for a phone.
func clusterFromPhone(p *phone) {
	p.Say(draw.Small, "Topics come from one of these. A topic is then what stands below it.")
	for _, s := range clusterSources {
		p.Box(draw.Source, s[0])
		p.Down("")
		p.Box(draw.Store, s[1], s[2])
		p.Skip()
	}
	p.Box(draw.Agent, clusterSame)
	p.Box(draw.Plain, clusterInto)
}

// The words of the drawing of labels.
var (
	clusterAsk   = [2]string{"You say what to label by", "“root cause”, and the most calls"}
	clusterDraft = [2]string{"Propose labels", "from a sample, one call"}
	clusterSort  = [2]string{"Label 15 texts in a call", "with one there is, a new one or none"}
	clusterTidy  = [2]string{"Put the same together", "at the end, one call"}
	clusterPool  = [3]string{"The list of labels", "Expired token, full disk", "it grows as the model reads"}
	clusterUse   = [2]string{"Topics", "with patterns and pictures"}
)

const clusterStops = "It stops at the most calls you allow and keeps what it has. New documents wait until you go on."

// clusterLabels follows the documents from a criterion to labels.
func clusterLabels() *canvas {
	c := draw.New(960, 400, "A language model labels the documents a few at a time, from a list that grows")
	you := c.Box(30, 147, 220, 78, draw.People, clusterAsk[0], clusterAsk[1])
	first := c.Box(310, 40, 280, 66, draw.Agent, clusterDraft[0], clusterDraft[1])
	each := c.Box(310, 153, 280, 66, draw.Agent, clusterSort[0], clusterSort[1])
	last := c.Box(310, 266, 280, 66, draw.Agent, clusterTidy[0], clusterTidy[1])
	pool := c.Box(680, 40, 250, 179, draw.Store, clusterPool[0], clusterPool[1], clusterPool[2])
	use := c.Box(680, 266, 250, 66, draw.Store, clusterUse[0], clusterUse[1])
	c.Arrow("", you.Right(-20), pt{X: 280, Y: you.Right(-20).Y}, pt{X: 280, Y: first.Left(0).Y}, first.Left(0))
	c.Across("", first.Right(0), pool.X)
	c.Across("", each.Right(-14), pool.X)
	c.Arrow("", pt{X: pool.X, Y: each.Right(14).Y}, each.Right(14))
	c.Down("", pt{X: 450, Y: first.Y + first.H}, each.Y)
	c.Down("", pt{X: 450, Y: each.Y + each.H}, last.Y)
	c.Across("", last.Right(0), use.X)
	c.Box(30, 350, 900, 38, draw.Plain, clusterStops)
	return c
}

// clusterLabelsPhone is clusterLabels for a phone.
func clusterLabelsPhone(p *phone) {
	p.Box(draw.People, clusterAsk[0], clusterAsk[1])
	p.Down("")
	p.Box(draw.Agent, clusterDraft[0], clusterDraft[1])
	p.Down("")
	p.Box(draw.Agent, clusterSort[0], clusterSort[1])
	p.Box(draw.Store, clusterPool[0], clusterPool[1], clusterPool[2])
	p.Down("")
	p.Box(draw.Agent, clusterTidy[0], clusterTidy[1])
	p.Down("")
	p.Box(draw.Store, clusterUse[0], clusterUse[1])
	p.Box(draw.Plain, clusterStops)
}

// clusterMeasure is a measure: its name, what it is, and what is good.
var clusterMeasure = [3][3]string{
	{"Spread inside", "From the centre to the documents, on average", "Lower is tighter"},
	{"Gap to the nearest", "From the centre to the centre of the nearest other cluster", "Higher is further apart"},
	{"Separation", "How much closer the documents are to their own cluster than to the nearest other one",
		"Near 1 is clear, near 0 is on the border"},
}

// clusterDots are the documents of a drawn cluster, around its centre.
var clusterDots = []pt{{X: -46, Y: -30}, {X: 30, Y: -48}, {X: 52, Y: 16},
	{X: -20, Y: 50}, {X: -58, Y: 20}, {X: 14, Y: -20}}

// clusterMeasures draws two clusters and explains the three numbers beside them.
func clusterMeasures() *canvas {
	c := draw.New(960, 372, "What the three numbers of a cluster say")
	a, b := pt{X: 130, Y: 150}, pt{X: 390, Y: 150}
	for _, d := range clusterDots {
		c.Rule(a, pt{X: a.X + d.X, Y: a.Y + d.Y})
	}
	c.Dashed("", pt{X: a.X + 66, Y: a.Y}, pt{X: b.X - 14, Y: b.Y})
	for i, at := range []pt{a, b} {
		for _, d := range clusterDots {
			c.Dot(pt{X: at.X + d.X, Y: at.Y + d.Y}, []draw.Tone{draw.Source, draw.Plain}[i])
		}
		c.Dot(at, draw.Agent)
	}
	c.Center(a.X, 250, draw.Strong, "This cluster")
	c.Center(b.X, 250, draw.Strong, "The nearest other")
	c.Center(260, 290, draw.Small, "Dots are documents. The blue one in the middle is the centre.")
	for i, m := range clusterMeasure {
		c.Box(520, 30+float64(i)*108, 410, 98, draw.Agent, m[0], m[1], m[2])
	}
	return c
}

// clusterMeasuresPhone is clusterMeasures for a phone.
func clusterMeasuresPhone(p *phone) {
	p.Box(draw.Plain, "This cluster", "Dots are documents. The blue one in the middle is the centre.")
	p.Down("compared with")
	p.Box(draw.Plain, "The nearest other")
	p.Skip()
	for _, m := range clusterMeasure {
		p.Box(draw.Agent, m[0], m[1], m[2])
	}
}

// clusterPin shows a pinned cluster in the graph, and what happens to a new document.
func clusterPin() *canvas {
	c := draw.New(960, 430, "A pinned cluster is an entity of the graph, and new documents that fit are added")
	you := c.Box(30, 60, 180, 84, draw.People, "You pin a pattern", "and give it a name")
	c.Area(270, 30, 660, 222, "The graph")
	entity := c.Box(290, 74, 270, 84, draw.Store, "Locked out after wrong passwords", "a Pattern")
	c.Across("", you.Right(7), entity.X)
	topic := c.Box(740, 74, 170, 70, draw.Store, "Sign-in", "a Topic")
	c.Across("part of topic", pt{X: 560, Y: 109}, topic.X)
	c.Box(740, 160, 170, 78, draw.Store, "Globex", "named in its documents")
	c.Arrow("follows pattern", pt{X: 740, Y: 195}, pt{X: 425, Y: 195}, entity.Bottom(0))
	fresh := c.Box(30, 280, 180, 78, draw.Source, "A new document")
	fits := c.Box(290, 280, 270, 78, draw.Agent, "Does it fit?", "as close as the first ones were")
	c.Across("", fresh.Right(0), fits.X)
	in := c.Box(740, 280, 170, 78, draw.Store, "Added", "as evidence of the entity")
	c.Across("yes", fits.Right(0), in.X)
	c.Box(30, 376, 900, 40, draw.Plain, clusterWrites)
	return c
}

// clusterPinPhone is clusterPin for a phone.
func clusterPinPhone(p *phone) {
	p.Box(draw.People, "You pin a pattern", "and give it a name")
	p.Down("")
	p.Area("The graph", func() {
		p.Box(draw.Store, "Globex", "named in its documents")
		p.Down("follows pattern")
		p.Box(draw.Store, "Locked out after wrong passwords", "a Pattern")
		p.Down("part of topic")
		p.Box(draw.Store, "Sign-in", "a Topic")
	})
	p.Skip()
	p.Box(draw.Source, "A new document")
	p.Down("")
	p.Box(draw.Agent, "Does it fit?", "as close as the first ones were")
	p.Down("yes")
	p.Box(draw.Store, "Added", "as evidence of the entity")
	p.Box(draw.Plain, clusterWrites)
}

// clusterNamed is what happens to a topic when a language model names it: what the model sees and what it writes.
var clusterNamed = [3][3]string{
	{"Rules group", "all documents into topics", "with no language model"},
	{"The model sees", "backup, bucket, nightly", "and the beginnings of 3 documents"},
	{"The model writes", "Nightly backups that stop", "a sentence, and what is the same subject"},
}

const clusterNever = "The model never moves a document. One call names up to 20 topics, however large they are."

// clusterNames shows what a language model adds to the topics.
func clusterNames() *canvas {
	c := draw.New(960, 220, "What a language model adds to topics, when you turn it on")
	var last draw.Rect
	for i, s := range clusterNamed {
		tone := []draw.Tone{draw.Agent, draw.Source, draw.Store}[i]
		b := c.Box(30+float64(i)*320, 40, 260, 96, tone, s[0], s[1], s[2])
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Box(30, 160, 900, 42, draw.Plain, clusterNever)
	return c
}

// clusterNamesPhone is clusterNames for a phone.
func clusterNamesPhone(p *phone) {
	for i, s := range clusterNamed {
		if i > 0 {
			p.Down("")
		}
		p.Box([]draw.Tone{draw.Agent, draw.Source, draw.Store}[i], s[0], s[1], s[2])
	}
	p.Box(draw.Plain, clusterNever)
}

// clusterFact is how one reading of a pattern becomes facts: three documents, the fields, and what each document gives.
var clusterFact = [3][2]string{
	{"User amara is locked for 15 minutes", "amara, 15 minutes"},
	{"User chen is locked for 30 minutes", "chen, 30 minutes"},
	{"User emil is locked for 45 minutes", "emil, 45 minutes"},
}

const clusterFactOnce = "Read once, however many documents there are. " +
	"New documents of the pattern give their facts too."

// clusterFacts shows that a pattern is read once and gives the facts of all its documents.
func clusterFacts() *canvas {
	c := draw.New(960, 372, "A pattern is read once, and each of its documents gives its own facts")
	c.Area(30, 30, 300, 270, "Documents of the pattern")
	c.Area(660, 30, 270, 270, "Facts in the graph")
	read := c.Box(390, 74, 210, 84, draw.Agent, "Read the pattern", "user and minutes")
	check := c.Box(390, 200, 210, 84, draw.People, "You check the fields", "a thing, and a fact")
	for i, f := range clusterFact {
		y := 74 + float64(i)*73
		c.Box(46, y, 268, 60, draw.Source, f[0])
		c.Box(676, y, 238, 60, draw.Store, f[1])
	}
	c.Across("", pt{X: 330, Y: 116}, read.X)
	c.Down("", read.Bottom(0), check.Y)
	c.Across("", check.Right(0), 660)
	c.Box(30, 316, 900, 42, draw.Plain, clusterFactOnce)
	return c
}

// clusterFactsPhone is clusterFacts for a phone.
func clusterFactsPhone(p *phone) {
	p.Area("Documents of the pattern", func() {
		for _, f := range clusterFact {
			p.Box(draw.Source, f[0])
		}
	})
	p.Down("")
	p.Box(draw.Agent, "Read the pattern", "user and minutes")
	p.Down("")
	p.Box(draw.People, "You check the fields", "a thing, and a fact")
	p.Down("")
	p.Area("Facts in the graph", func() {
		for _, f := range clusterFact {
			p.Box(draw.Store, f[1])
		}
	})
	p.Box(draw.Plain, clusterFactOnce)
}
