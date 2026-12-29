// The hierarchy of a long list of classes, built in blocks: related names go into one block, each block is arranged by
// itself, and the trees are then joined two by two, with the way from the top to every class in view. No question holds
// more than a few blocks, however long the list is.

package extraction

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// treeProposer is a backend that can arrange a bare list of classes under each other.
type treeProposer interface {
	ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error)
}

// classTree is some classes and the parents they have so far, without a cycle.
type classTree struct {
	names   []string
	parents map[string][]string
}

// newTree makes a tree of classes from answered parents, leaving out those that would close a cycle.
func newTree(names []string, answered map[string][]string) *classTree {
	t := &classTree{names: names, parents: map[string][]string{}}
	for _, n := range names {
		for _, p := range answered[n] {
			t.put(n, p)
		}
	}
	return t
}

// put places a class under a parent, unless it is there already or above it.
func (t *classTree) put(child, parent string) {
	if child != parent && !slices.Contains(t.parents[child], parent) && !t.under(parent, child, map[string]bool{}) {
		t.parents[child] = append(t.parents[child], parent)
	}
}

// under tells whether a class is another one or somewhere below it.
func (t *classTree) under(class, top string, seen map[string]bool) bool {
	if class == top {
		return true
	}
	if seen[class] {
		return false
	}
	seen[class] = true
	return slices.ContainsFunc(t.parents[class], func(p string) bool { return t.under(p, top, seen) })
}

// tops are the classes without a parent.
func (t *classTree) tops() []string {
	var out []string
	for _, n := range t.names {
		if len(t.parents[n]) == 0 {
			out = append(out, n)
		}
	}
	return out
}

// path is the way from the top to a class, through the first parent of each.
func (t *classTree) path(class string) string {
	out := []string{class}
	for len(t.parents[class]) > 0 {
		class = t.parents[class][0]
		out = append(out, class)
	}
	slices.Reverse(out)
	return strings.Join(out, " > ")
}

// joined is two trees next to each other.
func joined(a, b *classTree) *classTree {
	out := &classTree{names: slices.Concat(a.names, b.names), parents: map[string][]string{}}
	for _, t := range []*classTree{a, b} {
		for n, ps := range t.parents {
			out.parents[n] = slices.Clone(ps)
		}
	}
	return out
}

// newWord finds where a word written in one piece starts anew, as in LocalBusiness.
var newWord = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)

// blocksOf cuts a list into blocks of at most size names. Names that end alike, such as "gas station" and "bus
// station", stand next to each other, since the last word mostly says what kind of thing it is.
func blocksOf(names []string, size int) [][]string {
	key := func(n string) string {
		ws := strings.Fields(textutil.NormLabel(apart([]string{n})[0]))
		slices.Reverse(ws)
		return strings.Join(ws, " ")
	}
	sorted := slices.Clone(names)
	slices.SortStableFunc(sorted, func(a, b string) int {
		if c := strings.Compare(key(a), key(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return slices.Collect(slices.Chunk(sorted, size))
}

// inBlocks arranges a long list of classes block by block and joins the trees.
func (b *Model) inBlocks(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	blocks := blocksOf(types, b.cfg.TreeBlock)
	trees, err := each(b.cfg.Workers, len(blocks), func(i int) (*classTree, error) {
		got, err := b.arrange(ctx, blocks[i], sample)
		return newTree(blocks[i], got), err
	})
	for err == nil && len(trees) > 1 {
		trees, err = each(b.cfg.Workers, (len(trees)+1)/2, func(i int) (*classTree, error) {
			if 2*i+1 == len(trees) {
				return trees[2*i], nil
			}
			return b.graft(ctx, joined(trees[2*i], trees[2*i+1]), sample)
		})
	}
	if err != nil || len(trees) == 0 {
		return nil, err
	}
	return trees[0].parents, nil
}

// each makes n things at once on a few goroutines and returns them in order, or the first error.
func each[T any](workers, n int, mk func(i int) (T, error)) ([]T, error) {
	out, errs := make([]T, n), make([]error, n)
	parallel(max(1, workers), n, func(i int) { out[i], errs[i] = mk(i) })
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// graft has the model place the top classes of two trees that stand next to each other, a block of them at a time.
func (b *Model) graft(ctx context.Context, t *classTree, sample int) (*classTree, error) {
	near := NewNearest(ctx, nil, apart(t.names))
	for some := range slices.Chunk(t.tops(), b.cfg.TreeBlock) {
		shown := t.inView(ctx, near, some, 3*b.cfg.TreeBlock)
		lines, ids := make([]string, len(shown)), []string{}
		for i, n := range shown {
			lines[i] = fmt.Sprintf("T%d | %s", i, t.path(n))
			if slices.Contains(some, n) {
				ids = append(ids, fmt.Sprintf("T%d", i))
			}
		}
		data, err := b.call(ctx, "taxonomy", stepPrompt(ctx, "graft").System, prompts.Fill("extraction/graft_message",
			"classes", strings.Join(lines, "\n"), "tops", strings.Join(ids, ", ")), sample, parentsSchema())
		if err != nil {
			return nil, err
		}
		got := parentsIn(data, shown)
		for _, n := range some {
			for _, p := range got[n] {
				t.put(n, p)
			}
		}
	}
	return t, nil
}

// apart writes names with a space where a word written in one piece starts anew.
func apart(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = newWord.ReplaceAllString(n, "$1 $2")
	}
	return out
}

// inView are the classes that a question about some of the tops shows: all of a small tree, else these tops, the
// classes whose names are closest to theirs with what is above them, and the broadest of the others, up to most.
func (t *classTree) inView(ctx context.Context, near *Nearest, tops []string, most int) []string {
	if len(t.names) <= most {
		return t.names
	}
	in := strset{}
	for _, n := range tops {
		in[n] = true
	}
	add := func(n string) {
		if len(in) < most {
			in[n] = true
		}
	}
	for _, n := range apart(tops) {
		order := near.Order(ctx, n)
		for _, i := range order[:min(4, len(order))] {
			add(t.names[i])
			for up := t.parents[t.names[i]]; len(up) > 0; up = t.parents[up[0]] {
				add(up[0])
			}
		}
	}
	above := newCounter[string]()
	for _, n := range t.names {
		for _, p := range t.parents[n] {
			above.add(p, 1)
		}
	}
	for _, n := range byCount(above) {
		add(n)
	}
	return slices.DeleteFunc(slices.Clone(t.names), func(n string) bool { return !in[n] })
}

// proposedTree adds the parents that a backend proposes for all classes at once to the candidates for each. The backend
// still confirms every parent by itself.
func (d *Discovery) proposedTree(ctx context.Context, get func(string) *counter[string]) {
	tp, ok := d.backend.(treeProposer)
	if !d.p.WholeTree || !ok || len(d.cl) < 3 {
		return
	}
	var names []string
	at := map[string]string{}
	for _, k := range sortedClusters(d.cl) {
		if l := d.cl[k].label; at[l] == "" {
			at[l] = k
			names = append(names, l)
		}
	}
	got, err := tp.ProposeParents(ctx, names, 0)
	d.fail(err)
	for _, n := range names {
		for _, p := range got[n] {
			if at[p] != "" && at[p] != at[n] {
				get(at[n]).add(at[p], proposedWeight)
			}
		}
	}
}

// proposedWeight is how much a parent from the proposed hierarchy counts, a little less than one that the documents
// state.
const proposedWeight = 0.85

// sortedClusters lists the keys of clusters in order.
func sortedClusters(cl map[string]*cluster) []string {
	ks := strset{}
	for k := range cl {
		ks[k] = true
	}
	return ks.sorted()
}
