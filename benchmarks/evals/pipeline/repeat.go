// What an evaluation measures only of a backend that asks a model: how much fresh answers change the ontology,
// estimated from every combination of the readings already paid for, and a stronger model's view of the evidence.

package pipeline

import (
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// fresh is a backend whose model answers afresh for a new salt. A backend without a model is as it was.
func (h *Harness) fresh(salt string) extraction.Backend {
	be := h.Backend()
	if r, ok := be.(extraction.Repeater); ok && salt != "" {
		return h.unusable.Watch(r.Again(salt))
	}
	return be
}

// labelSets are the class and edge sets of a schema.
type labelSets struct{ classes, edges map[string]bool }

// resampler compares the schemas of disjoint subsets of the same readings.
type resampler struct {
	views []*extraction.Discovery
	cache map[string]labelSets
}

// ResampleStability is the mean class and edge Jaccard between the consensus schemas of two disjoint k-subsets of the
// readings: many more pairs of runs than were paid for, without another model call.
func ResampleStability(views []*extraction.Discovery, k, pairs, seed int) M {
	r := &resampler{views: views, cache: map[string]labelSets{}}
	out := M{"readings": len(views), "k": k}
	maps.Copy(out, r.at(k, pairs, seed))
	byK := M{}
	for size := 2; size <= len(views)/2; size++ {
		if size != k {
			byK[strconv.Itoa(size)] = r.at(size, pairs, seed)
		}
	}
	out["by_k"] = byK
	return out
}

// schema is the schema a subset of the readings agrees on.
func (r *resampler) schema(idx []int) labelSets {
	var key strings.Builder
	vs := make([]*extraction.Discovery, len(idx))
	for i, x := range idx {
		key.WriteString(strconv.Itoa(x) + ",")
		vs[i] = r.views[x]
	}
	s, ok := r.cache[key.String()]
	if !ok {
		s.classes, s.edges = classKeys(extraction.SchemaOfViews(vs, extraction.DefaultParams()))
		r.cache[key.String()] = s
	}
	return s
}

// at compares pairs of disjoint subsets of one size, a seeded sample when there are more than pairs.
func (r *resampler) at(size, pairs, seed int) M {
	combos := combinations(len(r.views), size)
	var ps [][2][]int
	for i, a := range combos {
		for _, b := range combos[i+1:] {
			if disjoint(a, b) {
				ps = append(ps, [2][]int{a, b})
			}
		}
	}
	if len(ps) > pairs {
		ps = seeded.Sample(seeded.New(uint64(seed)), ps, pairs)
	}
	if len(ps) == 0 {
		return M{"pairs": 0}
	}
	var cj, ej []float64
	for _, p := range ps {
		a, b := r.schema(p[0]), r.schema(p[1])
		cj = append(cj, metrics.Jaccard(a.classes, b.classes))
		ej = append(ej, metrics.Jaccard(a.edges, b.edges))
	}
	sort.Float64s(ej)
	n := len(ej)
	return M{"pairs": n, "class_jaccard": basic.Round(metrics.Mean(cj), 4),
		"edge_jaccard": basic.Round(metrics.Mean(ej), 4),
		"edge_p10":     basic.Round(ej[n/10], 4), "edge_p90": basic.Round(ej[9*n/10], 4),
		"edge_min": basic.Round(ej[0], 4)}
}

// combinations lists the k-subsets of 0..n-1 in lexicographic order.
func combinations(n, k int) [][]int {
	var out [][]int
	var walk func(from int, cur []int)
	walk = func(from int, cur []int) {
		if len(cur) == k {
			out = append(out, append([]int{}, cur...))
			return
		}
		for i := from; i < n; i++ {
			walk(i+1, append(cur, i))
		}
	}
	walk(0, nil)
	return out
}

// disjoint tells whether two subsets share no reading.
func disjoint(a, b []int) bool {
	in := map[int]bool{}
	for _, x := range a {
		in[x] = true
	}
	for _, x := range b {
		if in[x] {
			return false
		}
	}
	return true
}

// judged is one fact as the judge reads it.
type judged struct {
	fact *extraction.RawFact
	ev   store.Row
}

// judgedFact is a stored fact by names with its first evidence, nil when any of it is missing.
func (w *World) judgedFact(o *registry.Ontology, names map[string]string, a store.Row) (*judged, error) {
	ev, err := w.K.EvidenceFor(w.Ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	s, known := names[store.Str(a, "subject_id")]
	p := o.Properties[store.Str(a, "property_id")]
	if len(ev) == 0 || !known || p == nil {
		return nil, nil
	}
	f := &extraction.RawFact{Subject: s, Predicate: p.Label, Status: store.Str(a, "assertion_status")}
	if obj, ok := names[store.Str(a, "object_id")]; ok {
		f.Object, f.HasObject = obj, true
	} else {
		f.Value, f.HasValue = store.Str(a, "value_norm"), true
	}
	return &judged{fact: f, ev: ev[0]}, nil
}

// judgeSample is tier 4 without gold: a stronger model reads each cited span alone and says whether it entails the
// fact.
func (h *Harness) judgeSample(w *World, o *registry.Ontology, j extraction.Judge, cfg Config) (M, error) {
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	var own []store.Row
	for _, a := range live {
		if store.Str(a, "origin") == "agent" {
			own = append(own, a)
		}
	}
	seeded.Shuffle(seeded.New(uint64(cfg.Seed)), own)
	ents, err := w.rows(knowledge.Entities, nil)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, e := range ents {
		names[store.Str(e, "id")] = store.Str(e, "name")
	}
	n, right, refused := 0, 0, []any{}
	for _, a := range own[:min(cfg.JudgeN, len(own))] {
		x, err := w.judgedFact(o, names, a)
		if err != nil {
			return nil, err
		}
		if x == nil {
			continue
		}
		quote, about := store.Str(x.ev, "quote"), store.Str(x.ev, "context")
		ok, why, err := j.JudgeEntailment(h.Ctx, x.fact, extraction.EvidenceText(quote, about))
		if err != nil {
			return nil, err
		}
		n++
		if ok {
			right++
		} else if len(refused) < 20 {
			said := x.fact.Object + x.fact.Value
			refused = append(refused, M{"fact": []string{x.fact.Subject, x.fact.Predicate, said, x.fact.Status},
				"span": quote, "context": about, "entailed": false, "reason": why})
		}
	}
	out := M{"n": n, "provenance_precision_judged": nil, "judge_model": j.JudgeModel(), "not_entailed": refused}
	if n > 0 {
		out["provenance_precision_judged"] = basic.Round(float64(right)/float64(n), 4)
	}
	return out, nil
}
