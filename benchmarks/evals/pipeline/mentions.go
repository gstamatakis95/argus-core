// Mentions, entity resolution and entity linking over the evaluated documents (the rest of instance_metrics).

package pipeline

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// spanKey names a mention by document and span.
func spanKey(m *Mention) string {
	return fmt.Sprintf("%s|%d|%d", m.Doc, m.Start, m.End)
}

// evalMentions are the evaluation documents' stored ids, in order, and their gold mentions without pronouns.
func evalMentions(loc *LocatedSet, evalDocs []string) (map[string]bool, []string, []*Mention) {
	evalIDs := map[string]bool{}
	var docOrder []string
	var gm []*Mention
	for _, gid := range evalDocs {
		evalIDs[loc.By[gid].DocID] = true
		docOrder = append(docOrder, loc.By[gid].DocID)
		for _, m := range loc.By[gid].Mentions {
			if m.Kind != "pronoun" {
				gm = append(gm, m)
			}
		}
	}
	return evalIDs, docOrder, gm
}

// mentionScores are strict and relaxed typed and untyped mention scores.
func mentionScores(o *registry.Ontology, g *Gold, cm map[string]string, pm, gm []*Mention,
	evPairs []MentionPair) M {
	gkey := map[string]*Mention{}
	for _, m := range gm {
		gkey[spanKey(m)] = m
	}
	strict := 0
	for _, p := range pm {
		if gx, ok := gkey[spanKey(p)]; ok {
			if c, has := cm[o.Resolve(p.Class)]; has && c == g.Entities[gx.Entity].Cls {
				strict++
			}
		}
	}
	relaxed := 0
	starts := map[string]bool{}
	for _, mp := range evPairs {
		if gc, ok := cm[o.Resolve(mp.P.Class)]; ok && g.IsA(g.Entities[mp.G.Entity].Cls, gc) {
			relaxed++
		}
		starts[fmt.Sprintf("%s|%d", mp.G.Doc, mp.G.Start)] = true
	}
	np, ng := float64(len(pm)), float64(len(gm))
	return M{"strict_typed": metrics.PRF(float64(strict), np, ng),
		"relaxed_typed":   metrics.PRF(float64(relaxed), np, ng),
		"relaxed_untyped": metrics.PRF(float64(len(starts)), np, ng)}
}

// mentionMetrics adds mentions, entity_resolution and (with the before state) entity_linking to out.
func mentionMetrics(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, evalDocs []string,
	out M, knownBefore map[string]bool, linkBefore map[string]string) error {
	evalIDs, docOrder, gm := evalMentions(loc, evalDocs)
	pm, err := w.predMentions(docOrder)
	if err != nil {
		return err
	}
	var evPairs []MentionPair
	for _, mp := range ls.pairs {
		if evalIDs[mp.P.Doc] && mp.G.Kind != "pronoun" {
			evPairs = append(evPairs, mp)
		}
	}
	out["mentions"] = mentionScores(o, g, classMap(ls.al), pm, gm, evPairs)
	goldCl, order := map[string]string{}, []string{}
	for _, m := range gm {
		k := spanKey(m)
		if _, ok := goldCl[k]; !ok {
			order = append(order, k)
		}
		goldCl[k] = m.Entity
	}
	predCl := map[string]string{}
	for _, mp := range evPairs {
		predCl[spanKey(mp.G)] = mp.P.Entity
	}
	er := metrics.CoNLL(predCl, goldCl, order)
	falseMerges(g, ls, er)
	out["entity_resolution"] = er
	if knownBefore != nil && linkBefore != nil {
		out["entity_linking"] = linking(gm, evPairs, knownBefore, linkBefore)
	}
	return nil
}

// falseMerges is the share of predicted high-stakes entities that merge several gold ones.
func falseMerges(g *Gold, ls *linkState, er M) {
	var hs []string
	for _, c := range g.Data.Ontology.Classes {
		if c.HighStakes != nil && *c.HighStakes {
			hs = append(hs, c.ID)
		}
	}
	spread := map[string]map[string]bool{}
	for _, mp := range ls.pairs {
		cls := g.Entities[mp.G.Entity].Cls
		for _, h := range hs {
			if g.IsA(cls, h) {
				if spread[mp.P.Entity] == nil {
					spread[mp.P.Entity] = map[string]bool{}
				}
				spread[mp.P.Entity][mp.G.Entity] = true
				break
			}
		}
	}
	bad := 0
	for _, s := range spread {
		if len(s) > 1 {
			bad++
		}
	}
	er["false_merge_rate_high_stakes"] = ratio(bad, len(spread))
	er["high_stakes_entities"] = len(spread)
}

// linking scores linking new mentions against the knowledge base as it was before the evaluated documents.
func linking(gm []*Mention, evPairs []MentionPair, knownBefore map[string]bool, linkBefore map[string]string) M {
	goldKnown := map[string]bool{}
	for _, v := range linkBefore {
		goldKnown[v] = true
	}
	matched := map[string]string{}
	for _, mp := range evPairs {
		matched[spanKey(mp.G)] = mp.P.Entity
	}
	var itp, ip, ig, ntp, nnp, nng int
	for _, m := range gm {
		pe, ok := matched[spanKey(m)]
		in := goldKnown[m.Entity]
		ig += basic.Bit(in)
		nng += basic.Bit(!in)
		if !ok {
			continue
		}
		if knownBefore[pe] {
			ip++
			lb, has := linkBefore[pe]
			itp += basic.Bit(in && has && lb == m.Entity)
		} else {
			nnp++
			ntp += basic.Bit(!in)
		}
	}
	return M{"inkb": metrics.PRF(float64(itp), float64(ip), float64(ig)),
		"nil": metrics.PRF(float64(ntp), float64(nnp), float64(nng))}
}
