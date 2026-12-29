// The diagrams of docs/pages/streams.html: the way of a message, and what comes again after a crash.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// streamPath follows a message from the program that writes it to the facts.
func streamPath() *canvas {
	c := draw.New(960, 400, "A message is stored in the background, and only then is the queue told that it is done")
	yours := c.Box(30, 60, 170, 90, draw.Source, "Your programs", "write messages and wait for nothing")
	topic := c.Box(250, 60, 170, 90, draw.Source, "Topic in Kafka", "keeps what Argus has not taken yet")
	c.Across("", yours.Right(0), topic.X)
	c.Area(470, 20, 460, 340, "Argus")
	take := c.Box(490, 60, 190, 90, draw.Agent, "1. Take", "up to 500 messages, each becomes an entry")
	store := c.Box(720, 60, 190, 90, draw.Store, "2. Store", "documents, which search finds at once")
	done := c.Box(490, 210, 190, 90, draw.Agent, "3. Done", "the group moves on in the topic")
	read := c.Box(720, 210, 190, 90, draw.Agent, "Later: read", "a job reads the facts, if you want them")
	c.Across("", topic.Right(0), take.X)
	c.Across("", take.Right(0), store.X)
	c.Arrow("", pt{X: 760, Y: 150}, pt{X: 760, Y: 180}, pt{X: 585, Y: 180}, pt{X: 585, Y: done.Y})
	c.Down("", pt{X: 860, Y: 150}, read.Y)
	c.Arrow("", done.Left(0), pt{X: 335, Y: 255}, pt{X: 335, Y: 150})
	c.Text(490, 340, draw.Small, "Too many wait to be read? Then Argus takes no more for now.")
	return c
}

// streamPathPhone is streamPath for a phone.
func streamPathPhone(p *phone) {
	p.Narrow()
	p.Box(draw.Source, "Your programs", "write messages and wait for nothing")
	p.Down("")
	topic := p.Box(draw.Source, "Topic in Kafka", "keeps what Argus has not taken yet")
	p.Down("")
	p.Area("Argus", func() {
		p.Box(draw.Agent, "1. Take", "up to 500 messages, each becomes an entry")
		p.Down("")
		p.Box(draw.Store, "2. Store", "documents, which search finds at once")
		p.Down("")
		p.Box(draw.Agent, "3. Done", "the group moves on in the topic")
	})
	p.Back(topic)
	p.Down("")
	p.Box(draw.Agent, "Later: read", "a job reads the facts, if you want them")
	p.Say(draw.Small, "Too many wait to be read? Then Argus takes no more for now.")
}

// streamCrash shows two batches, the second of which is stored but not done when the process dies.
func streamCrash() *canvas {
	c := draw.New(960, 300, "After a crash the last batch comes again, and what was stored stays as it is")
	c.Text(30, 50, draw.Strong, "In the topic")
	for i, m := range []string{"1", "2", "3", "4", "5", "6"} {
		c.Box(200+float64(i)*122, 24, 112, 44, draw.Source, "Message "+m)
	}
	c.Text(30, 130, draw.Strong, "Before the crash")
	c.Box(200, 100, 234, 60, draw.Store, "Stored and done")
	c.Box(444, 100, 234, 60, draw.Quiet, "Stored, not done yet")
	c.Text(700, 135, draw.Small, "the process dies here")
	c.Text(30, 220, draw.Strong, "After it")
	c.Box(444, 190, 234, 60, draw.Agent, "Come again", "found, nothing changes")
	c.Box(688, 190, 234, 60, draw.Agent, "Come for the first time", "stored")
	c.Text(200, 284, draw.Small, "An entry is known by its id, so it is never stored as two.")
	return c
}

// streamCrashPhone is streamCrash for a phone.
func streamCrashPhone(p *phone) {
	p.Area("In the topic", func() {
		p.Pair(draw.Source, []string{"Message 1"}, []string{"Message 2"})
		p.Pair(draw.Source, []string{"Message 3"}, []string{"Message 4"})
		p.Pair(draw.Source, []string{"Message 5"}, []string{"Message 6"})
	})
	p.Down("")
	p.Area("Before the crash", func() {
		p.Box(draw.Store, "Stored and done", "1 and 2")
		p.Box(draw.Quiet, "Stored, not done yet", "3 and 4")
		p.Say(draw.Small, "the process dies here")
	})
	p.Down("")
	p.Area("After it", func() {
		p.Box(draw.Agent, "Come again", "3 and 4", "found, nothing changes")
		p.Box(draw.Agent, "Come for the first time", "5 and 6", "stored")
	})
	p.Say(draw.Small, "An entry is known by its id, so it is never stored as two.")
}
