// Groups of texts that are alike. How the texts are compared and grouped is another package's work, which reaches this
// one through Grouper: by meaning with an embedding model, else by the words of the texts.

package shape

import (
	"context"
	"math"
	"slices"
)

// Vector is a vector of length one. At holds the places of the values, and is nil when there is one for every place.
type Vector struct {
	At  []int32
	Val []float32
}

// unit gives the vector length one.
func (v Vector) unit() {
	long := 0.0
	for _, x := range v.Val {
		long += float64(x) * float64(x)
	}
	if long == 0 {
		return
	}
	for i := range v.Val {
		v.Val[i] /= float32(math.Sqrt(long))
	}
}

// Grouper compares texts and puts them into groups.
type Grouper interface {
	// Meaning reads texts with an embedding model. It returns nil when there is none.
	Meaning(ctx context.Context, texts []string) ([][]float32, error)
	// Groups puts vectors into at most a number of groups and says which one each is in. It chooses the number of
	// groups itself, and returns one group when there is nothing to tell apart.
	Groups(ctx context.Context, vs []Vector, dims, most int) ([]int, error)
}

// Corpus is the texts that a tree is drafted from, or that a subject is split by.
type Corpus struct {
	Texts   []Text
	Bags    []Bag
	Common  Common
	vectors []Vector
	dims    int
	by      Grouper
}

// NewCorpus reads texts. common is what is known of the words already, nil to count them here.
func NewCorpus(ts []Text, common Common, by Grouper) *Corpus {
	c := &Corpus{Texts: ts, Bags: bags(ts), Common: common, by: by}
	if c.Common == nil {
		c.Common = CommonOf(c.Bags)
	}
	return c
}

// Vectors are the texts as vectors, with their length: their meaning when an embedding model reads here, and else their
// words. They are made when an algorithm first asks for them, so one that has no use for them costs no model call.
func (c *Corpus) Vectors(ctx context.Context) ([]Vector, int, error) {
	if c.vectors != nil || len(c.Texts) == 0 {
		return c.vectors, c.dims, nil
	}
	all := make([]string, len(c.Texts))
	for i, t := range c.Texts {
		all[i] = t.all()
	}
	vs, err := c.by.Meaning(ctx, all)
	if err != nil {
		return nil, 0, err
	}
	if len(vs) != len(all) {
		c.vectors, c.dims = vectorsOf(c.Bags, c.Common)
		return c.vectors, c.dims, nil
	}
	c.dims = len(vs[0])
	for _, v := range vs {
		x := Vector{Val: slices.Clone(v)}
		x.unit()
		c.vectors = append(c.vectors, x)
	}
	return c.vectors, c.dims, nil
}

// Groups puts some of the texts into at most a number of groups, the largest first.
func (c *Corpus) Groups(ctx context.Context, of []int, most int) ([][]int, error) {
	all, dims, err := c.Vectors(ctx)
	if err != nil {
		return nil, err
	}
	vs := make([]Vector, len(of))
	for i, t := range of {
		vs[i] = all[t]
	}
	in, err := c.by.Groups(ctx, vs, dims, most)
	if err != nil {
		return nil, err
	}
	out := make([][]int, most)
	for i, g := range in {
		if g >= 0 && g < most {
			out[g] = append(out[g], of[i])
		}
	}
	out = c.joined(slices.DeleteFunc(out, func(g []int) bool { return len(g) == 0 }))
	slices.SortStableFunc(out, func(a, b []int) int { return len(b) - len(a) })
	return out, nil
}

// twins is how alike the words of two groups may be. A grouper cuts what belongs together in pieces when there is
// nothing else to cut.
const twins = 0.75

// joined puts groups together that use the same words.
func (c *Corpus) joined(groups [][]int) [][]int {
	ps := make([]Profile, len(groups))
	for i, g := range groups {
		ps[i] = c.profile(g)
	}
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); j++ {
			if Alike(ps[i], ps[j]) < twins {
				continue
			}
			groups[i] = append(groups[i], groups[j]...)
			slices.Sort(groups[i])
			ps[i] = c.profile(groups[i])
			groups, ps = slices.Delete(groups, j, j+1), slices.Delete(ps, j, j+1)
			i = -1
			break
		}
	}
	return groups
}

// families puts groups together whose words are alike, on average at least as much as a number says, the closest first.
func (c *Corpus) families(groups [][]int, alike float64) [][][]int {
	out, ps := make([][][]int, len(groups)), make([][]Profile, len(groups))
	for i, g := range groups {
		out[i], ps[i] = [][]int{g}, []Profile{c.profile(g)}
	}
	for {
		best, x, y := alike, -1, -1
		for i := range ps {
			for j := i + 1; j < len(ps); j++ {
				if a := onAverage(ps[i], ps[j]); a >= best {
					best, x, y = a, i, j
				}
			}
		}
		if x < 0 {
			return out
		}
		out[x], ps[x] = append(out[x], out[y]...), append(ps[x], ps[y]...)
		out, ps = slices.Delete(out, y, y+1), slices.Delete(ps, y, y+1)
	}
}

// onAverage is how alike the profiles of two families are.
func onAverage(as, bs []Profile) float64 {
	sum := 0.0
	for _, a := range as {
		for _, b := range bs {
			sum += Alike(a, b)
		}
	}
	return sum / float64(len(as)*len(bs))
}

// profile is the profile of some of the texts.
func (c *Corpus) profile(of []int) Profile {
	bs := make([]Bag, len(of))
	for i, t := range of {
		bs[i] = c.Bags[t]
	}
	return ProfileOf(bs, c.Common)
}

// bound tells how well a group holds together: how well one half of it fits what the other half says, and the other way
// around.
func (c *Corpus) bound(of []int) float64 {
	var half [2][]int
	for i, t := range of {
		half[i%2] = append(half[i%2], t)
	}
	sum := 0.0
	for i, h := range half {
		p := c.profile(half[1-i])
		for _, t := range h {
			sum += p.Score(c.Bags[t])
		}
	}
	return sum / float64(max(1, len(of)))
}

// fits are the scores of texts on the profile of them all, the lowest first.
func (c *Corpus) fits(of []int) []float64 {
	p := c.profile(of)
	out := make([]float64, len(of))
	for i, t := range of {
		out[i] = p.Score(c.Bags[t])
	}
	slices.Sort(out)
	return out
}
