// The calibrator (population.py's Calibrator): maps pipeline signals to the probability that a reviewer would
// accept a fact. Until reviewers decided enough facts it falls back to a fixed rule. The backend's stated
// confidence is one input, the verifier's verdict and cross-document support carry weight.

package extraction

import (
	"context"
	"math"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// Calibrator scores facts, W is nil until it has been fitted.
type Calibrator struct {
	W []float64
}

// fbool reads a truthy feature, def when missing.
func fbool(f map[string]any, k string, def bool) bool {
	v, ok := f[k]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return loose.Number(f, k, 0) != 0
}

// prior is the fixed rule used until a calibrator is fitted.
func prior(f map[string]any) float64 {
	p := loose.Number(f, "backend_conf", 0.8)
	if f["mapped_by"] == "signature" {
		p *= 0.7
	}
	if !fbool(f, "verified", true) {
		p *= 0.5
	} else if loose.Number(f, "verify_conf", 0) >= 0.85 {
		p = 1 - (1-p)*0.4
	}
	if fbool(f, "type_inferred", false) {
		p *= 0.9
	}
	return math.Min(0.99, 1-(1-p)*math.Pow(0.6, math.Max(1, loose.Number(f, "support", 1))-1))
}

// vector is the feature vector the fitted model reads.
func vector(f map[string]any) []float64 {
	p0 := math.Min(0.99, math.Max(0.01, prior(f)))
	return []float64{1, math.Log(p0 / (1 - p0)), basic.BitF(fbool(f, "verified", true)),
		math.Log(math.Max(1, loose.Number(f, "support", 1))), basic.BitF(f["mapped_by"] == "signature"),
		basic.BitF(fbool(f, "pronoun", false)), basic.BitF(fbool(f, "type_inferred", false)),
		basic.BitF(fbool(f, "table", false))}
}

// Score is the probability a reviewer accepts the fact.
func (c Calibrator) Score(f map[string]any) float64 {
	if c.W == nil {
		return prior(f)
	}
	return basic.Sigmoid(basic.Dot(vector(f), c.W))
}

// Labelled is one decided fact: its features and whether the reviewer accepted it.
type Labelled struct {
	Features map[string]any
	Accepted bool
}

// fitCalibrator fits a logistic model with an L2 penalty by gradient descent, fewer than 15 rows give the prior.
// Two pseudo-observations at the mean keep the fit finite when reviewers accepted (or rejected) everything.
func fitCalibrator(rows []Labelled) Calibrator {
	if len(rows) < 15 {
		return Calibrator{}
	}
	var xs [][]float64
	var ys []float64
	for _, r := range rows {
		xs = append(xs, vector(r.Features))
		ys = append(ys, basic.BitF(r.Accepted))
	}
	mean := make([]float64, len(xs[0]))
	for _, x := range xs {
		for j, v := range x {
			mean[j] += v
		}
	}
	for j := range mean {
		mean[j] /= float64(len(xs))
	}
	xs, ys = append(xs, mean, mean), append(ys, 1, 0)
	w := make([]float64, len(mean))
	w[1] = 1
	n := float64(len(ys))
	for range 800 {
		grad := make([]float64, len(w))
		for i, x := range xs {
			e := basic.Sigmoid(basic.Dot(x, w)) - ys[i]
			for j, v := range x {
				grad[j] += v * e
			}
		}
		for j := range w {
			g := grad[j] / n
			if j > 0 {
				g += w[j] / n
			}
			w[j] -= 0.5 * g
		}
	}
	return Calibrator{W: w}
}

// loadCalibrator reads the fitted weights from the knowledge store's key-value table.
func loadCalibrator(ctx context.Context, k *knowledge.Knowledge) (Calibrator, error) {
	v, err := k.Store().KVGet(ctx, "calibrator", nil)
	if err != nil {
		return Calibrator{}, err
	}
	xs, ok := v.([]any)
	if !ok || len(xs) == 0 {
		return Calibrator{}, nil
	}
	w := make([]float64, len(xs))
	for i, x := range xs {
		w[i] = loose.Number(map[string]any{"x": x}, "x", 0)
	}
	return Calibrator{W: w}, nil
}

// FitCalibratorFromReviews refits on every decided assertion review (accept is positive, reject or edit
// negative) and stores the weights when the fit took.
func FitCalibratorFromReviews(ctx context.Context, k *knowledge.Knowledge) (Calibrator, error) {
	var rows []Labelled
	for _, kind := range []string{"assertion", "audit", "conflict"} {
		items, err := k.Review().Items(ctx, kind)
		if err != nil {
			return Calibrator{}, err
		}
		for _, it := range items {
			if it.Status != "accepted" && it.Status != "rejected" && it.Status != "edited" {
				continue
			}
			a, err := k.Store().Get(ctx, knowledge.Assertions, it.TargetID)
			if err != nil {
				return Calibrator{}, err
			}
			if f := store.Map(a, "features"); len(f) > 0 {
				rows = append(rows, Labelled{Features: f, Accepted: it.Status == "accepted"})
			}
		}
	}
	c := fitCalibrator(rows)
	if c.W == nil {
		return c, nil
	}
	w := make([]any, len(c.W))
	for i, x := range c.W {
		w[i] = x
	}
	return c, k.Store().KVSet(ctx, "calibrator", w)
}
