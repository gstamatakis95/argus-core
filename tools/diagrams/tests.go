// The diagrams of docs/answer-tests.md: one run of a dataset, and who sees what of it.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// answerTests follows a dataset through a run to its verdicts.
func answerTests() *canvas {
	c := draw.New(960, 390, "One run of a dataset")
	set := c.Box(30, 56, 220, 90, draw.People, "Dataset", "questions, with what a right answer looks like")
	ask := c.Box(340, 56, 260, 90, draw.Agent, "Ask each question", "in the chosen namespace, the way a user would")
	free := c.Box(690, 56, 240, 90, draw.Agent, "Free checks", "cited facts, rows of a query, “should not know”")
	c.Across("", set.Right(0), ask.X)
	c.Across("", ask.Right(0), free.X)
	model := c.Box(690, 200, 240, 80, draw.Agent, "A model grades", "only what is written in words")
	c.Down("", pt{X: 810, Y: 146}, model.Y)
	verdict := c.Box(340, 200, 260, 80, draw.Store, "Verdict", "right, partly right, wrong, not graded")
	c.Rule(pt{X: model.X, Y: 240}, pt{X: 612, Y: 240})
	c.Across("", pt{X: 612, Y: 240}, 600)
	c.Box(30, 200, 220, 80, draw.People, "You disagree?", "Your verdict counts instead.")
	c.Across("", pt{X: 250, Y: 240}, verdict.X)
	c.Box(340, 316, 590, 50, draw.Store, "Compare with an earlier run: what got worse?")
	c.Down("", pt{X: 470, Y: 280}, 316)
	return c
}

// answerTestsSight shows what of a tenant's dataset two people see.
func answerTestsSight() *canvas {
	c := draw.New(960, 380, "Dana may ask in sales and in legal, Sam only in sales")
	c.Text(30, 62, draw.Small, "Dana may ask in sales and in legal. Sam may only ask in sales.")
	c.Text(640, 62, draw.Strong, "Dana sees")
	c.Text(800, 62, draw.Strong, "Sam sees")
	rows := []struct {
		title, sub, sam string
	}{
		{"The dataset and its questions", "They belong to the tenant.", "yes"},
		{"A question marked as about legal", "What is expected may give something away.", "“1 hidden”"},
		{"A run on sales, with its answers", "The answers come from sales.", "yes"},
		{"A run on legal, with its answers", "The answers come from legal.", "nothing"},
	}
	for i, r := range rows {
		y := 80 + float64(i)*72
		c.Box(30, y, 570, 60, draw.Store, r.title, r.sub)
		c.Box(640, y, 130, 60, draw.People, "yes")
		style := draw.People
		if r.sam != "yes" {
			style = draw.Quiet
		}
		c.Box(800, y, 130, 60, style, r.sam)
	}
	return c
}
