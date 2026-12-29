// The end of a labelling: labels that say nearly the same are put under one. The narrow ones stay below it, so a person
// can look at either level, and nothing that a document was labelled with is lost.

package clusters

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// tidy has the labels put together, when there are new ones since the last time.
func (x *labelRun) tidy(ctx context.Context) error {
	if !x.grown || len(x.pool) < 2 {
		return nil
	}
	shown, documents, err := x.largest(ctx)
	if err != nil {
		return err
	}
	labels := make([]tag, len(shown))
	for i, p := range shown {
		labels[i] = p.tag
	}
	all, err := x.together(ctx, labels, documents)
	if err != nil {
		return err
	}
	if all, err = x.fold(ctx, all, shown, documents); err != nil {
		return err
	}
	return x.st.InTx(ctx, func(ctx context.Context) error {
		if err := x.regroup(ctx, shown, all); err != nil {
			return err
		}
		x.grown, x.seq = false, x.seq+1
		return x.count(ctx, store.Row{"grown": false, "seq": x.seq})
	})
}

// together asks which labels say the same, and once more when nothing can be read from the answer. After that the
// labels stay as they are, since every document has one already.
func (x *labelRun) together(ctx context.Context, labels []tag, documents []int) ([]bundle, error) {
	for range 2 {
		if err := x.spend(); err != nil {
			return nil, err
		}
		all, err := x.how.Tidy(ctx, x.w, labels, documents)
		if !errors.Is(err, errUnusable) {
			return all, err
		}
	}
	return nil, nil
}

// foldAt is how many labels one call puts under broader ones.
const foldAt = 40

// fold brings the labels closer to the number that a person wants. Where a model leaves many more, the largest stay
// and each of the others is put under the closest of them. One that has nothing to do with any stays.
func (x *labelRun) fold(ctx context.Context, all []bundle, shown []pooled, documents []int) ([]bundle, error) {
	tops := topsOf(all, shown)
	if x.w.Groups == 0 || len(tops) <= x.w.Groups+x.w.Groups/4 {
		return all, nil
	}
	size := func(b bundle) int {
		n := 0
		for _, l := range b.Labels {
			n += documents[l-1]
		}
		return n
	}
	slices.SortStableFunc(tops, func(a, b bundle) int { return cmp.Compare(size(b), size(a)) })
	kept, rest := tops[:x.w.Groups], tops[x.w.Groups:]
	kept = slices.Clip(kept)
	var alone []bundle
	labels := make([]tag, len(kept))
	for i, b := range kept {
		labels[i] = b.tag
	}
	for some := range slices.Chunk(rest, foldAt) {
		small := make([]tag, len(some))
		for i, b := range some {
			small[i] = b.tag
		}
		if err := x.spend(); err != nil {
			return nil, err
		}
		found, err := x.how.Fold(ctx, x.w, labels, small)
		if err != nil && !errors.Is(err, errUnusable) {
			return nil, err
		}
		for i, b := range some {
			if to := found[i]; to > 0 {
				kept[to-1].Labels = append(kept[to-1].Labels, b.Labels...)
			} else {
				alone = append(alone, b)
			}
		}
	}
	return append(kept, alone...), nil
}

// topsOf are the labels that nothing is above: the bundles of a model, and every label in none of them.
func topsOf(all []bundle, shown []pooled) []bundle {
	taken := make([]bool, len(shown))
	var out []bundle
	for _, b := range all {
		b.tag = b.cut()
		var in []int
		for _, n := range b.Labels {
			if n >= 1 && n <= len(shown) && !taken[n-1] {
				taken[n-1], in = true, append(in, n)
			}
		}
		if len(in) > 0 {
			out = append(out, bundle{tag: b.tag, Labels: in})
		}
	}
	for i, p := range shown {
		if !taken[i] {
			out = append(out, bundle{tag: p.tag, Labels: []int{i + 1}})
		}
	}
	return out
}

// largest are the labels with the most texts, with the number of each. The model is shown no more than fit into a call.
func (x *labelRun) largest(ctx context.Context) ([]pooled, []int, error) {
	groups, err := x.st.GroupBy(ctx, tagged, expr.Eq("labelling", x.id), "label")
	if err != nil {
		return nil, nil, err
	}
	n := map[string]int{}
	for _, g := range groups {
		if id, ok := g.Keys[0].(string); ok {
			n[id] = int(g.N)
		}
	}
	out := slices.Clone(x.pool)
	slices.SortStableFunc(out, func(a, b pooled) int { return cmp.Compare(n[b.id], n[a.id]) })
	out = out[:min(len(out), mostTidied)]
	documents := make([]int, len(out))
	for i, p := range out {
		documents[i] = n[p.id]
	}
	return out, documents, nil
}

// regroup puts labels under others. What was put together before is forgotten, but a label that stood for others keeps
// its id when it is asked for by the same name, so that links to it still work.
func (x *labelRun) regroup(ctx context.Context, shown []pooled, all []bundle) error {
	mine := expr.Eq("labelling", x.id)
	old, err := x.st.Rows(ctx, tags, store.Query{Where: expr.And(mine, expr.Eq("made", true))})
	if err != nil {
		return err
	}
	made := map[string]string{}
	for _, r := range old {
		made[tag{Name: store.Str(r, "name")}.key()] = store.Str(r, "id")
	}
	if _, err := x.st.Update(ctx, tags, mine, "", store.Row{"parent": ""}); err != nil {
		return err
	}
	if _, err := x.st.Delete(ctx, tags, expr.And(mine, expr.Eq("made", true))); err != nil {
		return err
	}
	taken := make([]bool, len(shown))
	for _, b := range all {
		b.tag = b.cut()
		in := labelsIn(b, shown, taken)
		if len(in) < 2 || b.key() == "" {
			continue
		}
		if err := x.under(ctx, b.tag, in, made); err != nil {
			return err
		}
	}
	return nil
}

// under puts labels under one: the one among them that has the name, else a new one that stands for all of them.
func (x *labelRun) under(ctx context.Context, t tag, in []pooled, made map[string]string) error {
	top := ""
	for _, p := range in {
		if p.key() == t.key() {
			top = p.id
		}
	}
	if top == "" {
		r := tagRows(x.id, []tag{t})[0]
		r["made"] = true
		if id := made[t.key()]; id != "" {
			r["id"] = id
			delete(made, t.key())
		}
		var err error
		if top, err = x.st.Insert(ctx, tags, r); err != nil {
			return err
		}
	}
	var ids []string
	for _, p := range in {
		if p.id != top {
			ids = append(ids, p.id)
		}
	}
	_, err := x.st.Update(ctx, tags, expr.In("id", ids...), "", store.Row{"parent": top})
	return err
}

// labelsIn are the labels of a bundle that are in no other one.
func labelsIn(b bundle, shown []pooled, taken []bool) []pooled {
	var out []pooled
	for _, n := range b.Labels {
		if n < 1 || n > len(shown) || taken[n-1] {
			continue
		}
		taken[n-1], out = true, append(out, shown[n-1])
	}
	return out
}
