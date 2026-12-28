// The predicate pass over a long list. A model answers for every row, so an answer grows with the corpus until it no
// longer fits. A long list is therefore cut into batches of rows that connect the same kinds of things, and a second
// round compares one row per group, so that groups from different batches still meet.

package extraction

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// canonBatch is how many predicate wordings one request holds at most.
const canonBatch = 200

// canonLong is CanonPredicates for a list of any length. A list that fits in one request is asked as it is.
func (d *Discovery) canonLong(ctx context.Context, cons Consolidator, preds []PredWording,
	sample int) map[string]PredCanon {
	if len(preds) <= canonBatch {
		return d.canonBatches(ctx, cons, [][]PredWording{preds}, sample)
	}
	rows := slices.Clone(preds)
	slices.SortStableFunc(rows, func(a, b PredWording) int {
		return cmp.Or(cmp.Compare(a.SubjectType, b.SubjectType), cmp.Compare(a.ObjectType, b.ObjectType),
			cmp.Compare(a.Label, b.Label))
	})
	first := d.canonBatches(ctx, cons, batches(rows), sample)
	heads := groupHeads(rows, first)
	slices.SortStableFunc(heads, func(a, b PredWording) int {
		return cmp.Or(cmp.Compare(a.ObjectType, b.ObjectType), cmp.Compare(a.Label, b.Label),
			cmp.Compare(a.SubjectType, b.SubjectType))
	})
	return throughHeads(first, d.canonBatches(ctx, cons, batches(heads), sample))
}

// batches cuts rows into requests of about the same size.
func batches(rows []PredWording) [][]PredWording {
	n := (len(rows) + canonBatch - 1) / canonBatch
	out := make([][]PredWording, 0, n)
	for i := range n {
		out = append(out, rows[i*len(rows)/n:(i+1)*len(rows)/n])
	}
	return out
}

// canonBatches asks about every batch at the same time. With more than one, the canonical wording carries the number of
// its batch, because the same words from two batches were not compared.
func (d *Discovery) canonBatches(ctx context.Context, cons Consolidator, lists [][]PredWording,
	sample int) map[string]PredCanon {
	answers := make([]map[string]PredCanon, len(lists))
	parallel(len(lists), len(lists), func(i int) {
		res, err := cons.CanonPredicates(ctx, lists[i], sample)
		d.fail(err)
		answers[i] = res
	})
	if len(lists) == 1 {
		return answers[0]
	}
	out := map[string]PredCanon{}
	for i, res := range answers {
		for k, pc := range res {
			pc.Canonical = fmt.Sprintf("%s#%d", pc.Canonical, i)
			out[k] = pc
		}
	}
	return out
}

// groupHeads gives one row per group of a first round: its most frequent wording that reads in the direction of the
// group, with the facts of all.
func groupHeads(rows []PredWording, first map[string]PredCanon) []PredWording {
	best, facts := map[string]PredWording{}, map[string]int{}
	for _, p := range rows {
		pc, ok := first[p.Key]
		if !ok {
			continue
		}
		facts[pc.Canonical] += p.N
		b, seen := best[pc.Canonical]
		turned := seen && first[b.Key].Inverse
		if !seen || (turned && !pc.Inverse) || (turned == pc.Inverse && p.N > b.N) {
			best[pc.Canonical] = p
		}
	}
	out := make([]PredWording, 0, len(best))
	for _, c := range basic.SortedKeys(best) {
		out = append(out, best[c])
		out[len(out)-1].N = facts[c]
	}
	return out
}

// throughHeads joins two rounds: a wording belongs where the row that stood for its group went. A group whose row got
// no answer stays as the first round made it.
func throughHeads(first, second map[string]PredCanon) map[string]PredCanon {
	head := map[string]string{}
	for _, k := range basic.SortedKeys(second) {
		head[first[k].Canonical] = k
	}
	out := make(map[string]PredCanon, len(first))
	for k, pc := range first {
		if h, ok := head[pc.Canonical]; ok {
			to := second[h]
			pc = PredCanon{Canonical: "2:" + to.Canonical, SingleValued: to.SingleValued,
				Inverse: pc.Inverse != (first[h].Inverse != to.Inverse)}
		}
		out[k] = pc
	}
	return out
}
