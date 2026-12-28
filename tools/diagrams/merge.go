// The drawing of merging two classes in docs/pages/review.html: both before, what a person sees first, the one that is
// left, and the way back.

package main

import "github.com/gstamatakis95/argus-knowledge-base/tools/draw"

// The words of the drawing, the same in both shapes.
const (
	mergeSees  = "What moves, what both have, and what does not fit."
	mergeAlso  = "also called “subscriber”"
	mergeApart = "Nobody is asked about the two again."
)

// merging follows two classes that mean the same into one, and back.
func merging() *canvas {
	c := draw.New(960, 376, "Two classes that mean the same become one")
	sub := c.Box(30, 40, 220, 84, draw.Store, "subscriber", "3 entities, seats")
	acc := c.Box(30, 154, 220, 84, draw.Store, "account", "14 entities, seat count")
	c.Box(340, 84, 240, 110, draw.People, "You see both side by side", mergeSees)
	c.Arrow("", sub.Right(0), pt{X: 295, Y: 82}, pt{X: 295, Y: 124}, pt{X: 340, Y: 124})
	c.Arrow("", acc.Right(0), pt{X: 295, Y: 196}, pt{X: 295, Y: 154}, pt{X: 340, Y: 154})
	one := c.Box(690, 40, 240, 84, draw.Store, "account", "17 entities, seat count", mergeAlso)
	c.Box(690, 154, 240, 84, draw.Plain, "Kept apart", mergeApart)
	c.Across("Merge", pt{X: 580, Y: 104}, one.X)
	c.Across("Different", pt{X: 580, Y: 176}, one.X)
	c.Box(30, 290, 900, 58, draw.Plain, "Undo puts it all back",
		"The class, its name and its entities. What you moved elsewhere since stays where you put it.")
	return c
}

// mergingPhone is merging for a phone.
func mergingPhone(p *phone) {
	p.Box(draw.Store, "subscriber", "3 entities, seats")
	p.Box(draw.Store, "account", "14 entities, seat count")
	p.Down("")
	p.Box(draw.People, "You see both side by side", mergeSees)
	p.Down("Merge")
	p.Box(draw.Store, "account", "17 entities, seat count", mergeAlso)
	p.Skip()
	p.Area("Different", func() { p.Box(draw.Plain, "Kept apart", mergeApart) })
	p.Skip()
	p.Box(draw.Plain, "Undo puts it all back",
		"The class, its name and its entities. What you moved elsewhere since stays where you put it.")
}
