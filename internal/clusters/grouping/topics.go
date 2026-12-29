// Topics: texts that mean about the same, found from one vector per text. The vectors come from an embedding model, or
// from the words of the texts when there is none (wordvectors.go).
//
// The number of topics is the caller's choice. Suggest tries several numbers and names the one whose topics stand
// apart the clearest.

package grouping

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// Vector is a vector of length one, in one of three forms. At and Val hold the values that are not zero, and where they
// are. Val alone holds one for every place. Small holds one for every place in a byte, as parts of Unit, which needs a
// quarter of the room and is what a corpus keeps.
type Vector struct {
	At    []int32
	Val   []float32
	Small []int8
	Unit  float32
}

// unit scales a vector to length one. A vector of zeros stays one.
func (v Vector) unit() Vector {
	scale(v.Val)
	return v
}

// scale gives values length one.
func scale(v []float32) {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	by := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= by
	}
}

// Dense is a vector with a value for every place, scaled to length one.
func Dense(v []float32) Vector { return Vector{Val: slices.Clone(v)}.unit() }

// Shrink writes values as a small vector of length one.
func Shrink(v []float32) Vector {
	v = Dense(v).Val
	most := float32(0)
	for _, x := range v {
		most = max(most, x, -x)
	}
	out := Vector{Small: make([]int8, len(v)), Unit: most / math.MaxInt8}
	if most == 0 {
		return out
	}
	for i, x := range v {
		out.Small[i] = int8(math.Round(float64(x / out.Unit)))
	}
	return out
}

// Empty tells whether a vector has no values, because its text has yet to be read.
func (v Vector) Empty() bool { return len(v.Val) == 0 && len(v.Small) == 0 }

// Full is a vector with a value for every place.
func (v Vector) Full() []float32 {
	out := make([]float32, len(v.Small))
	for i, x := range v.Small {
		out[i] = float32(x) * v.Unit
	}
	return out
}

// Dot multiplies a vector with one that has a value for every place.
func (v Vector) Dot(c []float32) float64 {
	sum := float32(0)
	if v.At != nil {
		for i, at := range v.At {
			sum += v.Val[i] * c[at]
		}
		return float64(sum)
	}
	if v.Small != nil {
		c = c[:len(v.Small)]
		for i, x := range v.Small {
			sum += float32(x) * c[i]
		}
		return float64(sum * v.Unit)
	}
	c = c[:len(v.Val)]
	for i, x := range v.Val {
		sum += x * c[i]
	}
	return float64(sum)
}

// addTo adds a vector to a sum, by times.
func (v Vector) addTo(sum []float32, by float32) {
	if v.At != nil {
		for i, at := range v.At {
			sum[at] += by * v.Val[i]
		}
		return
	}
	for i, x := range v.Small {
		sum[i] += by * v.Unit * float32(x)
	}
	for i, x := range v.Val {
		sum[i] += by * x
	}
}

// Points are the texts to put into topics.
type Points struct {
	Vectors []Vector
	Dims    int
	Texts   []int // how many texts each stands for
}

// pull is how strongly a point draws the centre of its topic.
func (p Points) pull(i int) float32 { return float32(pull(p.Texts[i])) }

// some are at most n of the points that have a vector. Which ones hangs on their vectors only, so that nearly the same
// are taken again after a few points came. None is small, because they are compared many times.
func (p Points) some(n int) Points {
	type ranked struct {
		at   int
		rank uint64
	}
	var have []ranked
	for i, v := range p.Vectors {
		if !v.Empty() {
			have = append(have, ranked{i, v.rank()})
		}
	}
	if len(have) > n {
		slices.SortFunc(have, func(a, b ranked) int {
			return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.at, b.at))
		})
		have = have[:n]
	}
	out := Points{Dims: p.Dims}
	for _, h := range have {
		v := p.Vectors[h.at]
		if v.Small != nil {
			v = Vector{Val: v.Full()}
		}
		out.Vectors, out.Texts = append(out.Vectors, v), append(out.Texts, p.Texts[h.at])
	}
	return out
}

// rank is a number made of the places of a vector, or of its first values. It looks random and is always the same.
func (v Vector) rank() uint64 {
	h := uint64(len(v.At))
	for _, at := range v.At {
		h = mix(h ^ uint64(uint32(at))) //nolint:gosec // places are not negative
	}
	for _, x := range v.Small[:min(len(v.Small), 64)] {
		h = mix(h ^ uint64(uint8(x))) //nolint:gosec // the bits of a value
	}
	return h
}

// Assign is the nearest centre of every point.
func (p Points) Assign(centres [][]float32) []int {
	of := make([]int, len(p.Vectors))
	each(len(of), func(i int) { of[i], _ = Closest(p.Vectors[i], centres) })
	return of
}

// Complete gives the points without a vector the topic whose texts are worded the most like them. words has the same
// points as vectors of words.
func (p Points) Complete(words Points, of []int, topics int) {
	var missing []int
	own := Points{Dims: words.Dims}
	var in []int
	for i, v := range p.Vectors {
		if v.Empty() {
			missing = append(missing, i)
			continue
		}
		own.Vectors, own.Texts = append(own.Vectors, words.Vectors[i]), append(own.Texts, words.Texts[i])
		in = append(in, of[i])
	}
	if len(missing) == 0 || len(in) == 0 {
		return
	}
	centres := sumsOf(own, in, topics)
	for _, i := range missing {
		of[i], _ = Closest(words.Vectors[i], centres)
	}
}

// Topicer finds the centres of topics.
type Topicer interface {
	// Centres looks for a number of topics from the start. It may find fewer.
	Centres(p Points, topics int) [][]float32
	// Move brings centres up to date after points came or went. It also tells how well they fit, from 0 to 1.
	Move(p Points, centres [][]float32) ([][]float32, float64)
}

// Topics is the stage that groups texts by meaning.
var Topics = algo.NewStage[struct{}, Topicer]("topics", "kmeans")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Topics, "kmeans", "Makes several small groups for each topic, merges the closest, and moves the "+
		"centres until every text is with the nearest one. Calls no model.",
		KMeans{Restarts: 2, Rounds: 25, Sample: 4000, Small: 4},
		func(_ struct{}, c KMeans) (Topicer, error) { return c, nil }, algo.Label{Title: "K-means"})
}

// KMeans is spherical k-means: the angle between vectors is their distance.
type KMeans struct {
	Restarts int `json:"restarts"` // tries with other first centres, of which the best counts
	Rounds   int `json:"rounds"`   // at most this many moves of the centres
	Sample   int `json:"sample"`   // the texts that move the centres when there are more
	Small    int `json:"small"`    // the small groups that are made for each topic and then merged, 1 for none
}

// Check refuses values that cannot work.
func (c KMeans) Check() error {
	if c.Restarts < 1 || c.Rounds < 1 || c.Sample < 10 || c.Small < 1 {
		return fmt.Errorf("restarts, rounds and small must be at least 1, and sample at least 10")
	}
	return nil
}

// Centres finds the centres. The same points always give the same ones.
func (c KMeans) Centres(p Points, topics int) [][]float32 {
	p = p.some(c.Sample)
	topics = min(topics, len(p.Vectors))
	if topics < 1 {
		return nil
	}
	tries, fit := make([][][]float32, c.Restarts), make([]float64, c.Restarts)
	each(c.Restarts, func(i int) {
		r := rand.New(rand.NewPCG(uint64(i), uint64(topics))) //nolint:gosec // it must repeat, not be secret
		tries[i], fit[i] = c.settle(p, c.first(p, topics, r), c.Rounds)
	})
	best := 0
	for i := range fit {
		if fit[i] > fit[best] {
			best = i
		}
	}
	return tries[best]
}

// first are the centres to begin with.
func (c KMeans) first(p Points, topics int, r *rand.Rand) [][]float32 {
	small := min(topics*c.Small, len(p.Vectors)/fewestInSmall)
	if small <= topics {
		return starts(p, topics, r)
	}
	centres, _ := c.settle(p, starts(p, small, r), smallRounds)
	return merged(p, centres, topics)
}

// Move goes on from known centres, so that a topic stays the same topic while its documents change.
func (c KMeans) Move(p Points, centres [][]float32) ([][]float32, float64) {
	return c.settle(p.some(c.Sample), centres, movedRounds)
}

// movedRounds is how often known centres are moved. They are close to where they belong.
const movedRounds = 3

// settle moves centres until every point is with the nearest one, and tells how well they fit: the mean likeness of a
// point to its centre.
func (c KMeans) settle(p Points, centres [][]float32, rounds int) ([][]float32, float64) {
	of, now, far := make([]int, len(p.Vectors)), make([]int, len(p.Vectors)), make([]float64, len(p.Vectors))
	fit := 0.0
	all := 0.0
	for i := range p.Vectors {
		all += float64(p.pull(i))
	}
	for range rounds {
		moved := false
		fit = 0
		each(len(now), func(i int) { now[i], far[i] = Closest(p.Vectors[i], centres) })
		for i, g := range now {
			moved = moved || g != of[i]
			of[i] = g
			fit += float64(p.pull(i)) * (1 - far[i]) / all
		}
		centres = next(p, of, centres)
		if !moved {
			break
		}
	}
	return centres, fit
}

// starts picks the first centres: each next one is likely far from those before (k-means++).
func starts(p Points, topics int, r *rand.Rand) [][]float32 {
	far := make([]float64, len(p.Vectors))
	for i := range far {
		far[i] = 1
	}
	var out [][]float32
	for len(out) < topics {
		sum := 0.0
		for i := range far {
			sum += far[i] * float64(p.pull(i))
		}
		if sum <= 0 {
			break
		}
		at, left := 0, r.Float64()*sum
		for i := range far {
			if far[i] > 0 {
				at = i
			}
			if left -= far[i] * float64(p.pull(i)); left < 0 {
				break
			}
		}
		c := make([]float32, p.Dims)
		p.Vectors[at].addTo(c, 1)
		out = append(out, c)
		for i, v := range p.Vectors {
			d := max(0, 1-v.Dot(c))
			far[i] = min(far[i], d*d)
		}
		far[at] = 0
	}
	return out
}

// next are the middles of the groups of points. A group without points keeps the centre that it had.
func next(p Points, of []int, had [][]float32) [][]float32 {
	out := sumsOf(p, of, len(had))
	empty := make([]bool, len(had))
	for g := range empty {
		empty[g] = true
	}
	for _, g := range of {
		empty[g] = false
	}
	for g := range out {
		if empty[g] {
			out[g] = had[g]
		}
	}
	return out
}

// centresOf are the middles of the groups of points, nil when a group is empty.
func centresOf(p Points, of []int, groups int) [][]float32 {
	n := make([]int, groups)
	for _, g := range of {
		n[g]++
	}
	if slices.Contains(n, 0) {
		return nil
	}
	return sumsOf(p, of, groups)
}

// sumsOf are the middles of the groups of points. That of an empty group is zero.
func sumsOf(p Points, of []int, groups int) [][]float32 {
	out := make([][]float32, groups)
	for g := range out {
		out[g] = make([]float32, p.Dims)
	}
	for i, v := range p.Vectors {
		v.addTo(out[of[i]], p.pull(i))
	}
	for g := range out {
		scale(out[g])
	}
	return out
}

// Middle is the centre of some points.
func Middle(p Points) []float32 {
	return centresOf(p, make([]int, len(p.Vectors)), 1)[0]
}

// Closest is the nearest centre to a vector, and how far it is.
func Closest(v Vector, centres [][]float32) (int, float64) {
	at, best := 0, math.Inf(1)
	for g, c := range centres {
		if d := 1 - v.Dot(c); d < best {
			at, best = g, d
		}
	}
	return at, max(0, best)
}

// Topic is a group of points.
type Topic struct {
	Points  []int
	Texts   int
	Centre  []float32
	Central int // the point closest to the centre
	Nearest int // the nearest other topic, -1 when there is none
	Measures
}

// measured is about how many points the separation of topics is taken from.
const measured = 5000

// Describe measures topics, given the topic of every point. Topics without points are left out, the largest comes
// first.
func Describe(p Points, of []int, topics int) []Topic {
	in := make([]Topic, topics)
	for i, g := range of {
		in[g].Points = append(in[g].Points, i)
		in[g].Texts += p.Texts[i]
	}
	in = slices.DeleteFunc(in, func(t Topic) bool { return len(t.Points) == 0 })
	slices.SortStableFunc(in, func(a, b Topic) int { return b.Texts - a.Texts })
	sorted := make([]int, len(of))
	for g, t := range in {
		for _, i := range t.Points {
			sorted[i] = g
		}
	}
	centres := centresOf(p, sorted, len(in))
	each(len(in), func(g int) { in[g].centre(p, centres, g) })
	step := max(1, len(p.Vectors)/measured)
	seen := make([]float64, len(in))
	for i, v := range separations(p, sorted, len(in), step) {
		g, n := sorted[i*step], float64(p.Texts[i*step])
		in[g].Separation += v * n
		seen[g] += n
	}
	for g := range in {
		in[g].Separation /= max(1, seen[g])
	}
	return in
}

// Ordered puts topics in the order of a number each has.
func Ordered(all []Topic, by func(Topic) int) []Topic {
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return by(all[a]) - by(all[b]) })
	at, out := make([]int, len(all)), make([]Topic, len(all))
	for i, o := range order {
		at[o], out[i] = i, all[o]
	}
	for i := range out {
		if out[i].Nearest >= 0 {
			out[i].Nearest = at[out[i].Nearest]
		}
	}
	return out
}

// centre fills in what the centres tell of topic g.
func (t *Topic) centre(p Points, centres [][]float32, g int) {
	t.Centre, t.Nearest, t.Gap = centres[g], -1, 1
	best := math.Inf(1)
	for _, i := range t.Points {
		d := max(0, 1-p.Vectors[i].Dot(t.Centre))
		t.Spread += d * float64(p.Texts[i]) / float64(t.Texts)
		if d < best {
			t.Central, best = i, d
		}
	}
	for h, c := range centres {
		if d := max(0, 1-(Vector{Val: c}).Dot(t.Centre)); h != g && (t.Nearest < 0 || d < t.Gap) {
			t.Nearest, t.Gap = h, d
		}
	}
}

// separations are the silhouettes of every step-th point. The mean distance of a point to a topic is its distance
// to the mean of the topic's vectors, so every pair counts although none is compared.
func separations(p Points, of []int, topics, step int) []float64 {
	sums, n := make([][]float32, topics), make([]float64, topics)
	for g := range sums {
		sums[g] = make([]float32, p.Dims)
	}
	for i, v := range p.Vectors {
		v.addTo(sums[of[i]], float32(p.Texts[i]))
		n[of[i]] += float64(p.Texts[i])
	}
	out := make([]float64, (len(p.Vectors)+step-1)/step)
	if topics < 2 {
		return out
	}
	each(len(out), func(k int) {
		i := k * step
		v, own, other := p.Vectors[i], 0.0, math.Inf(1)
		if n[of[i]] < 2 {
			return
		}
		for g, sum := range sums {
			if g == of[i] {
				own = max(0, (n[g]-v.Dot(sum)-(1-v.length()))/(n[g]-1))
			} else {
				other = min(other, max(0, 1-v.Dot(sum)/n[g]))
			}
		}
		out[k] = silhouette(own, other)
	})
	return out
}

// length is the squared length of a vector: one, or zero for a text without a word that counts.
func (v Vector) length() float64 {
	sum := 0.0
	for _, x := range v.Val {
		sum += float64(x) * float64(x)
	}
	for _, x := range v.Small {
		sum += float64(x) * float64(x) * float64(v.Unit) * float64(v.Unit)
	}
	return sum
}

// numbers are the numbers of topics that Suggest tries.
var numbers = []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 16, 18, 20, 24, 28, 32, 40}

// tried is how many points Suggest looks at.
const tried = 1200

// Suggest is the number of topics that stand apart the clearest, 1 when there is too little to tell. It tries no more
// than the root of twice the points, because the measure grows on while topics break up into groups too small to name.
func Suggest(p Points, by Topicer) int {
	best, at := math.Inf(-1), 1
	for _, t := range Try(p, by) {
		if t.Separation > best {
			best, at = t.Separation, t.Topics
		}
	}
	return at
}

// Trial is a number of topics and how clearly they stand apart.
type Trial struct {
	Topics     int
	Separation float64
}

// Try measures several numbers of topics on a sample of the points.
func Try(p Points, by Topicer) []Trial {
	most := math.Sqrt(2 * float64(len(p.Vectors)))
	p = p.some(tried)
	var out []Trial
	for _, k := range numbers {
		if float64(k) > most {
			break
		}
		centres := by.Centres(p, k)
		out = append(out, Trial{k, mean(separations(p, p.Assign(centres), len(centres), 1), p.Texts)})
	}
	return out
}

// mean is the mean over all texts.
func mean(v []float64, texts []int) float64 {
	sum, n := 0.0, 0.0
	for i, x := range v {
		sum += x * float64(texts[i])
		n += float64(texts[i])
	}
	return sum / n
}
