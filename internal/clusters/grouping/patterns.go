// Patterns: texts that share most of their words. The steps are:
//
//  1. Numbers, ids and codes become blanks, and equal texts become one leaf.
//  2. Leaves that may be alike become neighbours (near.go).
//  3. Among neighbours, a word that changes while the words around it stay is a blank too, such as a user's name.
//  4. The distance of two leaves is the share of their pieces that only one of them has. Rare pieces count for more, so
//     the lines that every error report has do not make two errors alike.
//  5. Each neighbourhood gets its tree (tree.go).

package grouping

import (
	"fmt"
	"iter"
	"math"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// Patterner finds how alike texts are by their words.
type Patterner interface {
	Group(texts iter.Seq[string]) *Forest
}

// Patterns is the stage that finds texts with the same wording.
var Patterns = algo.NewStage[struct{}, Patterner]("patterns", "shared_words")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Patterns, "shared_words", "Blanks out what varies, then compares the runs of words that texts "+
		"share. Calls no model.", SharedWords{Run: 3, Varied: 5, Words: 2000, Compared: 1000},
		func(_ struct{}, c SharedWords) (Patterner, error) { return c, nil }, algo.Label{Title: "Shared words"})
}

// SharedWords compares texts by the runs of words they share.
type SharedWords struct {
	Run      int `json:"run"`      // the words in a run
	Varied   int `json:"varied"`   // a place with this many different words is a blank
	Words    int `json:"words"`    // the words of a text that are read
	Compared int `json:"compared"` // the different texts of one neighbourhood that are compared pair by pair
}

// Check refuses values that cannot work.
func (c SharedWords) Check() error {
	if c.Run < 1 || c.Varied < 2 || c.Words < 1 || c.Compared < 2 || c.Compared > 5000 {
		return fmt.Errorf("run and words must be at least 1, varied at least 2, and compared from 2 to 5000")
	}
	return nil
}

// Leaf is one wording: the texts that are equal once what varies is blank.
type Leaf struct {
	Texts []int   // which texts, in the order they came
	Words []int32 // the wording, with Blank for what varies

	pieces []uint64
	sig    signature
	tree   int // the tree it is in, and where
	at     int
}

// Forest holds the wordings of many texts and how far apart they are.
type Forest struct {
	Words  *Words
	Leaves []*Leaf
	Of     []int // the leaf of each text

	trees []*tree
	rare  map[uint64]float64 // what a piece counts, by how few texts have it
}

// tree is a neighbourhood.
type tree struct {
	leaves []int
	d      square
	joints []joint
}

// Group reads the texts.
func (c SharedWords) Group(texts iter.Seq[string]) *Forest {
	f := &Forest{Words: newWords()}
	b := newFold(nil)
	for s := range texts {
		f.Of = append(f.Of, b.add(f.Words.read(s, c.Words), len(f.Of)))
	}
	c.compare(b.leaves)
	var all []*Leaf
	var hoods [][]int
	for _, hood := range neighbourhoods(sigsOf(b.leaves)) {
		ls := make([]*Leaf, len(hood))
		for i, l := range hood {
			ls[i] = b.leaves[l]
		}
		if len(ls) >= c.Varied {
			ls = c.learn(ls)
		}
		own := make([]int, len(ls))
		for i, l := range ls {
			own[i], all = len(all), append(all, l)
		}
		hoods = append(hoods, own)
	}
	c.compare(all)
	f.weigh(all)
	f.plant(all, hoods, c.Compared)
	return f
}

// fold collects equal wordings into leaves.
type fold struct {
	at     map[string]int
	leaves []*Leaf
}

// newFold starts a collection.
func newFold(leaves []*Leaf) *fold {
	return &fold{at: map[string]int{}, leaves: leaves}
}

// add puts texts to their wording and tells which leaf that is.
func (b *fold) add(words []int32, texts ...int) int {
	key := make([]byte, 0, 4*len(words))
	for _, w := range words {
		key = append(key, byte(w), byte(w>>8), byte(w>>16), byte(w>>24)) //nolint:gosec // the bytes of a number
	}
	i, ok := b.at[string(key)]
	if !ok {
		i = len(b.leaves)
		b.at[string(key)], b.leaves = i, append(b.leaves, &Leaf{Words: words})
	}
	b.leaves[i].Texts = append(b.leaves[i].Texts, texts...)
	return i
}

// compare reads the pieces of leaves and signs them.
func (c SharedWords) compare(leaves []*Leaf) {
	each(len(leaves), func(i int) {
		leaves[i].pieces = piecesOf(leaves[i].Words, c.Run)
		leaves[i].sig = sign(leaves[i].pieces)
	})
}

// sigsOf are the signatures of leaves.
func sigsOf(leaves []*Leaf) []signature {
	out := make([]signature, len(leaves))
	for i, l := range leaves {
		out[i] = l.sig
	}
	return out
}

// learn blanks out the words of neighbours that change while the word before them and the two behind them stay, and
// folds what is equal then.
func (c SharedWords) learn(leaves []*Leaf) []*Leaf {
	seen := map[[3]int32]map[int32]bool{}
	for _, l := range leaves {
		for i, w := range l.Words {
			k := around(l.Words, i)
			if seen[k] == nil {
				seen[k] = map[int32]bool{}
			}
			if len(seen[k]) < c.Varied {
				seen[k][w] = true
			}
		}
	}
	b := newFold(nil)
	for _, l := range leaves {
		words := make([]int32, 0, len(l.Words))
		for i, w := range l.Words {
			if len(seen[around(l.Words, i)]) >= c.Varied {
				w = Blank
			}
			words = put(words, w)
		}
		b.add(words, l.Texts...)
	}
	return b.leaves
}

// around are the word before a place and the two behind it, -1 beyond the ends.
func around(words []int32, i int) [3]int32 {
	k := [3]int32{-1, -1, -1}
	if i > 0 {
		k[0] = words[i-1]
	}
	copy(k[1:], words[i+1:min(i+3, len(words))])
	return k
}

// weigh counts what each piece is worth.
func (f *Forest) weigh(leaves []*Leaf) {
	n := map[uint64]int{}
	for _, l := range leaves {
		for _, p := range l.pieces {
			n[p] += len(l.Texts)
		}
	}
	f.rare = make(map[uint64]float64, len(n))
	for p, k := range n {
		f.rare[p] = math.Log(1 + float64(len(f.Of))/float64(k))
	}
}

// plant makes the trees. Of a neighbourhood with more wordings than can be compared, the rare ones go to the most
// alike wording that is, or stand on their own.
func (f *Forest) plant(all []*Leaf, hoods [][]int, most int) {
	for _, hood := range hoods {
		slices.SortStableFunc(hood, func(a, b int) int { return len(all[b].Texts) - len(all[a].Texts) })
		kept := hood[:min(len(hood), most)]
		rest := hood[len(kept):]
		to := make([]int, len(rest))
		each(len(rest), func(i int) { to[i] = nearest(all, kept, all[rest[i]]) })
		t := &tree{}
		for _, l := range kept {
			t.leaves = append(t.leaves, f.leaf(all[l], len(f.trees), len(t.leaves)))
		}
		f.trees = append(f.trees, t)
		for i, l := range rest {
			if to[i] >= 0 {
				all[to[i]].Texts = append(all[to[i]].Texts, all[l].Texts...)
				continue
			}
			f.trees = append(f.trees, &tree{leaves: []int{f.leaf(all[l], len(f.trees), 0)}, d: newSquare(1)})
		}
		f.grow(t)
	}
	for i, l := range f.Leaves {
		slices.Sort(l.Texts)
		for _, t := range l.Texts {
			f.Of[t] = i
		}
	}
}

// alike is how much of their signatures a rare wording must share with another to go with it.
const alike = 0.5

// nearest finds the most alike of some leaves by their signatures, -1 when none is close.
func nearest(all []*Leaf, of []int, l *Leaf) int {
	best, at := alike, -1
	for _, i := range of {
		if v := agree(&all[i].sig, &l.sig); v > best {
			best, at = v, i
		}
	}
	return at
}

// leaf adds a leaf to the forest.
func (f *Forest) leaf(l *Leaf, tree, at int) int {
	l.tree, l.at = tree, at
	f.Leaves = append(f.Leaves, l)
	return len(f.Leaves) - 1
}

// grow measures the leaves of a tree and links them. The leaves already hold every text.
func (f *Forest) grow(t *tree) {
	n := len(t.leaves)
	t.d = newSquare(n)
	each(n, func(i int) {
		a := f.Leaves[t.leaves[i]]
		for j := range i {
			t.d.row(i)[j] = f.apart(a.pieces, f.Leaves[t.leaves[j]].pieces)
		}
	})
	weight := make([]float64, n)
	for i := range n {
		weight[i] = float64(len(f.Leaves[t.leaves[i]].Texts))
		for j := range i {
			t.d.row(j)[i] = t.d.row(i)[j]
		}
	}
	t.joints = link(t.d, weight)
}

// apart is the distance of two texts by their pieces: 0 for the same, 1 for nothing in common.
func (f *Forest) apart(a, b []uint64) float32 {
	both, all := 0.0, 0.0
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || i < len(a) && a[i] < b[j]:
			all += f.rare[a[i]]
			i++
		case i == len(a) || b[j] < a[i]:
			all += f.rare[b[j]]
			j++
		default:
			both += f.rare[a[i]]
			all += f.rare[a[i]]
			i++
			j++
		}
	}
	if all == 0 {
		return 0
	}
	return float32(1 - both/all)
}

// Between is the distance of two leaves. Leaves that are no neighbours have next to nothing in common.
func (f *Forest) Between(a, b int) float64 {
	x, y := f.Leaves[a], f.Leaves[b]
	if x.tree != y.tree {
		return 1
	}
	if a == b {
		return 0
	}
	return float64(f.trees[x.tree].d.row(x.at)[y.at])
}
