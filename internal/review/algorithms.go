// The stage of review whose algorithm can be swapped: the order in which unchecked facts are put before a person. An
// algorithm sees the facts and the learner that people's verdicts have trained, and returns the facts scored, best
// first. It is chosen by name (package algo).

package review

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/algo"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// Orderer puts unchecked facts in the order a person should see them. page is how many places are seen at once, so an
// algorithm can keep near copies of one question off the same page.
type Orderer interface {
	Order(model *Learner, rows []FactRow, page int) []Scored
}

// Orderers are the algorithms of the review order.
var Orderers = algo.NewStage[struct{}, Orderer]("review_order", "learned")

// init registers the algorithms of this package.
func init() {
	algo.Register(Orderers, "learned", "Puts first the facts that are likely wrong, matter most and teach the most "+
		"about the rest, with a random spot check now and then.", DefaultWeights(),
		func(_ struct{}, w Weights) (Orderer, error) { return w, nil })
}

// Order is the learned order (Acquisition) with these weights.
func (w Weights) Order(model *Learner, rows []FactRow, page int) []Scored {
	return Acquisition(model, rows, w, page)
}

// ChosenOrder is the review order the settings choose.
func ChosenOrder(ctx context.Context) (Orderer, error) {
	return Orderers.Build(struct{}{}, kset.Algorithm(ctx, Orderers.Name()), nil)
}
