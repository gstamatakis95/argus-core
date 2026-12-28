// Maximal marginal relevance: each next result trades its score against its likeness to what stands before it.

package rerank

import (
	"context"
	"math"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
)

// Diverse avoids repeats. Lambda 1 looks at the score only, 0 at being different only.
type Diverse struct {
	Lambda float64 `json:"lambda"`
}

// Check refuses a lambda that is no share.
func (d Diverse) Check() error { return shares(map[string]float64{"lambda": d.Lambda}) }

// Info names it and asks for vectors.
func (Diverse) Info() port.Info { return port.Info{Name: "diverse", Vectors: true} }

// Rerank picks one candidate after the other. The relevance of a pick is the share of candidates it comes before.
func (d Diverse) Rerank(_ context.Context, r port.Request) ([]port.Score, error) {
	n := len(r.Candidates)
	if n == 0 {
		return nil, nil
	}
	top := r.Candidates[0].Score
	if top == 0 {
		top = 1
	}
	like, taken := make([]float64, n), make([]bool, n)
	out := make([]port.Score, 0, n)
	for len(out) < n {
		best, value := -1, math.Inf(-1)
		for i, c := range r.Candidates {
			if v := d.Lambda*c.Score/top - (1-d.Lambda)*like[i]; !taken[i] && v > value {
				best, value = i, v
			}
		}
		pick := r.Candidates[best]
		taken[best] = true
		out = append(out, port.Score{ID: pick.ID, Relevance: float64(n-len(out)) / float64(n)})
		for i, c := range r.Candidates {
			like[i] = math.Max(like[i], index.Dot(c.Vector, pick.Vector))
		}
	}
	return out, nil
}
