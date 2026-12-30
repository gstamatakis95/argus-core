// Shape has the algorithms of taxonomies: drafting a tree of subjects from texts, naming the subjects, filing a
// text under them, finding what to change in the tree, and measuring how good it is. It knows no database and no
// network. The four steps are stages of internal/kit/algo, so another algorithm can take the place of any of them
//, and each has one that needs no model.
//
// This file compares texts by their words. A word counts for more the more often a text has it and the fewer texts do.

package taxonomies

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	bodyLong  = 40_000 // the characters of a text that are read, from its start
	everyday  = 0.4    // a word that more than this share of the texts have says nothing about them
	rarest    = 0.002  // the share that is assumed of a word that was not counted
	kept      = 0.01   // a word that fewer texts have is not kept in the counts
	mostWords = 300    // the words of a profile
	scale     = 5.0    // brings scores to a handy size
)

// Text is a document as the algorithms read it.
type Text struct {
	ID    string
	Title string
	Body  string
}

// all is the title and the beginning of the body.
func (t Text) all() string {
	b := t.Body
	if len(b) > bodyLong {
		b = strings.ToValidUTF8(b[:bodyLong], "")
	}
	return t.Title + "\n" + b
}

// empty are words that say nothing about a subject. Those of other languages are found by how many texts have them.
var empty = func() map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(`about above after again all also although always and another any anything are aren
		around because been before being below between both but can cannot could couldn did didn does doesn doing don
		done down during each either else ever every few for from further get gets getting give given gives going got
		had hadn has hasn have haven having her here hers him himself his how however into isn its itself just let like
		made make makes many may maybe might more most much must need needs never new next not nothing now off often
		once one only onto other others our out over own per please put quite rather really said same say says see seen
		several shall she should shouldn since some something still such take than that the their them then there these
		they thing things this those though through too two under until upon use used uses using very via want wants was
		wasn way ways well were weren what when where whether which while who whom whose why will with within without
		won would wouldn yes yet you your yours dear hello hi regards thank thanks sent wrote writes think know`) {
		out[w] = true
	}
	return out
}()

// telling tells whether a word can say what a text is about. Numbers, function words and Latin words of one or two
// letters do not.
func telling(w string) bool {
	if empty[w] || utf8.RuneCountInString(w) <= 2 && len(w) == utf8.RuneCountInString(w) {
		return false
	}
	return strings.IndexFunc(w, unicode.IsLetter) >= 0 && !unicode.IsDigit(rune(w[0]))
}

// Bag is the words of a text with how much each counts there, and the length of that as a vector.
type Bag struct {
	Of   map[string]float64
	Long float64
}

// BagOf reads the words of a text. A word that comes ten times counts for about three.
func BagOf(t Text) Bag {
	b := Bag{Of: map[string]float64{}}
	for _, w := range textutil.Words(t.all()) {
		if telling(w) {
			b.Of[w]++
		}
	}
	for w, n := range b.Of {
		v := 1 + math.Log(n)
		b.Of[w] = v
		b.Long += v * v
	}
	b.Long = math.Sqrt(b.Long)
	return b
}

// bags reads the words of many texts.
func bags(ts []Text) []Bag {
	out := make([]Bag, len(ts))
	for i, t := range ts {
		out[i] = BagOf(t)
	}
	return out
}

// Common says which share of the texts have each word. A word that is missing is rare.
type Common map[string]float64

// CommonOf counts the words of texts.
func CommonOf(bs []Bag) Common {
	n := map[string]int{}
	for _, b := range bs {
		for w := range b.Of {
			n[w]++
		}
	}
	out := Common{}
	for w, k := range n {
		if share := float64(k) / float64(len(bs)); share >= kept {
			out[w] = math.Round(share*1e4) / 1e4
		}
	}
	return out
}

// weight is how much a word tells, 0 for an everyday word. A few texts are too few to call a word everyday.
func (c Common) weight(w string) float64 {
	share := max(c[w], rarest)
	if share > everyday && len(c) > 0 {
		return 0
	}
	return math.Log(1 + 1/share)
}

// Profile is the words of a subject with how much each speaks for it.
type Profile map[string]float64

// ProfileOf is the profile of the texts about a subject.
func ProfileOf(bs []Bag, c Common) Profile {
	sum := Profile{}
	for _, b := range bs {
		long := 0.0
		for w, v := range b.Of {
			x := v * c.weight(w)
			long += x * x
		}
		if long == 0 {
			continue
		}
		long = math.Sqrt(long)
		for w, v := range b.Of {
			if x := v * c.weight(w); x > 0 {
				sum[w] += x / long
			}
		}
	}
	return sum.most(mostWords).unit(c)
}

// ProfileOfName is the profile of a subject that no text is known for yet: the words it is described with.
func ProfileOfName(label string, others []string, definition string, c Common) Profile {
	out := Profile{}
	add := func(text string, by float64) {
		for _, w := range textutil.Words(text) {
			for _, f := range formsOf(w) {
				out[f] = max(out[f], by*c.weight(f))
			}
		}
	}
	add(definition, 0.3)
	for _, o := range others {
		add(o, 0.8)
	}
	add(label, 1)
	return out.unit(c)
}

// formsOf is a word of a name as one and as many, because a subject is called "Refunds" and a text asks for a refund.
// It is empty for a word that says nothing.
func formsOf(w string) []string {
	if !telling(w) {
		return nil
	}
	if one := textutil.Singular(w); one != w {
		return []string{w, one}
	}
	return []string{w, w + "s"}
}

// unit gives a profile length one and then counts in how much each word tells, so that a text can be scored by how
// often it has the words alone.
func (p Profile) unit(c Common) Profile {
	long := 0.0
	for _, v := range p {
		long += v * v
	}
	if long == 0 {
		return Profile{}
	}
	long = math.Sqrt(long)
	for w := range p {
		p[w] = math.Round(p[w]/long*c.weight(w)*1e4) / 1e4
	}
	return p
}

// most keeps the words that count for the most.
func (p Profile) most(n int) Profile {
	if len(p) <= n {
		return p
	}
	out := make(Profile, n)
	for _, w := range p.Top(n) {
		out[w] = p[w]
	}
	return out
}

// Top are the words that count for the most, the first one the most.
func (p Profile) Top(n int) []string {
	ws := slices.SortedFunc(maps.Keys(p), func(a, b string) int {
		return cmp.Or(cmp.Compare(p[b], p[a]), cmp.Compare(a, b))
	})
	return ws[:min(n, len(ws))]
}

// Score is how much a text is about what a profile is of, from 0 to about 1.
func (p Profile) Score(b Bag) float64 {
	if b.Long == 0 {
		return 0
	}
	sum := 0.0
	for w, v := range b.Of {
		sum += v * p[w]
	}
	return sum / b.Long / scale
}

// shapeTogether is the mean of profiles.
func shapeTogether(ps []Profile) Profile {
	if len(ps) == 1 {
		return ps[0]
	}
	out := Profile{}
	for _, p := range ps {
		for w, v := range p {
			out[w] += v / float64(len(ps))
		}
	}
	return out
}

// Alike is how alike two profiles are, from 0 to 1.
func Alike(a, b Profile) float64 {
	dot, x, y := 0.0, 0.0, 0.0
	for w, v := range a {
		dot += v * b[w]
		x += v * v
	}
	for _, v := range b {
		y += v * v
	}
	if x == 0 || y == 0 {
		return 0
	}
	return dot / math.Sqrt(x*y)
}

// vectorsOf makes a vector of each text from its words, for a grouper, and tells how many places the vectors have. A
// word of one text only says nothing about others.
func vectorsOf(bs []Bag, c Common) ([]Vector, int) {
	in := map[string]int{}
	for _, b := range bs {
		for w := range b.Of {
			in[w]++
		}
	}
	place := map[string]int32{}
	for _, w := range slices.Sorted(maps.Keys(in)) {
		if in[w] > 1 && c.weight(w) > 0 {
			place[w] = int32(len(place)) //nolint:gosec // texts have far fewer words
		}
	}
	out := make([]Vector, len(bs))
	for i, b := range bs {
		for _, w := range slices.Sorted(maps.Keys(b.Of)) {
			if at, ok := place[w]; ok {
				out[i].At = append(out[i].At, at)
				out[i].Val = append(out[i].Val, float32(b.Of[w]*c.weight(w)))
			}
		}
		out[i].unit()
	}
	return out, len(place)
}

// Drafting a tree without a language model: groups of texts that are alike, and groups inside each group.

// Groups drafts a tree by grouping again and again.
type Groups struct {
	Widest int     `json:"widest"` // the most subjects under one
	Split  int     `json:"split"`  // a subject with fewer documents is not divided
	Least  int     `json:"least"`  // the documents a subject needs
	Kin    float64 `json:"kin"`    // how alike the words of groups are that go under a broader subject together
}

// standardGroups are the parameters when none are set.
var standardGroups = Groups{Widest: 12, Split: 60, Least: 8, Kin: 0.15}

// Check refuses values that cannot work.
func (g Groups) Check() error {
	return errors.Join(atLeast("widest", g.Widest, 2), atLeast("split", g.Split, 4), atLeast("least", g.Least, 2),
		share("kin", g.Kin))
}

// Build drafts the tree.
func (g Groups) Build(ctx context.Context, c *Corpus, p Plan) ([]*Branch, error) {
	all := make([]int, len(c.Texts))
	for i := range all {
		all[i] = i
	}
	return g.divide(ctx, c, all, 1, p.Depth)
}

// Tidy brings a draft into shape, whoever made it: the texts of a subject are also those of the subjects above it, and
// what is deeper than the plan allows goes. A text that is not there is a mistake of the algorithm.
func Tidy(top []*Branch, texts, depth int) ([]*Branch, error) {
	top = slices.DeleteFunc(top, func(n *Branch) bool { return n == nil })
	for _, n := range top {
		under, err := Tidy(n.Under, texts, depth-1)
		if err != nil {
			return nil, err
		}
		n.Under = under
		for _, u := range under {
			n.Texts = append(n.Texts, u.Texts...)
		}
		slices.Sort(n.Texts)
		n.Texts = slices.Compact(n.Texts)
		if len(n.Texts) > 0 && (n.Texts[0] < 0 || n.Texts[len(n.Texts)-1] >= texts) {
			return nil, fmt.Errorf("a draft names a text that is not one of the %d", texts)
		}
		if depth <= 1 {
			n.Under = nil
		}
	}
	return top, nil
}

// fewTops is how many broad subjects there are at least before groups go under them.
const fewTops = 3

// divide makes the subjects under one with some texts. The first level is made of as few texts as can be grouped.
func (g Groups) divide(ctx context.Context, c *Corpus, of []int, level, depth int) ([]*Branch, error) {
	most := min(g.Widest, len(of)/max(g.Least, 1))
	if level > depth || most < 2 || level > 1 && len(of) < g.Split {
		return nil, nil
	}
	got, err := c.Groups(ctx, of, most)
	if err != nil || len(got) < 2 {
		return nil, err
	}
	if level == 1 && depth > 1 {
		if kin := c.families(got, g.Kin); len(kin) >= fewTops && len(kin) < len(got) {
			return g.nodes(kin, func(family [][]int) ([]*Branch, error) {
				if len(family) == 1 {
					return g.divide(ctx, c, family[0], 2, depth)
				}
				return g.under(ctx, c, family, 2, depth)
			})
		}
	}
	return g.under(ctx, c, got, level, depth)
}

// under makes a subject of each group, with narrower ones under it.
func (g Groups) under(ctx context.Context, c *Corpus, got [][]int, level, depth int) ([]*Branch, error) {
	each := make([][][]int, len(got))
	for i, texts := range got {
		each[i] = [][]int{texts}
	}
	return g.nodes(each, func(one [][]int) ([]*Branch, error) { return g.divide(ctx, c, one[0], level+1, depth) })
}

// nodes makes a subject of each family of groups. below makes what is under it.
func (g Groups) nodes(families [][][]int, below func([][]int) ([]*Branch, error)) ([]*Branch, error) {
	var out []*Branch
	for _, f := range families {
		texts := slices.Concat(f...)
		if len(texts) < g.Least {
			continue
		}
		slices.Sort(texts)
		under, err := below(f)
		if err != nil {
			return nil, err
		}
		out = append(out, &Branch{Texts: texts, Under: under})
	}
	if len(out) < 2 {
		return nil, nil
	}
	slices.SortStableFunc(out, func(a, b *Branch) int { return len(b.Texts) - len(a.Texts) })
	return out, nil
}

// Finding what to change in a tree by counting. A subject that holds too many documents is divided, one that holds none
// is dropped, two neighbours with the same documents become one, and documents that fit nowhere get subjects of their
// own. An idea is only offered when the documents bear it out: a new subject must hold together.

// The kinds of idea.
const (
	Grow   = "grow"   // a new subject at the top
	Divide = "divide" // narrower subjects under one
	Merge  = "merge"  // two subjects become one
	Drop   = "drop"   // a subject goes
	Other  = "other"  // anything else, as Moves
)

// Idea is a change to a tree that something speaks for. Key names what it is about, so that one that was turned down is
// not brought up again.
type Idea struct {
	Kind    string
	Key     string
	Title   string
	Reason  string
	New     []*Fresh // for Grow and Divide
	Parent  string   // of the new subjects
	Subject string   // to drop, or to merge away
	Into    string   // to merge into
	Moves   []Move   // any other steps, made after the ones above
	ByModel bool
}

// Fresh is a subject to add, with the documents it learns from.
type Fresh struct {
	Label      string
	Definition string
	Others     []string
	Docs       []string
}

// Findings is a tree with its documents. Read reads the texts of documents.
type Findings struct {
	Tree    *Tree
	Docs    map[string][]string // filed right under each subject
	Unfiled []string
	All     int
	Read    func(ctx context.Context, ids []string) ([]Text, error)
	Names   Namer
	Seen    map[string]int // how many documents a subject had when dividing it was last looked at
	Within  string         // look only at this subject and those under it, everywhere when empty
}

// Counts finds what to change by counting.
type Counts struct {
	Unfiled float64 `json:"unfiled"` // the share of the documents that must fit nowhere before new ones are looked for
	Least   int     `json:"least"`   // the documents a new subject needs
	Crowded int     `json:"crowded"` // a subject with this many documents is looked at for narrower ones
	Same    float64 `json:"same"`    // the share of the documents that two subjects have in common to become one
	Alike   float64 `json:"alike"`   // or how alike their words are
	Read    int     `json:"read"`    // the most documents that are read for one idea
	tools   Tools
}

// standardCounts are the parameters when none are set.
var standardCounts = Counts{Unfiled: 0.05, Least: 10, Crowded: 80, Same: 0.6, Alike: 0.85, Read: 1000}

// Check refuses values that cannot work.
func (k Counts) Check() error {
	return errors.Join(share("unfiled", k.Unfiled), share("same", k.Same), share("alike", k.Alike),
		atLeast("least", k.Least, 2), atLeast("crowded", k.Crowded, 4), atLeast("read", k.Read, 10))
}

// Look finds ideas.
func (k Counts) Look(ctx context.Context, f *Findings) ([]Idea, error) {
	inside := setOf(f.Tree.Below(f.Within))
	out := append(k.merges(f, inside), k.drops(f, inside)...)
	if f.Within == "" {
		grow, err := k.grow(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, grow...)
	}
	for _, s := range f.Tree.Subjects {
		n := len(f.Docs[s.ID])
		enough := k.enough(f, s.ID)
		if !inside[s.ID] || n < enough || f.Tree.Level(s.ID) >= f.Tree.Plan.Depth || 2*n < 3*f.Seen[s.ID] {
			continue
		}
		f.Seen[s.ID] = n
		fresh, err := k.fresh(ctx, f, s.ID, f.Docs[s.ID])
		if err != nil {
			return nil, err
		}
		if len(f.Tree.Under(s.ID)) > 0 && len(fresh) > 0 || len(fresh) > 1 {
			out = append(out, Idea{Kind: Divide, Key: "divide " + s.ID + " " + keyOf(fresh), Parent: s.ID, New: fresh,
				Title:  "Add " + listed(fresh) + " under " + s.Label,
				Reason: fmt.Sprintf("%d documents are right under %s, and they fall into groups.", n, s.Label)})
		}
	}
	return out, nil
}

// enough is how many documents a subject needs to be divided. One that somebody asks for needs fewer.
func (k Counts) enough(f *Findings, id string) int {
	if f.Within == id {
		return 2 * k.Least
	}
	return k.Crowded
}

// grow looks for new subjects in what fits nowhere.
func (k Counts) grow(ctx context.Context, f *Findings) ([]Idea, error) {
	n := len(f.Unfiled)
	if n < k.Least || float64(n) < k.Unfiled*float64(f.All) || 2*n < 3*f.Seen[""] {
		return nil, nil
	}
	f.Seen[""] = n
	fresh, err := k.fresh(ctx, f, "", f.Unfiled)
	if err != nil {
		return nil, err
	}
	var out []Idea
	for _, x := range fresh {
		out = append(out, Idea{Kind: Grow, Key: "grow " + strings.ToLower(x.Label), New: []*Fresh{x},
			Title:  "Add " + x.Label,
			Reason: fmt.Sprintf("%d of the %d documents that fit no subject are alike.", len(x.Docs), n)})
	}
	return out, nil
}

// fresh finds subjects in some documents: groups of them that hold together.
func (k Counts) fresh(ctx context.Context, f *Findings, parent string, docs []string) ([]*Fresh, error) {
	ts, err := f.Read(ctx, basic.Spread(docs, k.Read))
	if err != nil || len(ts) < k.Least {
		return nil, err
	}
	c := NewCorpus(ts, f.Tree.Common, k.tools.Group)
	all := make([]int, len(ts))
	for i := range all {
		all[i] = i
	}
	groups := [][]int{all}
	if most := min(12, len(ts)/k.Least); most > 1 {
		if groups, err = c.Groups(ctx, all, most); err != nil {
			return nil, err
		}
	}
	var nodes []*Branch
	for _, g := range groups {
		if len(g) >= k.Least && c.bound(g) >= 1.5*f.Tree.Floor {
			nodes = append(nodes, &Branch{Texts: g})
		}
	}
	return shapeNamed(ctx, f, c, parent, nodes)
}

// shapeNamed names new subjects among those that are under the parent already.
func shapeNamed(ctx context.Context, f *Findings, c *Corpus, parent string, nodes []*Branch) ([]*Fresh, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	beside := slices.Clone(nodes)
	for _, s := range f.Tree.Under(parent) {
		beside = append(beside, &Branch{Label: s.Label})
	}
	var top []*Branch
	if s, ok := f.Tree.Get(parent); ok {
		top = []*Branch{{Label: strings.Join(f.Tree.Path(s.ID), " "), Under: beside}}
	} else {
		top = beside
	}
	if err := f.Names.Name(ctx, c, f.Tree.Plan, top); err != nil {
		return nil, err
	}
	out := make([]*Fresh, len(nodes))
	for i, n := range nodes {
		out[i] = &Fresh{Label: n.Label, Definition: n.Definition, Others: n.Others}
		for _, t := range n.Texts {
			out[i].Docs = append(out[i].Docs, c.Texts[t].ID)
		}
	}
	return out, nil
}

// merges finds neighbours that hold the same documents or have the same words.
func (k Counts) merges(f *Findings, inside map[string]bool) []Idea {
	var out []Idea
	gone := map[string]bool{}
	for _, up := range append([]Subject{{}}, f.Tree.Subjects...) {
		kids := f.Tree.Under(up.ID)
		for i, a := range kids {
			for _, b := range kids[i+1:] {
				if gone[a.ID] || gone[b.ID] || !inside[a.ID] || !inside[b.ID] {
					continue
				}
				if x, ok := k.merge(f, a, b); ok {
					gone[x.Subject] = true
					out = append(out, x)
				}
			}
		}
	}
	return out
}

// merge is the idea to make one of two subjects, false when they are not the same.
func (k Counts) merge(f *Findings, a, b Subject) (Idea, bool) {
	x, y := f.below(a.ID), f.below(b.ID)
	if len(x) < k.Least || len(y) < k.Least {
		return Idea{}, false
	}
	same, alike := overlap(x, y), Alike(a.Words, b.Words)
	if same < k.Same && alike < k.Alike {
		return Idea{}, false
	}
	from, into := b, a
	if len(y) > len(x) || b.ByPerson && !a.ByPerson {
		from, into = a, b
	}
	why := fmt.Sprintf("Their documents use almost the same words (%.0f%% alike).", 100*alike)
	if same >= k.Same {
		why = fmt.Sprintf("%.0f%% of the documents of the smaller one are in both.", 100*same)
	}
	return Idea{Kind: Merge, Key: "merge " + min(a.ID, b.ID) + " " + max(a.ID, b.ID), Subject: from.ID, Into: into.ID,
		Reason: why, Title: "Merge " + from.Label + " into " + into.Label}, true
}

// drops finds subjects without documents. A person's subject may wait for its first one.
func (k Counts) drops(f *Findings, inside map[string]bool) []Idea {
	if f.All < 5*k.Least {
		return nil
	}
	var out []Idea
	for _, s := range f.Tree.Subjects {
		if inside[s.ID] && !s.ByPerson && len(f.Tree.Under(s.ID)) == 0 && len(f.Docs[s.ID]) == 0 {
			out = append(out, Idea{Kind: Drop, Key: "drop " + s.ID, Subject: s.ID, Title: "Remove " + s.Label,
				Reason: "No document is about it any more."})
		}
	}
	return out
}

// below are the documents of a subject and of those under it, each once.
func (f *Findings) below(id string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range f.Tree.Below(id) {
		for _, d := range f.Docs[x] {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

// listed names subjects in a sentence.
func listed(fs []*Fresh) string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.Label
	}
	if len(names) > 1 {
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	return strings.Join(names, "")
}

// keyOf names new subjects whatever their order.
func keyOf(fs []*Fresh) string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = strings.ToLower(f.Label)
	}
	slices.Sort(names)
	return strings.Join(names, "|")
}

// Measures of a whole tree. Checks of one subject at a time do not show that a tree is poor: names that repeat the one
// above, subjects with one narrower subject, and documents that are everywhere at once.

// Measures say how good a tree is. All but Levels are shares from 0 to 1.
type Measures struct {
	Filed   float64 `json:"filed"`
	InMany  float64 `json:"in_many"`
	Repeats float64 `json:"repeats"`
	Single  float64 `json:"single"`
	Largest float64 `json:"largest"`
	Levels  int     `json:"levels"`
}

// Measure measures a tree. docs are the documents filed right under each subject, one counts more
// documents under each that are filed nowhere else, and all is how many documents there are.
func Measure(t *Tree, docs map[string][]string, one map[string]int, all int) Measures {
	tops := map[string]int{}
	alone, largest, names, single, parents, levels := 0, 0, 0, 0, 0, 0
	for _, top := range t.Under("") {
		in, sole := map[string]bool{}, 0
		for _, id := range t.Below(top.ID) {
			sole += one[id]
			for _, d := range docs[id] {
				in[d] = true
			}
		}
		for d := range in {
			tops[d]++
		}
		alone += sole
		largest = max(largest, len(in)+sole)
	}
	many := 0
	for _, n := range tops {
		if n > 1 {
			many++
		}
	}
	for _, s := range t.Subjects {
		if again(t, s) {
			names++
		}
		if n := len(t.under[s.ID]); n > 0 {
			parents++
			if n == 1 {
				single++
			}
		}
		levels = max(levels, t.Level(s.ID))
	}
	filed := len(tops) + alone
	return Measures{Filed: part(filed, all), InMany: part(many, filed), Repeats: part(names, len(t.Subjects)),
		Single: part(single, parents), Largest: part(largest, filed), Levels: levels}
}

// part is a share, 0 of nothing.
func part(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return min(1, float64(n)/float64(of))
}

// again tells whether the name of a subject has no word that the names above it do not have.
func again(t *Tree, s Subject) bool {
	above := map[string]bool{}
	for up, ok := t.Get(s.Parent); ok; up, ok = t.Get(up.Parent) {
		for _, w := range textutil.Tokens(up.Label) {
			above[textutil.Singular(w)] = true
		}
	}
	return len(above) > 0 && !slices.ContainsFunc(textutil.Tokens(s.Label), func(w string) bool {
		return !above[textutil.Singular(w)]
	})
}

// overlap is the share of the smaller of two sets of documents that is in the other one too.
func overlap(a, b []string) float64 {
	in := map[string]bool{}
	for _, d := range a {
		in[d] = true
	}
	n := 0
	for d := range setOf(b) {
		if in[d] {
			n++
		}
	}
	return part(n, min(len(a), len(b)))
}

// setOf is a list as a set.
func setOf(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// The algorithms that ask a language model. Each starts from what the one without a model found, sends the model a
// small part at a time, since models lose sight of long lists, and checks what comes back. What the model leaves out
// or gets wrong falls back to what the words say, and so does everything when no model may be asked or it does not
// answer.

// shapeLabelLong is the longest name of a subject, in characters.
const shapeLabelLong = 80

// text, list and object are JSON schemas.
var (
	text = map[string]any{"type": "string"}
	yes  = map[string]any{"type": "boolean"}
	num  = map[string]any{"type": "integer"}
)

// list is the schema of a list.
func list(of map[string]any) map[string]any { return map[string]any{"type": "array", "items": of} }

// object is the schema of an object that has all of its fields.
func object(fields map[string]any) map[string]any {
	names := make([]any, 0, len(fields))
	for f := range fields {
		names = append(names, f)
	}
	slices.SortFunc(names, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return map[string]any{"type": "object", "additionalProperties": false, "required": names, "properties": fields}
}

// bundle is a group of texts as a model sees it.
type bundle struct {
	N         int      `json:"n"`
	Documents int      `json:"documents"`
	Words     []string `json:"words"`
	Examples  []string `json:"examples"`
}

// bundleOf describes some texts by their words and by the beginnings of a few.
func (c *Corpus) bundleOf(n int, of []int, examples int) bundle {
	b := bundle{N: n, Documents: len(of), Words: c.profile(of).Top(12)}
	for i := range min(examples, len(of)) {
		t := c.Texts[of[i*len(of)/min(examples, len(of))]]
		b.Examples = append(b.Examples, short(t.Title+": "+t.Body, 240))
	}
	return b
}

// short puts a text on one line and cuts it.
func short(s string, most int) string {
	r := []rune(strings.Join(strings.Fields(s[:min(len(s), 8*most)]), " "))
	return strings.ToValidUTF8(string(r[:min(len(r), most)]), "")
}

// clean is a name as a tree takes it, empty when it is none.
func clean(label string) string {
	return strings.Trim(short(label, shapeLabelLong), " .,;:\"'")
}

// Arrange has a model make a tree of the groups.
type Arrange struct {
	Groups
	Examples int `json:"examples"` // the documents of a group that the model sees the beginning of
	ask      Asker
}

// Check refuses values that cannot work.
func (a Arrange) Check() error {
	return errors.Join(a.Groups.Check(), atLeast("examples", a.Examples, 1))
}

// atOnce is how many groups a model arranges in one call. The next call gets the subjects there are so far.
const atOnce = 40

// drafted is a subject in the answer of the model.
type drafted struct {
	Label      string   `json:"label"`
	Parent     string   `json:"parent"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
	Groups     []int    `json:"groups"`
}

// Build drafts the tree. A group that the model leaves out has nothing in common that a person would look for, so it is
// no subject. Its documents are filed like new ones, and those that fit nowhere wait for a subject of their own.
func (a Arrange) Build(ctx context.Context, c *Corpus, p Plan) ([]*Branch, error) {
	plain, err := a.Groups.Build(ctx, c, p)
	if err != nil || a.ask == nil || len(plain) == 0 {
		return plain, err
	}
	d := &draft{at: map[string]*Branch{}, level: map[string]int{}, depth: p.Depth}
	fine := finest(plain)
	for from := 0; from < len(fine); from += atOnce {
		part := fine[from:min(len(fine), from+atOnce)]
		bs := make([]bundle, len(part))
		for i, n := range part {
			bs[i] = c.bundleOf(from+i, n.Texts, a.Examples)
		}
		var got struct {
			Subjects []drafted `json:"subjects"`
		}
		err := a.ask.Ask(ctx, "taxonomies/arrange", map[string]any{"taxonomy": p, "subjects_so_far": d.outline(),
			"groups": bs}, object(map[string]any{"subjects": list(object(map[string]any{"label": text, "parent": text,
			"definition": text, "other_names": list(text), "groups": list(num)}))}), &got)
		if err != nil {
			return plain, err
		}
		d.take(got.Subjects, fine, from, from+len(part))
	}
	for _, n := range d.top {
		n.gather()
	}
	if top := prune(d.top); len(top) > 0 {
		return top, nil
	}
	return plain, nil
}

// finest are the subjects of a draft that have none under them.
func finest(ns []*Branch) []*Branch {
	var out []*Branch
	for _, n := range ns {
		if len(n.Under) == 0 {
			out = append(out, n)
			continue
		}
		out = append(out, finest(n.Under)...)
	}
	return out
}

// draft is a tree in the making.
type draft struct {
	top   []*Branch
	at    map[string]*Branch // by the folded label
	level map[string]int
	order []string
	used  map[int]bool
	depth int
}

// outline are the subjects there are, as the model gets them.
func (d *draft) outline() []map[string]string {
	out := []map[string]string{}
	for _, k := range d.order {
		out = append(out, map[string]string{"label": d.at[k].Label, "definition": d.at[k].Definition})
	}
	return out
}

// take adds the subjects of an answer. A parent that is not there or too deep puts the subject at the top, and a group
// counts once.
func (d *draft) take(got []drafted, fine []*Branch, from, to int) {
	if d.used == nil {
		d.used = map[int]bool{}
	}
	for _, s := range parentsFirst(got) {
		label := clean(s.Label)
		key := textutil.Fold(label)
		if label == "" {
			continue
		}
		n := d.at[key]
		if n == nil {
			n = &Branch{Label: label, Definition: strings.TrimSpace(s.Definition), Others: s.Others}
			up := textutil.Fold(clean(s.Parent))
			if parent := d.at[up]; parent != nil && d.level[up] < d.depth {
				parent.Under = append(parent.Under, n)
				d.level[key] = d.level[up] + 1
			} else {
				d.top = append(d.top, n)
				d.level[key] = 1
			}
			d.at[key] = n
			d.order = append(d.order, key)
		}
		for _, g := range s.Groups {
			if g >= from && g < to && !d.used[g] {
				d.used[g] = true
				n.Texts = append(n.Texts, fine[g].Texts...)
			}
		}
	}
}

// parentsFirst orders subjects so that a parent comes before those under it. Those in a circle come last.
func parentsFirst(got []drafted) []drafted {
	named := map[string]bool{}
	for _, s := range got {
		named[textutil.Fold(clean(s.Label))] = true
	}
	var out []drafted
	left := slices.Clone(got)
	for len(left) > 0 {
		n := len(left)
		left = slices.DeleteFunc(left, func(s drafted) bool {
			if named[textutil.Fold(clean(s.Parent))] {
				return false
			}
			out = append(out, s)
			return true
		})
		for _, s := range out {
			delete(named, textutil.Fold(clean(s.Label)))
		}
		if len(left) == n {
			return append(out, left...)
		}
	}
	return out
}

// gather adds the texts of the subjects under one to it.
func (n *Branch) gather() {
	for _, u := range n.Under {
		u.gather()
		n.Texts = append(n.Texts, u.Texts...)
	}
	slices.Sort(n.Texts)
	n.Texts = slices.Compact(n.Texts)
}

// prune takes out the subjects without a text.
func prune(ns []*Branch) []*Branch {
	out := slices.DeleteFunc(ns, func(n *Branch) bool { return len(n.Texts) == 0 })
	for _, n := range out {
		n.Under = prune(n.Under)
	}
	return out
}

// ModelNames has a model write the names.
type ModelNames struct {
	Examples int `json:"examples"` // the documents of a subject that the model sees the beginning of
	Batch    int `json:"batch"`    // the subjects of one call
	ask      Asker
}

// Check refuses values that cannot work.
func (m ModelNames) Check() error {
	return errors.Join(atLeast("examples", m.Examples, 1), atLeast("batch", m.Batch, 1))
}

// Name names every subject that has no name. The words name what the model does not.
func (m ModelNames) Name(ctx context.Context, c *Corpus, p Plan, top []*Branch) error {
	var failed error
	if m.ask != nil {
		failed = m.level(ctx, c, p, top, nil)
	}
	return errors.Join(standardNames.Name(ctx, c, p, top), failed)
}

// level has the subjects under one named. above are the names above them.
func (m ModelNames) level(ctx context.Context, c *Corpus, p Plan, nodes []*Branch, above []string) error {
	var open []*Branch
	var beside []string
	for _, n := range nodes {
		if n.Label == "" {
			open = append(open, n)
		} else {
			beside = append(beside, n.Label)
		}
	}
	for some := range slices.Chunk(open, m.Batch) {
		if err := m.batch(ctx, c, p, some, above, beside); err != nil {
			return err
		}
		for _, n := range some {
			if n.Label != "" {
				beside = append(beside, n.Label)
			}
		}
	}
	for _, n := range nodes {
		if err := m.level(ctx, c, p, n.Under, append(slices.Clone(above), n.Label)); err != nil {
			return err
		}
	}
	return nil
}

// batch has a few subjects named that are beside each other.
func (m ModelNames) batch(ctx context.Context, c *Corpus, p Plan, some []*Branch, above, beside []string) error {
	bs := make([]bundle, len(some))
	for i, n := range some {
		bs[i] = c.bundleOf(i, n.Texts, m.Examples)
	}
	var got struct {
		Names []struct {
			N          int      `json:"n"`
			Label      string   `json:"label"`
			Definition string   `json:"definition"`
			Others     []string `json:"other_names"`
		} `json:"names"`
	}
	err := m.ask.Ask(ctx, "taxonomies/name", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
		"beside": append([]string{}, beside...), "subjects": bs}, object(map[string]any{"names": list(object(
		map[string]any{"n": num, "label": text, "definition": text, "other_names": list(text)}))}), &got)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, b := range append(slices.Clone(beside), above...) {
		taken[textutil.Fold(b)] = true
	}
	for _, g := range got.Names {
		label := clean(g.Label)
		if g.N < 0 || g.N >= len(some) || some[g.N].Label != "" || label == "" || taken[textutil.Fold(label)] {
			continue
		}
		taken[textutil.Fold(label)] = true
		some[g.N].Label, some[g.N].Definition, some[g.N].Others = label, strings.TrimSpace(g.Definition), g.Others
	}
	return nil
}

// ModelFiling files by words, and has a model file what they could not place.
type ModelFiling struct {
	WordFiling
	Batch int `json:"batch"` // the documents of one call
	Chars int `json:"chars"` // of a document that the model reads
	ask   Asker
}

// Check refuses values that cannot work.
func (m ModelFiling) Check() error {
	return errors.Join(m.WordFiling.Check(), atLeast("batch", m.Batch, 1), atLeast("chars", m.Chars, 100))
}

// File files texts.
func (m ModelFiling) File(ctx context.Context, t *Tree, ts []Text) ([][]Place, error) {
	out, err := m.WordFiling.File(ctx, t, ts)
	if err != nil || m.ask == nil || len(t.Subjects) == 0 {
		return out, err
	}
	var open []int
	for i := range ts {
		if len(out[i]) == 0 && strings.TrimSpace(ts[i].Body) != "" {
			open = append(open, i)
		}
	}
	for some := range slices.Chunk(open, m.Batch) {
		if err := m.batch(ctx, t, ts, some, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// batch has a few texts filed.
func (m ModelFiling) batch(ctx context.Context, t *Tree, ts []Text, some []int, out [][]Place) error {
	docs := make([]map[string]any, len(some))
	for n, i := range some {
		docs[n] = map[string]any{"n": n, "title": ts[i].Title, "text": short(ts[i].Body, m.Chars)}
	}
	var got struct {
		Documents []struct {
			N        int    `json:"n"`
			Subjects []int  `json:"subjects"`
			Quote    string `json:"quote"`
		} `json:"documents"`
	}
	shown := t.near(ts, some)
	err := m.ask.Ask(ctx, "taxonomies/file", map[string]any{"taxonomy": t.Plan, "subjects": t.shown(shown),
		"documents": docs}, object(map[string]any{"documents": list(object(map[string]any{"n": num,
		"subjects": list(num), "quote": text}))}), &got)
	if err != nil {
		return err
	}
	for _, d := range got.Documents {
		if d.N < 0 || d.N >= len(some) || len(out[some[d.N]]) > 0 {
			continue
		}
		i := some[d.N]
		for _, s := range slices.Compact(slices.Sorted(slices.Values(d.Subjects))) {
			if !slices.Contains(shown, s) || len(out[i]) == m.Most {
				continue
			}
			p := Place{Subject: t.Subjects[s].ID, Score: 1, ByModel: true}
			if at := strings.Index(ts[i].Body, d.Quote); at >= 0 && strings.TrimSpace(d.Quote) != "" {
				p.cut(ts[i].Body, at, at+len(d.Quote))
			} else {
				p.quote(t, ts[i].Body)
			}
			out[i] = append(out[i], p)
		}
	}
	return nil
}

// near are the places of the subjects that a model chooses from for some texts: those at the top, and the ones whose
// words are the closest.
func (t *Tree) near(ts []Text, some []int) []int {
	in := map[int]bool{}
	for _, i := range t.under[""] {
		in[i] = true
	}
	for _, i := range some {
		scores := t.Scores(BagOf(ts[i]))
		order := make([]int, len(scores))
		for k := range order {
			order[k] = k
		}
		slices.SortStableFunc(order, func(a, b int) int {
			switch {
			case scores[a] > scores[b]:
				return -1
			case scores[a] < scores[b]:
				return 1
			}
			return 0
		})
		for _, k := range order[:min(len(order), max(8, 80/len(some)))] {
			in[k] = true
		}
	}
	out := make([]int, 0, len(in))
	for i := range in {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// shown are subjects as a model reads them, with their place as the number.
func (t *Tree) shown(at []int) []map[string]any {
	out := make([]map[string]any, len(at))
	for i, k := range at {
		out[i] = map[string]any{"n": k, "subject": strings.Join(t.Path(t.Subjects[k].ID), " > "),
			"definition": t.Subjects[k].Definition}
	}
	return out
}

// Judged has a model judge what the counts found.
type Judged struct {
	Counts
}

// Look finds ideas and drops those that the model speaks against.
func (j Judged) Look(ctx context.Context, f *Findings) ([]Idea, error) {
	ideas, err := j.Counts.Look(ctx, f)
	if err != nil || j.tools.Ask == nil || len(ideas) == 0 {
		return ideas, err
	}
	const most = 20
	var out []Idea
	for some := range slices.Chunk(ideas, most) {
		kept, err := j.judge(ctx, f, some)
		if err != nil {
			return ideas, err
		}
		out = append(out, kept...)
	}
	return out, nil
}

// judge has a few ideas judged.
func (j Judged) judge(ctx context.Context, f *Findings, ideas []Idea) ([]Idea, error) {
	asked := make([]map[string]any, len(ideas))
	for i, x := range ideas {
		examples, err := f.examples(ctx, x)
		if err != nil {
			return nil, err
		}
		asked[i] = map[string]any{"n": i, "change": x.Title, "found": x.Reason, "where": f.where(x),
			"examples": examples}
	}
	var got struct {
		Verdicts []struct {
			N      int    `json:"n"`
			Good   bool   `json:"good"`
			Reason string `json:"reason"`
		} `json:"verdicts"`
	}
	err := j.tools.Ask.Ask(ctx, "taxonomies/judge", map[string]any{"taxonomy": f.Tree.Plan, "changes": asked},
		object(map[string]any{"verdicts": list(object(map[string]any{"n": num, "good": yes, "reason": text}))}), &got)
	if err != nil {
		return nil, err
	}
	bad := map[int]bool{}
	for _, v := range got.Verdicts {
		if v.N < 0 || v.N >= len(ideas) {
			continue
		}
		bad[v.N] = !v.Good
		if r := strings.TrimSpace(v.Reason); r != "" {
			ideas[v.N].Reason, ideas[v.N].ByModel = ideas[v.N].Reason+" "+r, true
		}
	}
	var out []Idea
	for i, x := range ideas {
		if !bad[i] {
			out = append(out, x)
		}
	}
	return out, nil
}

// where says where in the tree an idea is.
func (f *Findings) where(x Idea) []string {
	var out []string
	for _, id := range []string{x.Parent, x.Subject, x.Into} {
		if id != "" {
			out = append(out, strings.Join(f.Tree.Path(id), " > "))
		}
	}
	return out
}

// examples are the beginnings of a few documents that an idea is about.
func (f *Findings) examples(ctx context.Context, x Idea) ([]string, error) {
	var ids []string
	for _, n := range x.New {
		ids = append(ids, basic.Spread(n.Docs, 3)...)
	}
	for _, id := range []string{x.Subject, x.Into} {
		ids = append(ids, basic.Spread(f.below(id), 3)...)
	}
	if len(ids) == 0 {
		return []string{}, nil
	}
	ts, err := f.Read(ctx, ids[:min(len(ids), 12)])
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = short(t.Title+": "+t.Body, 200)
	}
	return out, nil
}

// Move is a step of a change to the tree. Which fields it takes depends on what it does.
type Move struct {
	Op         string   `json:"op"` // add, edit, move, merge or remove
	Subject    string   `json:"subject"`
	Label      string   `json:"label"`
	Parent     string   `json:"parent"`
	Into       string   `json:"into"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
}

// Proposal is some changes that belong together.
type Proposal struct {
	Title  string `json:"title"`
	Reason string `json:"reason"`
	Moves  []Move `json:"steps"`
}

// mostShown is how many subjects a model reads when it looks at a tree.
const mostShown = 150

// Consult has a model look at a tree, or at a subject with those under it. With a request it says how to do what the
// request asks for, and without one it says what is wrong. The ids in the answer are those of the tree.
func Consult(ctx context.Context, ask Asker, f *Findings, request string) ([]Proposal, error) {
	ids := f.Tree.Below(f.Within)
	if f.Within == "" {
		ids = ids[1:]
	}
	if len(ids) > mostShown {
		return nil,
			fmt.Errorf("%w: %d subjects are more than the %d that a model reads at once, choose one subject to "+
				"look under", ErrTooMany, len(ids), mostShown)
	}
	rows, at := make([]map[string]any, len(ids)), map[string]string{"": ""}
	for i, id := range ids {
		at["s"+strconv.Itoa(i+1)] = id
	}
	number := map[string]string{}
	for n, id := range at {
		number[id] = n
	}
	for i, id := range ids {
		s, _ := f.Tree.Get(id)
		rows[i] = map[string]any{"id": number[id], "parent": number[s.Parent], "label": s.Label,
			"definition": s.Definition, "documents": len(f.below(id)), "words": s.Words.Top(8)}
	}
	in := map[string]any{"taxonomy": f.Tree.Plan, "subjects": rows, "documents_that_fit_nowhere": len(f.Unfiled)}
	prompt := "taxonomies/check"
	if request != "" {
		in["request"], prompt = request, "taxonomies/change"
	}
	op := map[string]any{"type": "string", "enum": []any{"add", "edit", "move", "merge", "remove"}}
	var got struct {
		Changes []Proposal `json:"changes"`
	}
	err := ask.Ask(ctx, prompt, in, object(map[string]any{"changes": list(object(map[string]any{"title": text,
		"reason": text, "steps": list(object(map[string]any{"op": op, "subject": text, "label": text, "parent": text,
			"into": text, "definition": text, "other_names": list(text)}))}))}), &got)
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for _, p := range got.Changes {
		if translated(p.Moves, at) && len(p.Moves) > 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// ErrTooMany is returned for a tree that is too large for a model to read.
var ErrTooMany = errors.New("too large")

// translated puts the ids of the tree in the place of the numbers the model saw. It is false when one is not there.
func translated(ms []Move, at map[string]string) bool {
	for i := range ms {
		m := &ms[i]
		for _, id := range []*string{&m.Subject, &m.Parent, &m.Into} {
			if strings.HasPrefix(*id, "new:") {
				continue
			}
			real, ok := at[*id]
			if !ok {
				return false
			}
			*id = real
		}
	}
	return true
}

// BetterNames has a model name the subjects of a tree that are given without a name. Those it does not name stay so.
func BetterNames(ctx context.Context, ask Asker, c *Corpus, p Plan, above []string, top []*Branch) error {
	return ModelNames{Examples: 5, Batch: 12, ask: ask}.level(ctx, c, p, top, above)
}

// Names without a language model: the words and short phrases that the texts about a subject have and those about its
// neighbours do not. The name of a subject leaves out what the subjects above it are called already, because a name
// that repeats the one above says nothing.

// WordNames names subjects by their words.
type WordNames struct {
	Phrase int `json:"phrase"` // the most words of a phrase
	Texts  int `json:"texts"`  // the documents of a subject that are read
}

// standardNames are the parameters when none are set.
var standardNames = WordNames{Phrase: 3, Texts: 200}

// Check refuses values that cannot work.
func (n WordNames) Check() error {
	if err := atLeast("phrase", n.Phrase, 1); err != nil {
		return err
	}
	return atLeast("texts", n.Texts, 1)
}

// Name names every subject that has no name.
func (n WordNames) Name(_ context.Context, c *Corpus, _ Plan, top []*Branch) error {
	n.level(c, top, map[string]bool{})
	return nil
}

// level names the subjects under one. above are the words of the names above them.
func (n WordNames) level(c *Corpus, nodes []*Branch, above map[string]bool) {
	read := make([]phrases, len(nodes))
	for i, x := range nodes {
		read[i] = n.read(c, x.Texts)
	}
	taken := map[string]bool{}
	for _, x := range nodes {
		taken[textutil.Fold(x.Label)] = true
	}
	for i, x := range nodes {
		if x.Label == "" {
			x.Label = nameOf(read, i, c.Common, above, taken)
			taken[textutil.Fold(x.Label)] = true
		}
		under := maps.Clone(above)
		for _, w := range textutil.Words(x.Label) {
			under[w] = true
		}
		n.level(c, x.Under, under)
	}
}

// phrases are the runs of words of some texts: how many texts have each, and how it is written most.
type phrases struct {
	in      map[string]int
	written map[string]map[string]int
	texts   int
}

// read collects the phrases of some texts, evenly taken.
func (n WordNames) read(c *Corpus, of []int) phrases {
	out := phrases{in: map[string]int{}, written: map[string]map[string]int{}}
	out.texts = min(len(of), n.Texts)
	for i := range out.texts {
		seen := map[string]bool{}
		for _, run := range runsOf(c.Texts[of[i*len(of)/out.texts]].all()) {
			for from := range run {
				for to := from + 1; to <= min(len(run), from+n.Phrase); to++ {
					out.add(run[from:to], seen)
				}
			}
		}
	}
	return out
}

// add counts a phrase, once per text. One that starts or ends with an empty word is none.
func (p phrases) add(ws []string, seen map[string]bool) {
	first, last := textutil.Fold(ws[0]), textutil.Fold(ws[len(ws)-1])
	if !telling(first) || !telling(last) {
		return
	}
	text := strings.Join(ws, " ")
	key := textutil.Fold(text)
	if seen[key] {
		return
	}
	seen[key] = true
	p.in[key]++
	if p.written[key] == nil {
		p.written[key] = map[string]int{}
	}
	p.written[key][text]++
}

// runsOf cuts a text into runs of words with nothing but a space or a hyphen between them.
func runsOf(text string) [][]string {
	var out [][]string
	for _, line := range strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != ' ' && r != '-' && r != '\''
	}) {
		if ws := strings.Fields(strings.ReplaceAll(line, "-", " ")); len(ws) > 0 {
			out = append(out, ws)
		}
	}
	return out
}

// scored is a phrase with how well it tells one group from the others.
type scored struct {
	key   string
	score float64
}

// nameOf makes the name of group g: the phrase that tells the most, and a second word beside a single one.
func nameOf(read []phrases, g int, c Common, above, taken map[string]bool) string {
	all := ranked(read, g, c, above)
	if len(all) == 0 {
		return numbered("Other", taken)
	}
	for i, s := range all[:min(len(all), 12)] {
		name := read[g].write(s.key)
		if !strings.Contains(s.key, " ") {
			name = beside(read[g], name, s.key, all[i+1:])
		}
		name = capital(name)
		if !taken[textutil.Fold(name)] {
			return name
		}
	}
	return numbered(capital(read[g].write(all[0].key)), taken)
}

// ranked are the phrases of group g, the most telling first.
func ranked(read []phrases, g int, c Common, above map[string]bool) []scored {
	var out []scored
	for key, n := range read[g].in {
		if n < min(2, read[g].texts) || repeats(key, above) {
			continue
		}
		here, there, others := float64(n)/float64(read[g].texts), 0.0, 0
		for h, r := range read {
			if h != g {
				there += float64(r.in[key])
				others += r.texts
			}
		}
		there = (there + 0.5) / float64(others+1)
		if here <= there || others == 0 && c.hollow(key) {
			continue
		}
		score := here * (math.Log(here/there) + 0.1*c.weight(key))
		score *= 1 + 0.35*float64(strings.Count(key, " "))
		out = append(out, scored{key, score})
	}
	slices.SortFunc(out, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key))
	})
	return out
}

// hollow tells whether a phrase starts or ends with an everyday word. Beside other subjects their documents tell as
// much.
func (c Common) hollow(key string) bool {
	ws := strings.Fields(key)
	return c.weight(ws[0]) == 0 || c.weight(ws[len(ws)-1]) == 0
}

// repeats tells whether a phrase says a word again that a name above has.
func repeats(key string, above map[string]bool) bool {
	return slices.ContainsFunc(strings.Fields(key), func(w string) bool { return above[w] })
}

// beside adds a second word to a name of one word, when one tells about as much.
func beside(p phrases, name, key string, more []scored) string {
	for i, s := range more {
		if i == 5 {
			break
		}
		if !strings.Contains(s.key, key) && !strings.Contains(key, s.key) && !kin(s.key, key) {
			return name + ", " + p.write(s.key)
		}
	}
	return name
}

// kin tells whether two words are forms of one, by how they start.
func kin(a, b string) bool {
	n := 0
	for n < min(len(a), len(b)) && a[n] == b[n] {
		n++
	}
	return n >= 4 && n >= min(len(a), len(b))-2
}

// write is a phrase as most texts write it.
func (p phrases) write(key string) string {
	best, n := key, 0
	for _, w := range slices.Sorted(maps.Keys(p.written[key])) {
		if k := p.written[key][w]; k > n {
			best, n = w, k
		}
	}
	return best
}

// capital writes the first letter large.
func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// numbered is a name that is not taken.
func numbered(name string, taken map[string]bool) string {
	free := name
	for i := 2; taken[textutil.Fold(free)]; i++ {
		free = name + " " + strconv.Itoa(i)
	}
	return free
}

// Groups of texts that are alike. How the texts are compared and grouped is another package's work, which reaches this
// one through Grouper: by meaning with an embedding model, else by the words of the texts.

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

// The four steps of a taxonomy that can be swapped, and what they are built from. The standard algorithm of each needs
// no model. The one called "model" does what the standard one does and then has a language model improve on it, and it
// does the standard one alone where no model may be asked.

// Asker asks a language model. prompt names a text of the prompts folder, in is the data the model gets, shape is the
// JSON schema of the answer, and out takes it.
type Asker interface {
	Ask(ctx context.Context, prompt string, in any, shape map[string]any, out any) error
}

// Tools is what an algorithm is built from. Ask is nil when no model may be asked.
type Tools struct {
	Group Grouper
	Ask   Asker
}

// Plan is what people want of a tree.
type Plan struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Depth   int    `json:"levels"`
}

// Branch is a subject of a draft. Texts are the places in the corpus of all texts about it, those of the subjects under
// it included.
type Branch struct {
	Label      string
	Definition string
	Others     []string
	Texts      []int
	Under      []*Branch
}

// Builder drafts a tree from texts, in any way: from the documents up, from the top down, or from a list it knows. It
// names a subject or leaves the name empty for the Namer, and a subject may be without texts. Tidy brings what it
// returns into shape.
type Builder interface {
	Build(ctx context.Context, c *Corpus, p Plan) ([]*Branch, error)
}

// Namer names the subjects of a draft that have no name yet.
type Namer interface {
	Name(ctx context.Context, c *Corpus, p Plan, top []*Branch) error
}

// Place is a subject that a text is filed under.
type Place struct {
	Subject    string
	Score      float64
	Start, End int    // the part of the body that says so, in characters
	Quote      string // what it says
	ByModel    bool
}

// Filer files texts under the subjects of a tree, and answers with the places of each. A text with no place fits none
// of them. A place without a quote gets the sentence whose words speak for the subject the most. A filer that goes by
// words leaves out those of Subject.Without. What people decided about a document is put in its place after that.
type Filer interface {
	File(ctx context.Context, t *Tree, ts []Text) ([][]Place, error)
}

// Flat is a Filer that compares a text with subjects anywhere in the tree. After a change to the tree every document is
// filed again then. For the others it is enough to file those that were beside the subject that changed.
type Flat interface {
	Filer
	Flat() bool
}

// Learner is a Filer that learns from documents that are filed already, such as a classifier. Until it has learned the
// standard algorithm files. It learns again when the tree is another one, when there are twice the documents, and when
// people decided about more of them, and every document is filed again after that.
type Learner interface {
	Filer
	// Learn returns what it learned, as JSON that is kept and never holds the texts themselves.
	Learn(ctx context.Context, t *Tree, from Lessons) (json.RawMessage, error)
	// Recall takes what Learn returned. File is called after that.
	Recall(learned json.RawMessage) error
}

// Lessons are documents with their subjects. Sure are those that people put there, and Filed all of them, by the id of
// the subject they are right under.
type Lessons struct {
	Sure  map[string][]string
	Filed map[string][]string
	Read  func(ctx context.Context, ids []string) ([]Text, error)
}

// Keeper finds what to change in a tree. Whether argus makes a change or suggests it is not up to the Keeper, and an
// idea that was turned down is left out without it.
type Keeper interface {
	Look(ctx context.Context, f *Findings) ([]Idea, error)
}

// The stages.
var (
	Builders = algo.NewStage[Tools, Builder]("taxonomy_build", "groups")
	Namers   = algo.NewStage[Tools, Namer]("taxonomy_names", "words")
	Filers   = algo.NewStage[Tools, Filer]("taxonomy_filing", "words")
	Keepers  = algo.NewStage[Tools, Keeper]("taxonomy_upkeep", "counts")
)

// init registers the algorithms.
func init() {
	algo.Register(Builders, "groups", "Groups documents that are alike, then groups again inside each group. Calls no "+
		"language model.", standardGroups, func(_ Tools, g Groups) (Builder, error) { return g, nil },
		algo.Label{Title: "Groups"})
	algo.Register(Builders, "model", "Has a language model arrange the groups into a tree for the purpose of the "+
		"taxonomy.", Arrange{Groups: standardGroups, Examples: 5}, func(t Tools, a Arrange) (Builder, error) {
		a.ask = t.Ask
		return a, nil
	}, algo.Label{Title: "Language model", Experimental: true})
	algo.Register(Builders, "topdown", "Has a language model read a sample of the documents and divide them from the "+
		"top down, level by level.", standardTopDown, func(t Tools, d TopDown) (Builder, error) {
		d.ask = t.Ask
		return d, nil
	}, algo.Label{Title: "Language model, from the top down", Experimental: true})
	algo.Register(Namers, "words", "Names a subject by the words that tell it from its neighbours. Calls no model.",
		standardNames, func(_ Tools, n WordNames) (Namer, error) { return n, nil }, algo.Label{Title: "Words"})
	algo.Register(Namers, "model", "Has a language model write a short name, a definition and other names.",
		ModelNames{Examples: 5, Batch: 12}, func(t Tools, n ModelNames) (Namer, error) {
			n.ask = t.Ask
			return n, nil
		}, algo.Label{Title: "Language model", Experimental: true})
	algo.Register(Filers, "words", "Goes down the tree to the subjects whose words a document has. Calls no model.",
		standardFiling, func(_ Tools, w WordFiling) (Filer, error) { return w, nil }, algo.Label{Title: "Words"})
	algo.Register(Filers, "model", "Files by words, and has a language model file what the words could not place.",
		ModelFiling{WordFiling: standardFiling, Batch: 10, Chars: 1500}, func(t Tools, m ModelFiling) (Filer, error) {
			m.ask = t.Ask
			return m, nil
		}, algo.Label{Title: "Words, then a language model", Experimental: true})
	algo.Register(Keepers, "counts", "Finds subjects that hold too much, too little or the same as another one, and "+
		"documents that fit nowhere. Calls no model.", standardCounts,
		func(t Tools, c Counts) (Keeper, error) {
			c.tools = t
			return c, nil
		}, algo.Label{Title: "Counts"})
	algo.Register(Keepers, "model", "Has a language model judge what the counts found, and say why.",
		Judged{Counts: standardCounts}, func(t Tools, j Judged) (Keeper, error) {
			j.tools = t
			return j, nil
		}, algo.Label{Title: "Counts, then a language model", Experimental: true})
}

// atLeast refuses a parameter that is too small.
func atLeast(name string, v, least int) error {
	if v < least {
		return fmt.Errorf("%s must be at least %d", name, least)
	}
	return nil
}

// share refuses a parameter that is no share.
func share(name string, v float64) error {
	if v < 0 || v > 1 {
		return fmt.Errorf("%s must be from 0 to 1", name)
	}
	return nil
}

// ErrModel marks an error of a language model. What an algorithm returned beside it is good, found without the model.
var ErrModel = errors.New("the language model did not answer")

// Drafting a tree from the top down with a language model, after the idea of TaxoAdapt (arXiv 2506.10737): each
// document gets a topic of its own, the topics become the subjects of a level, and a subject that many documents are
// about is divided in the same way. The model reads a sample. The other documents are filed later like any new one,
// so the cost does not grow with their number.

// TopDown has a model read a sample of the documents, level by level.
type TopDown struct {
	Sample int `json:"sample"` // the documents that the model reads
	Batch  int `json:"batch"`  // the documents of one call
	Chars  int `json:"chars"`  // of a document that the model reads
	Widest int `json:"widest"` // the most subjects under one
	Dense  int `json:"dense"`  // a subject with this many documents of the sample is divided, and so many need a place
	Least  int `json:"least"`  // the documents of the sample that a subject needs
	ask    Asker
}

// standardTopDown are the parameters when none are set.
var standardTopDown = TopDown{Sample: 800, Batch: 20, Chars: 600, Widest: 12, Dense: 40, Least: 3}

// Check refuses values that cannot work.
func (t TopDown) Check() error {
	return errors.Join(atLeast("sample", t.Sample, 10), atLeast("batch", t.Batch, 1), atLeast("chars", t.Chars, 100),
		atLeast("widest", t.Widest, 2), atLeast("dense", t.Dense, 4), atLeast("least", t.Least, 1))
}

// Build drafts the tree. Without a model, or when it answers nothing for the first level, the groups make it. When it
// stops answering later the levels there are stay.
func (t TopDown) Build(ctx context.Context, c *Corpus, p Plan) ([]*Branch, error) {
	var failed error
	if t.ask != nil {
		root := &Branch{Texts: spread(len(c.Texts), t.Sample)}
		failed = t.divide(ctx, c, p, root, nil)
		if len(root.Under) > 0 {
			return root.Under, failed
		}
	}
	if failed != nil && !errors.Is(failed, ErrModel) {
		return nil, failed
	}
	plain, err := standardGroups.Build(ctx, c, p)
	return plain, errors.Join(err, failed)
}

// spread picks up to most of n texts, evenly from the first to the last.
func spread(n, most int) []int {
	out := make([]int, min(n, most))
	for i := range out {
		out[i] = i * n / len(out)
	}
	return out
}

// divide gives a subject narrower ones, and those theirs. above are the names from the top down to it.
func (t TopDown) divide(ctx context.Context, c *Corpus, p Plan, n *Branch, above []string) error {
	if len(above) >= p.Depth || len(above) > 0 && len(n.Texts) < t.Dense {
		return nil
	}
	open, err := t.topics(ctx, c, p, n.Texts, above)
	if err != nil {
		return err
	}
	open, err = t.cover(ctx, p, n, above, open)
	for err == nil && waiting(open) >= t.Dense && len(n.Under) < t.Widest {
		before := len(open)
		if open, err = t.cover(ctx, p, n, above, open); len(open) == before {
			break
		}
	}
	n.Under = slices.DeleteFunc(n.Under, func(u *Branch) bool { return len(u.Texts) < t.Least })
	if len(n.Under) < 2 && len(above) > 0 {
		n.Under = nil
	}
	slices.SortStableFunc(n.Under, func(a, b *Branch) int { return len(b.Texts) - len(a.Texts) })
	for _, u := range n.Under {
		if err != nil {
			return err
		}
		err = t.divide(ctx, c, p, u, append(slices.Clone(above), u.Label))
	}
	return err
}

// topic is what a few documents of the sample are about, in the words of the model.
type topic struct {
	label string
	texts []int
}

// waiting is how many documents some topics have.
func waiting(ts []topic) int {
	n := 0
	for _, x := range ts {
		n += len(x.texts)
	}
	return n
}

// topics has the model say what each of some texts is about, one level below a subject. The most frequent come first.
func (t TopDown) topics(ctx context.Context, c *Corpus, p Plan, of []int, above []string) ([]topic, error) {
	at := map[string]int{}
	var out []topic
	for some := range slices.Chunk(of, t.Batch) {
		docs := make([]map[string]any, len(some))
		for n, i := range some {
			docs[n] = map[string]any{"n": n, "title": c.Texts[i].Title, "text": short(c.Texts[i].Body, t.Chars)}
		}
		var got struct {
			Documents []struct {
				N     int    `json:"n"`
				Topic string `json:"topic"`
			} `json:"documents"`
		}
		err := t.ask.Ask(ctx, "taxonomies/topics", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
			"topics_so_far": labelsOf(out, 40), "documents": docs},
			object(map[string]any{"documents": list(object(map[string]any{"n": num, "topic": text}))}), &got)
		if err != nil {
			return nil, err
		}
		read := map[int]bool{}
		for _, d := range got.Documents {
			label := clean(d.Topic)
			key := textutil.Fold(label)
			if d.N < 0 || d.N >= len(some) || read[d.N] || label == "" {
				continue
			}
			read[d.N] = true
			if _, there := at[key]; !there {
				at[key] = len(out)
				out = append(out, topic{label: label})
			}
			out[at[key]].texts = append(out[at[key]].texts, some[d.N])
		}
	}
	slices.SortStableFunc(out, func(a, b topic) int { return len(b.texts) - len(a.texts) })
	return out, nil
}

// labelsOf are the names of the topics that the most documents have.
func labelsOf(ts []topic, most int) []string {
	byCount := slices.SortedStableFunc(slices.Values(ts), func(a, b topic) int { return len(b.texts) - len(a.texts) })
	out := []string{}
	for _, x := range byCount[:min(most, len(byCount))] {
		out = append(out, x.label)
	}
	return out
}

// covering is a subject in the answer of the model, with the topics it covers.
type covering struct {
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Others     []string `json:"other_names"`
	Topics     []int    `json:"topics"`
}

// cover has the model make subjects right under one from topics, or put topics under those there are. It returns the
// topics that have no place yet.
func (t TopDown) cover(ctx context.Context, p Plan, n *Branch, above []string, open []topic) ([]topic, error) {
	if len(open) == 0 {
		return nil, nil
	}
	shown := make([]map[string]any, len(open))
	for i, x := range open {
		shown[i] = map[string]any{"n": i, "topic": x.label, "documents": len(x.texts)}
	}
	there := []map[string]string{}
	at := map[string]*Branch{}
	for _, u := range n.Under {
		there = append(there, map[string]string{"label": u.Label, "definition": u.Definition})
		at[textutil.Fold(u.Label)] = u
	}
	var got struct {
		Subjects []covering `json:"subjects"`
	}
	err := t.ask.Ask(ctx, "taxonomies/divide", map[string]any{"taxonomy": p, "above": append([]string{}, above...),
		"subjects_so_far": there, "most": t.Widest, "topics": shown}, object(map[string]any{"subjects": list(object(
		map[string]any{"label": text, "definition": text, "other_names": list(text), "topics": list(num)}))}), &got)
	if err != nil {
		return open, err
	}
	used := map[int]bool{}
	for _, s := range got.Subjects {
		u := t.subject(n, at, s, above)
		if u == nil {
			continue
		}
		for _, k := range s.Topics {
			if k >= 0 && k < len(open) && !used[k] {
				used[k] = true
				u.Texts = append(u.Texts, open[k].texts...)
			}
		}
		slices.Sort(u.Texts)
	}
	var left []topic
	for i, x := range open {
		if !used[i] {
			left = append(left, x)
		}
	}
	return left, nil
}

// subject finds the subject of an answer under one, or adds it. It is nil for one without a name of its own, and when
// there are as many as there may be.
func (t TopDown) subject(n *Branch, at map[string]*Branch, s covering, above []string) *Branch {
	label := clean(s.Label)
	key := textutil.Fold(label)
	if u := at[key]; u != nil {
		return u
	}
	same := func(up string) bool { return textutil.Fold(up) == key }
	if label == "" || len(n.Under) >= t.Widest || slices.ContainsFunc(above, same) {
		return nil
	}
	at[key] = &Branch{Label: label, Definition: strings.TrimSpace(s.Definition), Others: s.Others}
	n.Under = append(n.Under, at[key])
	return at[key]
}

// The tree as documents are filed under it, and the filing by words. A document goes down from the top: at every level
// it follows the subjects whose words it has, and more than one only where they fit about as well.

// Subject is a subject of a tree. Words is what it has learned from its documents, nil when there were none.
type Subject struct {
	ID         string
	Parent     string
	Label      string
	Definition string
	Others     []string
	Words      Profile
	Without    []string // words that say nothing about it, whatever its documents have
	ByPerson   bool
	WordsID    string // what its words are kept under, for the caller
}

// Tree is the subjects of a taxonomy, ready for filing.
type Tree struct {
	Plan     Plan
	Subjects []Subject
	Common   Common
	Floor    float64 // a text that scores less on a subject is not about it
	at       map[string]int
	under    map[string][]int
	speaks   map[string][]vote // for each word, the subjects it speaks for
}

// vote is how much a word speaks for a subject.
type vote struct {
	subject int
	by      float64
}

// LeastFloor is the floor of a tree that was not drafted from documents.
const LeastFloor = 0.02

// NewTree makes a tree. A subject whose parent is not there is at the top, and so is one that would be above itself.
func NewTree(p Plan, subjects []Subject, c Common, floor float64) *Tree {
	t := &Tree{Plan: p, Subjects: subjects, Common: c, Floor: max(floor, LeastFloor), at: map[string]int{},
		under: map[string][]int{}, speaks: map[string][]vote{}}
	for i, s := range subjects {
		t.at[s.ID] = i
	}
	for i, s := range subjects {
		if _, ok := t.at[s.Parent]; !ok || t.circles(s.ID) {
			subjects[i].Parent = ""
		}
		t.under[subjects[i].Parent] = append(t.under[subjects[i].Parent], i)
	}
	for _, i := range t.under[""] {
		t.profile(i)
	}
	return t
}

// circles tells whether a subject is above itself.
func (t *Tree) circles(id string) bool {
	up := t.Subjects[t.at[id]].Parent
	for range t.Subjects {
		i, ok := t.at[up]
		if !ok || up == id {
			return ok
		}
		up = t.Subjects[i].Parent
	}
	return false
}

// profile works out what speaks for a subject, which is also what speaks for the subjects under it.
func (t *Tree) profile(i int) Profile {
	s := t.Subjects[i]
	own := s.Words
	if len(own) == 0 {
		own = ProfileOfName(s.Label, s.Others, s.Definition, t.Common)
	}
	ps := []Profile{own}
	var below []Profile
	for _, k := range t.under[s.ID] {
		below = append(below, t.profile(k))
	}
	if len(below) > 0 {
		ps = append(ps, shapeTogether(below))
	}
	p := maps.Clone(shapeTogether(ps))
	for _, w := range s.Without {
		delete(p, w)
	}
	for w, v := range p {
		t.speaks[w] = append(t.speaks[w], vote{i, v})
	}
	return p
}

// Get is a subject by its id, false when there is none.
func (t *Tree) Get(id string) (Subject, bool) {
	i, ok := t.at[id]
	if !ok {
		return Subject{}, false
	}
	return t.Subjects[i], true
}

// Under are the subjects right under one, or at the top for an empty id.
func (t *Tree) Under(id string) []Subject {
	out := make([]Subject, 0, len(t.under[id]))
	for _, i := range t.under[id] {
		out = append(out, t.Subjects[i])
	}
	return out
}

// Path are the labels from the top down to a subject.
func (t *Tree) Path(id string) []string {
	var out []string
	for s, ok := t.Get(id); ok; s, ok = t.Get(s.Parent) {
		out = append(out, s.Label)
	}
	slices.Reverse(out)
	return out
}

// Level is how deep a subject is, 1 at the top.
func (t *Tree) Level(id string) int { return len(t.Path(id)) }

// Below are the ids of a subject and of all under it.
func (t *Tree) Below(id string) []string {
	out := []string{id}
	for _, i := range t.under[id] {
		out = append(out, t.Below(t.Subjects[i].ID)...)
	}
	return out
}

// Scores are how well a text fits each subject, by the place of the subject.
func (t *Tree) Scores(b Bag) []float64 {
	out := make([]float64, len(t.Subjects))
	if b.Long == 0 {
		return out
	}
	for w, v := range b.Of {
		for _, x := range t.speaks[w] {
			out[x.subject] += v * x.by
		}
	}
	for i := range out {
		out[i] /= b.Long * scale
	}
	return out
}

// WordFiling files by words.
type WordFiling struct {
	Close float64 `json:"close"` // a second subject counts when it fits at least this well, compared with the best one
	Most  int     `json:"most"`  // the most subjects of a document
}

// standardFiling are the parameters when none are set.
var standardFiling = WordFiling{Close: 0.9, Most: 3}

// Check refuses values that cannot work.
func (f WordFiling) Check() error {
	return errors.Join(share("close", f.Close), atLeast("most", f.Most, 1))
}

// File files texts.
func (f WordFiling) File(_ context.Context, t *Tree, ts []Text) ([][]Place, error) {
	out := make([][]Place, len(ts))
	for i, x := range ts {
		b := BagOf(x)
		found := f.down(t, t.Scores(b), "")
		slices.SortStableFunc(found, func(a, b Place) int { return cmp.Compare(b.Score, a.Score) })
		out[i] = found[:min(len(found), f.Most)]
		for j := range out[i] {
			out[i][j].quote(t, x.Body)
		}
	}
	return out, nil
}

// down goes from a subject to those under it that fit, as deep as they do.
func (f WordFiling) down(t *Tree, scores []float64, from string) []Place {
	best := 0.0
	for _, i := range t.under[from] {
		best = max(best, scores[i])
	}
	if best < t.Floor {
		return nil
	}
	var out []Place
	for _, i := range t.under[from] {
		if scores[i] < t.Floor || scores[i] < f.Close*best {
			continue
		}
		if deeper := f.down(t, scores, t.Subjects[i].ID); len(deeper) > 0 {
			out = append(out, deeper...)
			continue
		}
		out = append(out, Place{Subject: t.Subjects[i].ID, Score: math.Round(scores[i]*1e4) / 1e4})
	}
	return out
}

const (
	quoteLong = 300 // the characters of a quote
	quoteFrom = 400 // the sentences of a text that are looked at
)

// quote finds the sentence of a text that says the most about the subject of a place. A greeting or a name alone counts
// for less than a sentence.
func (p *Place) quote(t *Tree, body string) {
	i := t.at[p.Subject]
	best, from, to := 0.0, 0, 0
	for _, s := range sentences(body, quoteFrom) {
		sum, n := 0.0, 0
		for w := range BagOf(Text{Body: body[s[0]:s[1]]}).Of {
			n++
			for _, v := range t.speaks[w] {
				if v.subject == i {
					sum += v.by
				}
			}
		}
		if score := sum / math.Sqrt(float64(n+4)) * min(1, float64(n)/saysMuch); n > 0 && score > best {
			best, from, to = score, s[0], s[1]
		}
	}
	if best == 0 {
		o := Opening(Text{Body: body})
		p.Start, p.End, p.Quote = o.Start, o.End, o.Quote
		return
	}
	p.cut(body, from, to)
}

// cut takes a part of a text, given in bytes, as the quote.
func (p *Place) cut(body string, from, to int) {
	q := []rune(body[from:to])
	q = q[:min(len(q), quoteLong)]
	p.Start = utf8.RuneCountInString(body[:from])
	p.End, p.Quote = p.Start+len(q), string(q)
}

// sentences are the places of the sentences of a text, in bytes, at most a number of them.
func sentences(s string, most int) [][2]int {
	var out [][2]int
	from := 0
	end := func(to int) {
		part := s[from:to]
		lead := len(part) - len(strings.TrimLeftFunc(part, unicode.IsSpace))
		if text := strings.TrimSpace(part); text != "" {
			out = append(out, [2]int{from + lead, from + lead + len(text)})
		}
		from = to
	}
	for i, r := range s {
		if len(out) == most {
			return out
		}
		next := i + utf8.RuneLen(max(r, 0))
		if r == '\n' || strings.ContainsRune(".!?。", r) && (next >= len(s) || s[next] == ' ' || r == '。') {
			end(min(next, len(s)))
		}
	}
	end(len(s))
	return out[:min(len(out), most)]
}

// PlaceIn is a place under a subject that somebody chose, with the part of the text that says the most about it.
func PlaceIn(t *Tree, subject string, x Text) Place {
	p := Place{Subject: subject, Score: 1}
	if _, ok := t.at[subject]; ok {
		p.quote(t, x.Body)
	}
	return p
}

// saysMuch is how many telling words make a sentence worth quoting.
const saysMuch = 3

// Opening is the place of a text that fits no subject. Its quote is the first sentence that says much, or the one that
// says the most.
func Opening(x Text) Place {
	p, most := Place{}, -1
	for _, s := range sentences(x.Body, quoteFrom) {
		n := len(BagOf(Text{Body: x.Body[s[0]:s[1]]}).Of)
		if n > most {
			most = n
			p.cut(x.Body, s[0], s[1])
		}
		if n >= saysMuch {
			break
		}
	}
	return p
}

// FloorOf is the floor of a drafted tree: what nearly all of its texts score on the subject at the top that they are
// in.
func FloorOf(c *Corpus, top []*Branch) float64 {
	var all []float64
	for _, n := range top {
		if len(n.Texts) == 0 {
			continue
		}
		all = append(all, c.fits(n.Texts)...)
	}
	if len(all) == 0 {
		return LeastFloor
	}
	slices.Sort(all)
	return min(0.06, max(LeastFloor, 0.7*all[len(all)/50]))
}

// ProfileIn is the profile of some of the texts of a corpus.
func ProfileIn(c *Corpus, of []int) Profile { return c.profile(of) }
