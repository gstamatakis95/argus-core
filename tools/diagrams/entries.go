// The diagrams of docs/pages/entries.html: how a large body of dated entries comes in, holds and is asked.
package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// entriesLoad follows the entries from the system that has them to the facts.
func entriesLoad() *canvas {
	c := draw.New(960, 350, "How entries come in: your code fetches, argus load stores and reads")
	fetch := c.Box(30, 40, 200, 110, draw.Source, "Your fetch code",
		"calls your APIs and prints one entry a line, in any language")
	store := c.Box(280, 40, 200, 110, draw.Agent, "1. Store", "many at once, without a model")
	follow := c.Box(530, 40, 180, 110, draw.Agent, "2. Cancel", "windows and cancellations take effect")
	read := c.Box(760, 40, 170, 110, draw.Agent, "3. Read", "a model reads each entry, oldest first")
	c.Across("", fetch.Right(0), store.X)
	c.Across("", store.Right(0), follow.X)
	c.Across("", follow.Right(0), read.X)
	docs := c.Box(280, 220, 430, 76, draw.Store, "Entries", "text, people, tags, when each one holds")
	facts := c.Box(760, 220, 170, 76, draw.Store, "Facts", "each with its period and quote")
	c.Down("", pt{X: 380, Y: 150}, docs.Y)
	c.Down("", pt{X: 620, Y: 150}, docs.Y)
	c.Down("", pt{X: 845, Y: 150}, facts.Y)
	c.Text(30, 330, draw.Small, "Stop it at any time. The next load goes on where this one stopped.")
	return c
}

// entriesLoadPhone is entriesLoad for a phone.
func entriesLoadPhone(p *phone) {
	p.Box(draw.Source, "Your fetch code",
		"calls your APIs and prints one entry a line, in any language")
	p.Down("")
	p.Box(draw.Agent, "1. Store", "many at once, without a model")
	p.Down("")
	p.Box(draw.Agent, "2. Cancel", "windows and cancellations take effect")
	p.Down("")
	p.Box(draw.Store, "Entries", "text, people, tags, when each one holds")
	p.Down("")
	p.Box(draw.Agent, "3. Read", "a model reads each entry, oldest first")
	p.Down("")
	p.Box(draw.Store, "Facts", "each with its period and quote")
	p.Say(draw.Small, "Stop it at any time. The next load goes on where this one stopped.")
}

// entriesWindows draws the three ways in which an entry stops holding, on one time axis.
func entriesWindows() *canvas {
	c := draw.New(960, 400, "Three ways an entry stops holding: its own end, a later entry, or being taken back")
	const left, month = 230, 100.0
	for i, m := range months {
		x := left + float64(i)*month
		c.Text(x+6, 42, draw.Small, m)
		c.Rule(pt{X: x, Y: 30}, pt{X: x, Y: 246})
	}
	c.Text(30, 92, draw.Strong, "It has an end")
	c.Text(30, 113, draw.Small, "valid_to: 1 April")
	c.Box(left+month, 66, 2*month, 64, draw.Store, "Freeze", "February and March")
	c.Text(30, 192, draw.Strong, "A later one ends it")
	c.Text(30, 213, draw.Small, "cancels: [\"a\"]")
	c.Box(left, 166, 3*month-3, 64, draw.Store, "a: Maria owns it", "until 1 April")
	c.Box(left+3*month+3, 166, 4*month-3, 64, draw.Store, "b: Jonas owns it", "from 1 April")
	c.Text(30, 292, draw.Strong, "It was wrong")
	c.Text(30, 313, draw.Small, "{\"id\": \"c\", \"void\": true}")
	c.Box(left+2*month, 266, 5*month, 64, draw.Quiet, "c: Eva owns it", "taken back, so it never held")
	c.Text(30, 380, draw.Small,
		"The order in which entries arrive does not matter. A cancellation may come before the entry it cancels.")
	return c
}

// entriesWindowsPhone is entriesWindows for a phone.
func entriesWindowsPhone(p *phone) {
	p.Area("It has an end", func() {
		p.Say(draw.Small, "valid_to: 1 April")
		p.Box(draw.Store, "Freeze", "February and March")
	})
	p.Area("A later one ends it", func() {
		p.Say(draw.Small, "cancels: [\"a\"]")
		p.Box(draw.Store, "a: Maria owns it", "until 1 April")
		p.Box(draw.Store, "b: Jonas owns it", "from 1 April")
	})
	p.Area("It was wrong", func() {
		p.Say(draw.Small, "{\"id\": \"c\", \"void\": true}")
		p.Box(draw.Quiet, "c: Eva owns it", "taken back, so it never held")
	})
	p.Say(draw.Small,
		"The order in which entries arrive does not matter. A cancellation may come before the entry it cancels.")
}

// entriesAnswer shows what a model is given for an answer.
func entriesAnswer() *canvas {
	c := draw.New(960, 350, "What the model reads before it answers: facts and the best passages of the right day")
	c.Box(30, 120, 190, 90, draw.People, "A question", "and the day it is about")
	facts := c.Box(270, 40, 200, 90, draw.Store, "Facts", "that hold on that day")
	texts := c.Box(270, 200, 200, 90, draw.Store, "Passages", "of entries that hold on that day")
	rank := c.Box(520, 200, 180, 90, draw.Agent, "Reranker", "keeps the best 10")
	write := c.Box(750, 120, 180, 90, draw.Agent, "Model", "answers and cites, or searches once more")
	c.Arrow("", pt{X: 220, Y: 150}, pt{X: 245, Y: 150}, pt{X: 245, Y: 85}, facts.Left(0))
	c.Arrow("", pt{X: 220, Y: 180}, pt{X: 245, Y: 180}, pt{X: 245, Y: 245}, texts.Left(0))
	c.Across("", texts.Right(0), rank.X)
	c.Arrow("", facts.Right(0), pt{X: 725, Y: 85}, pt{X: 725, Y: 150}, pt{X: write.X, Y: 150})
	c.Arrow("", rank.Right(0), pt{X: 725, Y: 245}, pt{X: 725, Y: 180}, pt{X: write.X, Y: 180})
	c.Text(30, 330, draw.Small,
		"An entry that ended or was taken back is not among them, so it cannot mislead the model.")
	return c
}

// entriesAnswerPhone is entriesAnswer for a phone.
func entriesAnswerPhone(p *phone) {
	p.Box(draw.People, "A question", "and the day it is about")
	p.Down("")
	p.Box(draw.Store, "Facts", "that hold on that day")
	p.Box(draw.Store, "Passages", "of entries that hold on that day")
	p.Down("")
	p.Box(draw.Agent, "Reranker", "keeps the best 10")
	p.Down("")
	p.Box(draw.Agent, "Model", "answers and cites, or searches once more")
	p.Say(draw.Small,
		"An entry that ended or was taken back is not among them, so it cannot mislead the model.")
}
