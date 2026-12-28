// The stage of review whose algorithm can be swapped: the order in which unchecked facts are put before a person. An
// algorithm sees the facts and the learner that people's verdicts have trained, and returns the facts scored, best
// first. It is chosen by name (package algo).

package review

import (
	"context"
	"errors"
	"math"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// Orderer puts unchecked facts in the order a person should see them. page is how many places are seen at once, so an
// algorithm can keep near copies of one question off the same page.
type Orderer interface {
	Order(model *Learner, rows []FactRow, page int) []Scored
}

// orderers are the algorithms of the review order.
var orderers = algo.NewStage[struct{}, Orderer]("review_order", "learned")

// init registers the algorithms of this package.
func init() {
	algo.Register(orderers, "learned", "Puts first the facts that are likely wrong, matter most and teach the most "+
		"about the rest, with a random spot check now and then.", DefaultWeights(),
		func(_ struct{}, w Weights) (Orderer, error) { return w, nil })
}

// Check refuses weights that cannot score a fact: the weights and spot_every are at least 0, impact_floor lies between
// 0 and 1, and learn_scale is above 0, since the score divides by it.
func (w Weights) Check() error {
	for _, v := range []float64{w.Fix, w.Learn, w.Risk, float64(w.SpotEvery)} {
		if !(v >= 0) || math.IsInf(v, 1) {
			return errors.New("fix, learn, risk and spot_every must be 0 or more")
		}
	}
	if !(w.ImpactFloor >= 0 && w.ImpactFloor <= 1) {
		return errors.New("impact_floor must be between 0 and 1")
	}
	if !(w.LearnScale > 0) || math.IsInf(w.LearnScale, 1) {
		return errors.New("learn_scale must be above 0")
	}
	return nil
}

// Order is the learned order (Acquisition) with these weights.
func (w Weights) Order(model *Learner, rows []FactRow, page int) []Scored {
	return acquisition(model, rows, w, page)
}

// ChosenOrder is the review order the settings choose.
func ChosenOrder(ctx context.Context) (Orderer, error) {
	return orderers.Build(struct{}{}, kset.Algorithm(ctx, orderers.Name()), nil)
}
