// Patterns: texts that share most of their words. Texts come one at a time, and each finds its place without the others
// being read again:
//
//  1. Numbers, ids and codes become blanks. What is left is the wording, and equal wordings are one.
//  2. A new wording joins the family whose first wording is the most alike, or starts a family (near.go).
//  3. In a family, a word that changes while the words around it stay is a blank too, such as a user's name. Wordings
//     that are equal then are one leaf.
//  4. The distance of two leaves is the share of their pieces that only one of them has. Rare pieces count for more, so
//     the lines that every error report has do not make two errors alike (tally.go).
//  5. Each family has a tree of its leaves (tree.go), and the families are linked by one above (links.go).
//
// Comparing with the first wording only is what keeps families apart. If any two alike wordings went together, a chain
// of small steps would join errors that have nothing in common but the server they ran on.

package grouping

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
)

// Patterner finds how alike texts are by their words.
type Patterner interface {
	// Wording is a text as it is compared: its words with a mark for what varies. Equal wordings are kept once.
	Wording(text string) string
	// Open starts a collection of wordings.
	Open() Collection
}

// Collection takes in wordings one at a time.
type Collection interface {
	// Add takes in a wording and numbers it, from 0 on.
	Add(wording string) int
	// Weigh says how many texts have a wording now. One that no text has any more is forgotten.
	Weigh(wording, texts int)
	// Forest is how far the wordings are apart. It works out only what changed since the last call.
	Forest() *Forest
}

// Patterns is the stage that finds texts with the same wording.
var Patterns = algo.NewStage[struct{}, Patterner]("patterns", "shared_words")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Patterns, "shared_words", "Blanks out what varies, then compares the runs of words that texts "+
		"share. Calls no model.", SharedWords{Run: 3, Varied: 5, Words: 500, Compared: 400, Alike: 0.5},
		func(_ struct{}, c SharedWords) (Patterner, error) { return c, nil }, algo.Label{Title: "Shared words"})
}

// SharedWords compares texts by the runs of words they share.
type SharedWords struct {
	Run      int     `json:"run"`      // the words in a run
	Varied   int     `json:"varied"`   // a place with this many different words is a blank
	Words    int     `json:"words"`    // the words of a text that are read
	Compared int     `json:"compared"` // the wordings of one family that are compared pair by pair
	Alike    float64 `json:"alike"`    // the word pairs that a wording shares with the first of its family
}

// Check refuses values that cannot work.
func (c SharedWords) Check() error {
	if c.Run < 1 || c.Varied < 2 || c.Words < 1 || c.Compared < 2 || c.Compared > 5000 {
		return fmt.Errorf("run and words must be at least 1, varied at least 2, and compared from 2 to 5000")
	}
	if !(c.Alike > 0 && c.Alike <= 1) {
		return fmt.Errorf("alike must be above 0 and at most 1")
	}
	return nil
}

// Wording is a text with a mark for what varies.
func (c SharedWords) Wording(text string) string {
	var b strings.Builder
	last := false
	for _, t := range form.Tokens(text, c.Words) {
		if t.Varies && last {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		last = t.Varies
		if last {
			b.WriteString(blankMark)
		} else {
			b.WriteString(t.Key)
		}
	}
	return b.String()
}

// Open starts a collection.
func (c SharedWords) Open() Collection {
	return &shared{c: c, words: newWords(), near: newLookup(), tally: newTally()}
}

// Leaf is one wording: the texts that are equal once what varies is blank.
type Leaf struct {
	Texts int     // how many
	Words []int32 // with Blank for what varies

	family, at int // where it is
}

// member is a wording as it came.
type member struct {
	words  []int32
	texts  int
	family int32
	leaf   int32 // in its family, -1 for none
}

// shared is a collection of wordings.
type shared struct {
	c        SharedWords
	words    *Words
	members  []member
	families []*family
	near     *lookup
	tally    *tally
	texts    int
	stale    []int // families that changed since the last forest
	weighed  int   // the texts at the last time that every family was measured
}

// Add puts a wording into a family.
func (b *shared) Add(wording string) int {
	var ws []int32
	for w := range strings.FieldsSeq(wording) {
		id := Blank
		if w != blankMark {
			id = b.words.add(w)
		}
		ws = put(ws, id)
	}
	n := len(b.members)
	pairs := piecesOf(ws, 2)
	sig := sign(pairs)
	like := b.near.like(&sig)
	at := b.home(pairs, like)
	if at < 0 {
		at = len(b.families)
		b.families = append(b.families, &family{by: relatives(like), first: n})
		b.near.add(sig)
	}
	b.members = append(b.members, member{words: slices.Clip(ws), family: int32(at), leaf: -1}) //nolint:gosec // few
	f := b.families[at]
	f.members = append(f.members, n)
	f.learn(b, n)
	b.touch(at)
	return n
}

// checked is how many families a wording is compared with word for word before it joins one.
const checked = 4

// home is the family that a wording belongs to, -1 for none. The signatures only estimate how alike two wordings are.
func (b *shared) home(pairs []uint64, like []likeness) int {
	best, at := b.c.Alike, -1
	for _, l := range like[:min(len(like), checked)] {
		share := l.share
		if first := b.members[b.families[l.family].first].words; first != nil {
			share = shareOf(pairs, piecesOf(first, 2))
		}
		if share >= best && (at < 0 || share > best) {
			best, at = share, l.family
		}
	}
	return at
}

// Weigh says how many texts have a wording.
func (b *shared) Weigh(wording, texts int) {
	m := &b.members[wording]
	if m.texts == texts {
		return
	}
	b.texts += texts - m.texts
	m.texts = texts
	if texts == 0 {
		f := b.families[m.family]
		f.members = slices.DeleteFunc(f.members, func(i int) bool { return i == wording })
		m.words, m.leaf, f.seen = nil, -1, nil
	}
	b.touch(int(m.family))
}

// touch notes that a family changed.
func (b *shared) touch(family int) {
	if f := b.families[family]; !f.stale {
		f.stale = true
		b.stale = append(b.stale, family)
	}
}

// Forest brings the families that changed up to date and links all of them. What a piece counts depends on all texts,
// so when these have doubled, every family is measured again.
func (b *shared) Forest() *Forest {
	if b.texts > 2*b.weighed {
		b.weighed = b.texts
		for i := range b.families {
			b.touch(i)
		}
	}
	slices.Sort(b.stale)
	was := make([][]Leaf, len(b.stale))
	each(len(b.stale), func(i int) {
		f := b.families[b.stale[i]]
		was[i] = f.leaves
		f.fold(b)
	})
	for i, at := range b.stale {
		b.count(was[i], -1)
		b.count(b.families[at].leaves, 1)
	}
	each(len(b.stale), func(i int) { b.families[b.stale[i]].grow(b) })
	b.relate()
	for _, at := range b.stale {
		b.families[at].stale = false
	}
	b.stale = b.stale[:0]
	return b.plant()
}

// count adds the pieces of leaves to the tally, or takes them out.
func (b *shared) count(leaves []Leaf, times int) {
	for i := range leaves {
		b.tally.add(piecesOf(leaves[i].Words, b.c.Run), times*leaves[i].Texts)
	}
}

// relate measures the distance of families to those that they have something in common with.
func (b *shared) relate() {
	each(len(b.families), func(i int) {
		f := b.families[i]
		for k := range f.by {
			g := b.families[f.by[k].to]
			if (f.stale || g.stale) && len(f.leaves) > 0 && len(g.leaves) > 0 {
				f.by[k].at = b.apart(f.leaves[0].Words, g.leaves[0].Words)
			}
		}
	})
}

// apart is the distance of two wordings.
func (b *shared) apart(x, y []int32) float32 {
	return b.tally.apart(b.tally.weighted(piecesOf(x, b.c.Run)), b.tally.weighted(piecesOf(y, b.c.Run)))
}

// family is wordings that are alike enough to be compared pair by pair.
type family struct {
	first   int // the wording it started with
	members []int
	seen    map[[3]int32][]int32 // the words found between others, once there are enough wordings to learn from
	by      []relation           // the older families it has something in common with
	leaves  []Leaf               // the most frequent first
	d       square
	joints  []joint
	stale   bool
}

// learn notes which words of a wording stand between which others.
func (f *family) learn(b *shared, n int) {
	if len(f.members) < b.c.Varied {
		return
	}
	in := []int{n}
	if f.seen == nil {
		f.seen, in = map[[3]int32][]int32{}, f.members
	}
	for _, m := range in {
		ws := b.members[m].words
		for i, w := range ws {
			k := around(ws, i)
			if had := f.seen[k]; len(had) < b.c.Varied && !slices.Contains(had, w) {
				f.seen[k] = append(had, w)
			}
		}
	}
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

// fold makes the leaves: what varies is blank, and equal wordings are one. Of more leaves than can be compared, the
// rare ones go to the most alike of the others. After a wording left, what varies is learned again from the others.
func (f *family) fold(b *shared) {
	if f.seen == nil && len(f.members) > 0 {
		f.learn(b, f.members[0])
	}
	if len(f.members) == 1 {
		m := &b.members[f.members[0]]
		m.leaf, f.leaves = 0, []Leaf{{Texts: m.texts, Words: m.words}}
		return
	}
	var leaves []Leaf
	at := map[string]int32{}
	for _, m := range f.members {
		x := &b.members[m]
		ws := f.blanked(x.words, b.c.Varied)
		k := keyOf(ws)
		i, ok := at[k]
		if !ok {
			i = int32(len(leaves)) //nolint:gosec // few
			at[k], leaves = i, append(leaves, Leaf{Words: ws})
		}
		leaves[i].Texts += x.texts
		x.leaf = i
	}
	order := make([]int, len(leaves))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(leaves[j].Texts, leaves[i].Texts) })
	kept := order[:min(len(order), b.c.Compared)]
	to := f.adopt(b, leaves, kept, order[len(kept):])
	f.leaves = make([]Leaf, len(kept))
	for i, o := range kept {
		f.leaves[i], to[o] = Leaf{Words: leaves[o].Words}, int32(i) //nolint:gosec // few
	}
	for _, m := range f.members {
		x := &b.members[m]
		x.leaf = to[x.leaf]
		f.leaves[x.leaf].Texts += x.texts
	}
}

// blanked is a wording with a blank in each place where the family has many different words.
func (f *family) blanked(words []int32, varied int) []int32 {
	if f.seen == nil {
		return words
	}
	out := make([]int32, 0, len(words))
	for i, w := range words {
		if len(f.seen[around(words, i)]) >= varied {
			w = Blank
		}
		out = put(out, w)
	}
	return slices.Clip(out)
}

// adopt finds the most alike of the kept leaves for each of the rest. It returns a place for every leaf.
func (f *family) adopt(b *shared, leaves []Leaf, kept, rest []int) []int32 {
	to := make([]int32, len(leaves))
	if len(rest) == 0 {
		return to
	}
	sigs := make([]signature, len(kept))
	for i, l := range kept {
		sigs[i] = sign(piecesOf(leaves[l].Words, b.c.Run))
	}
	each(len(rest), func(i int) {
		sig, best := sign(piecesOf(leaves[rest[i]].Words, b.c.Run)), -1.0
		for k := range sigs {
			if v := agree(&sigs[k], &sig); v > best {
				best, to[rest[i]] = v, int32(k) //nolint:gosec // few
			}
		}
	})
	return to
}

// keyOf is a wording as the key of a map.
func keyOf(words []int32) string {
	key := make([]byte, 0, 4*len(words))
	for _, w := range words {
		key = append(key, byte(w), byte(w>>8), byte(w>>16), byte(w>>24)) //nolint:gosec // the bytes of a number
	}
	return string(key)
}

// grow measures the leaves and links them.
func (f *family) grow(b *shared) {
	n := len(f.leaves)
	if n < 2 {
		f.d, f.joints = square{}, nil
		return
	}
	f.d = newSquare(n)
	ps, weight := make([][]piece, n), make([]float64, n)
	for i, l := range f.leaves {
		ps[i], weight[i] = b.tally.weighted(piecesOf(l.Words, b.c.Run)), float64(l.Texts)
	}
	each(n, func(i int) {
		for j := range i {
			f.d.row(i)[j] = b.tally.apart(ps[i], ps[j])
		}
	})
	for i := range n {
		for j := range i {
			f.d.row(j)[i] = f.d.row(i)[j]
		}
	}
	f.joints = link(f.d, weight)
}

// height is the distance at which all leaves of a family are one group.
func (f *family) height() float32 {
	if len(f.joints) == 0 {
		return 0
	}
	return f.joints[len(f.joints)-1].at
}

// between is the distance of two leaves of a family.
func (f *family) between(i, j int) float32 {
	if i == j {
		return 0
	}
	return f.d.row(i)[j]
}

// Forest holds the wordings of many texts and how far apart they are.
type Forest struct {
	Words  *Words
	Leaves []*Leaf
	Of     []int // the leaf of each wording, -1 for one that no text has
	Texts  int

	b      *shared
	blocks []block
	joints []joint
}

// block is the leaves of a family that are in one part, which follow each other. A forest that was not split has one
// part.
type block struct {
	part, family, first, n int
}

// plant numbers the leaves of all families and links the families.
func (b *shared) plant() *Forest {
	f := &Forest{Words: b.words, Texts: b.texts, b: b, Of: make([]int, len(b.members))}
	first := make([]int, len(b.families))
	for i, x := range b.families {
		first[i] = len(f.Leaves)
		if len(x.leaves) > 0 {
			f.blocks = append(f.blocks, block{0, i, first[i], len(x.leaves)})
		}
		for k := range x.leaves {
			l := &x.leaves[k]
			l.family, l.at = i, k
			f.Leaves = append(f.Leaves, l)
		}
	}
	for i, m := range b.members {
		f.Of[i] = -1
		if m.leaf >= 0 {
			f.Of[i] = first[m.family] + int(m.leaf)
		}
	}
	f.joints = linkFamilies(b.families)
	return f
}

// Between is the distance of two leaves.
func (f *Forest) Between(a, b int) float64 {
	x, y := f.Leaves[a], f.Leaves[b]
	if x.family == y.family {
		return float64(f.b.families[x.family].between(x.at, y.at))
	}
	return float64(f.b.apart(x.Words, y.Words))
}
