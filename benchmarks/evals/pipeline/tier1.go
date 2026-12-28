// Tier 1, the schema (harness.schema_metrics): strict, fuzzy and continuous F1 per kind, typed F1 for
// properties, the taxonomy metrics and the structure of the predicted schema.

package pipeline

import (
	"math"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// M is a JSON object.
type M = map[string]any

// classMap is the class alignment as predicted id to gold id.
func classMap(al *Alignment) map[string]string {
	out := map[string]string{}
	for p, m := range al.Pairs["class"] {
		out[p] = m.Gold
	}
	return out
}

// schemaMetrics scores the predicted schema against the gold one.
func schemaMetrics(o *registry.Ontology, g *Gold, ls *linkState, emb *embedCache) M {
	out := M{}
	cm := classMap(ls.al)
	for _, kind := range []string{"class", "relation", "attribute"} {
		out[kind] = kindMetrics(kind, ls, cm)
	}
	pp := metrics.Parents{}
	for _, c := range o.ActiveClasses() {
		pp[c.ID] = basic.Deref(c.Parent)
	}
	tax := metrics.TaxonomicF1(pp, g.Parent, cm)
	recall, _ := out["class"].(M)["fuzzy"].(M)["r"].(float64)
	ps, gs := metrics.Shape(pp), metrics.Shape(g.Parent)
	t := M{"tp": tax["tp"], "tr": tax["tr"], "tf": tax["tf"],
		"tf_prime":       metrics.Round(metrics.HMean(tax["tf"].(float64), recall), 4),
		"edge":           metrics.EdgeF1(pp, g.Parent, cm),
		"motif_distance": metrics.MotifDistance(pp, g.Parent), "pred_shape": ps, "gold_shape": gs}
	t["depth_error"] = metrics.Round(math.Abs(ps["mean_depth"].(float64)-gs["mean_depth"].(float64)), 3)
	t["branching_error"] = metrics.Round(math.Abs(ps["mean_branching"].(float64)-gs["mean_branching"].(float64)), 3)
	out["taxonomy"] = t
	out["structure"] = structure(o, ls, cm, emb)
	return out
}

// kindMetrics scores one kind of element.
func kindMetrics(kind string, ls *linkState, cm map[string]string) M {
	pred, gl := ls.el["pred_"+kind], ls.el["gold_"+kind]
	fuzzy := ls.al.Pairs[kind]
	strict := strictMatch(pred, gl)
	np, ng := float64(len(pred)), float64(len(gl))
	cont := 0.0
	for _, p := range ls.al.order[kind] {
		cont += fuzzy[p].Sim
	}
	out := M{"strict": metrics.PRF(float64(len(strict)), np, ng), "fuzzy": metrics.PRF(float64(len(fuzzy)), np, ng),
		"continuous": metrics.PRF(metrics.Round(cont, 4), np, ng)}
	gby := map[string]*Element{}
	for _, x := range gl {
		gby[x.ID] = x
	}
	if kind != "class" {
		typed, inv := typedMatches(kind, pred, fuzzy, gby, cm)
		out["typed"] = metrics.PRF(float64(typed), np, ng)
		out["inverse_matched"] = inv
	}
	ok := 0
	for _, p := range pred {
		if m, has := fuzzy[p.ID]; has && textutil.NormLabel(p.Label) == textutil.NormLabel(gby[m.Gold].Label) {
			ok++
		}
	}
	out["label_exact_on_matched"] = nil
	if len(fuzzy) > 0 {
		out["label_exact_on_matched"] = metrics.Round(float64(ok)/float64(len(fuzzy)), 4)
	}
	return out
}

// typedMatches counts matched properties whose domain and range also align, and the inverse matches.
func typedMatches(kind string, pred []*Element, fuzzy map[string]Match, gby map[string]*Element,
	cm map[string]string) (int, int) {
	typed, inv := 0, 0
	for _, p := range pred {
		m, ok := fuzzy[p.ID]
		if !ok {
			continue
		}
		dom, rng := p.Domain, p.Range
		if m.Inverse {
			dom, rng = p.Range, p.Domain
		}
		gx := gby[m.Gold]
		okDom := cm[dom] == gx.Domain && cmHas(cm, dom)
		okRng := p.Range == gx.Range || (isStrEnum(p.Range) && isStrEnum(gx.Range))
		if kind == "relation" {
			okRng = cm[rng] == gx.Range && cmHas(cm, rng)
		}
		if okDom && okRng {
			typed++
		}
	}
	for _, m := range fuzzy {
		if m.Inverse {
			inv++
		}
	}
	return typed, inv
}

// cmHas tells whether a class is aligned. One that is not equals no gold class.
func cmHas(cm map[string]string, id string) bool {
	_, ok := cm[id]
	return ok
}

// isStrEnum tells string or enum.
func isStrEnum(s string) bool {
	return s == "string" || s == "enum"
}

// synonymHits counts the gold aliases of matched classes that the predicted class also has.
func synonymHits(pcs, gcs []*Element, cm map[string]string) (int, int) {
	gal := map[string]map[string]bool{}
	for _, x := range gcs {
		gal[x.ID] = map[string]bool{}
		for _, al := range x.Aliases {
			gal[x.ID][textutil.NormLabel(al)] = true
		}
	}
	hit, all := 0, 0
	for _, p := range pcs {
		gid, ok := cm[p.ID]
		if !ok {
			continue
		}
		have := map[string]bool{textutil.NormLabel(p.Label): true}
		for _, a := range p.Aliases {
			have[textutil.NormLabel(a)] = true
		}
		all += len(gal[gid])
		for a := range gal[gid] {
			if have[a] {
				hit++
			}
		}
	}
	return hit, all
}

// orphansOf counts the classes without a parent, a child or an instance.
func orphansOf(o *registry.Ontology, pcs []*Element) int {
	kids := map[string]bool{}
	for _, c := range o.ActiveClasses() {
		if c.Parent != nil && *c.Parent != "" {
			kids[*c.Parent] = true
		}
	}
	orphans := 0
	for _, c := range pcs {
		if c.Parent == "" && !kids[c.ID] && len(c.Ext) == 0 {
			orphans++
		}
	}
	return orphans
}

// structure is the orphan rate, redundant pairs, synonym recall and undefined properties.
func structure(o *registry.Ontology, ls *linkState, cm map[string]string, emb *embedCache) M {
	pcs := ls.el["pred_class"]
	orphans := orphansOf(o, pcs)
	red := 0
	for i, a := range pcs {
		for _, b := range pcs[i+1:] {
			if textutil.Cosine(emb.embed(a.Label), emb.embed(b.Label)) >= 0.9 {
				red++
			}
		}
	}
	hit, all := synonymHits(pcs, ls.el["gold_class"], cm)
	noDef := 0
	for _, p := range o.ActiveProperties("") {
		if p.Definition == "" {
			noDef++
		}
	}
	out := M{"orphan_rate": 0.0, "redundant_pairs": red, "multi_parent_rate": 0.0, "synonym_recall": nil,
		"properties_without_definition": noDef}
	if len(pcs) > 0 {
		out["orphan_rate"] = metrics.Round(float64(orphans)/float64(len(pcs)), 4)
	}
	if all > 0 {
		out["synonym_recall"] = metrics.Round(float64(hit)/float64(all), 4)
	}
	return out
}
