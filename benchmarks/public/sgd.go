// Schema-Guided Dialogue (Rastogi et al., AAAI 2020): task-oriented dialogues with a gold slot schema per service.
// Licence: CC BY-SA 4.0. Used for slot schema induction: discovery over one service's dialogues with every
// proposal applied unreviewed, then population, and the induced classes and properties aligned to gold slots by
// their values (a slot is correct when at least half its values belong to the gold slot it maps to).

package public

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// sgd locations and licence.
const (
	sgdBase = "https://raw.githubusercontent.com/google-research-datasets/dstc8-schema-guided-dialogue/master"
	// SGDLicense is the dataset's licence.
	SGDLicense = "CC BY-SA 4.0"
)

// sgdService is one single-service dialogue file of a split.
type sgdService struct{ name, split, file string }

// sgdServices are the services of each split.
var sgdServices = map[string][]sgdService{
	"dev":  {{"Restaurants_2", "dev", "001"}},
	"test": {{"Hotels_4", "test", "001"}, {"Buses_3", "test", "004"}, {"Homes_2", "test", "007"}},
}

// SlotGold is a service's gold: per slot (in the order first seen), the values per dialogue.
type SlotGold struct {
	Slots []string
	By    map[string]map[string][]string
}

// SGDService is one service's sampled dialogues and gold.
type SGDService struct {
	Name         string
	Docs         []M
	Gold         SlotGold
	Descriptions map[string]string
}

// sgdDialogue is one dialogue of the dataset.
type sgdDialogue struct {
	DialogueID string   `json:"dialogue_id"`
	Services   []string `json:"services"`
	Turns      []struct {
		Speaker   string `json:"speaker"`
		Utterance string `json:"utterance"`
		Frames    []struct {
			Actions []struct {
				Act             string   `json:"act"`
				Slot            string   `json:"slot"`
				Values          []string `json:"values"`
				CanonicalValues []string `json:"canonical_values"`
			} `json:"actions"`
			State struct {
				SlotValues map[string][]string `json:"slot_values"`
			} `json:"state"`
		} `json:"frames"`
	} `json:"turns"`
}

// slotAcc gathers slot values in the order the slots are first seen.
type slotAcc struct {
	order []string
	by    map[string]map[string]map[string]bool
}

// add records values of a slot in a dialogue.
func (a *slotAcc) add(slot, did string, vals []string) {
	if a.by[slot] == nil {
		a.by[slot] = map[string]map[string]bool{}
		a.order = append(a.order, slot)
	}
	if a.by[slot][did] == nil {
		a.by[slot][did] = map[string]bool{}
	}
	for _, v := range vals {
		if v != "" {
			a.by[slot][did][v] = true
		}
	}
}

// gold keeps the slots with a value.
func (a *slotAcc) gold() SlotGold {
	g := SlotGold{By: map[string]map[string][]string{}}
	for _, s := range a.order {
		by := map[string][]string{}
		for d, vs := range a.by[s] {
			if len(vs) > 0 {
				by[d] = basic.SortedKeys(vs)
			}
		}
		if len(by) > 0 {
			g.Slots = append(g.Slots, s)
			g.By[s] = by
		}
	}
	return g
}

// sgdDoc is one dialogue as a transcript, with its gold slot values recorded.
func sgdDoc(d sgdDialogue, acc *slotAcc) M {
	did := "sgd-" + d.DialogueID
	var turns []any
	for _, t := range d.Turns {
		sp := "Agent"
		if t.Speaker == "USER" {
			sp = "Customer"
		}
		turns = append(turns, M{"speaker": sp, "text": t.Utterance})
		for _, fr := range t.Frames {
			for _, a := range fr.Actions {
				if a.Slot != "" && a.Slot != "intent" && a.Slot != "count" && a.Act != "REQUEST" {
					acc.add(a.Slot, did, append(append([]string{}, a.Values...), a.CanonicalValues...))
				}
			}
			for _, slot := range basic.SortedKeys(fr.State.SlotValues) {
				acc.add(slot, did, fr.State.SlotValues[slot])
			}
		}
	}
	return M{"id": did, "title": "Call " + d.DialogueID, "turns": turns}
}

// LoadSGD reads each service's sample of a split.
func LoadSGD(ctx context.Context, split string, n, seed int) ([]SGDService, error) {
	var out []SGDService
	for _, sv := range sgdServices[split] {
		var data []sgdDialogue
		url := fmt.Sprintf("%s/%s/dialogues_%s.json", sgdBase, sv.split, sv.file)
		if err := fetchJSON(ctx, fmt.Sprintf("sgd/%s_dialogues_%s.json", sv.split, sv.file), url,
			&data); err != nil {
			return nil, err
		}
		var schema []struct {
			ServiceName string `json:"service_name"`
			Slots       []struct{ Name, Description string }
		}
		if err := fetchJSON(ctx, "sgd/"+sv.split+"_schema.json", sgdBase+"/"+sv.split+"/schema.json",
			&schema); err != nil {
			return nil, err
		}
		var single []sgdDialogue
		for _, d := range data {
			if len(d.Services) == 1 && d.Services[0] == sv.name {
				single = append(single, d)
			}
		}
		acc := &slotAcc{by: map[string]map[string]map[string]bool{}}
		s := SGDService{Name: sv.name, Descriptions: map[string]string{}}
		for _, d := range StableSample(single, n, seed, func(d sgdDialogue) string { return d.DialogueID }) {
			s.Docs = append(s.Docs, sgdDoc(d, acc))
		}
		s.Gold = acc.gold()
		for _, sc := range schema {
			if sc.ServiceName == sv.name {
				for _, sl := range sc.Slots {
					s.Descriptions[sl.Name] = sl.Description
				}
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Slot is one induced slot: a discovered property (its values per dialogue) or a discovered class (its
// instances).
type Slot struct {
	Name   string                `json:"-"`
	Kind   string                `json:"kind"`
	Values map[string][][]string `json:"values"`
}

// Induced is what the pipeline induced over one service.
type Induced struct {
	Slots    []*Slot
	Ontology M
	Runs     M
}

// SlotMap is the induced slots by name.
func (in *Induced) SlotMap() M {
	out := M{}
	for _, s := range in.Slots {
		out[s.Name] = s
	}
	return out
}

// sgdWorld is one service's world with the external dialogue id of every document.
type sgdWorld struct {
	w   *pipeline.World
	ids map[string]string
}

// docOf is the dialogue id of a document.
func (s *sgdWorld) docOf(id string) string {
	if d, ok := s.ids[id]; ok {
		return d
	}
	return id
}

// Induce runs discovery, accepts everything, then population over one service's dialogues, and returns the
// induced slots with their values.
func Induce(ctx context.Context, env *pipeline.Env, be extraction.Backend, docs []M) (*Induced, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	sw := &sgdWorld{w: w, ids: map[string]string{}}
	var ids []string
	for _, d := range docs {
		id, err := ingestTranscript(w, d)
		if err != nil {
			return nil, err
		}
		sw.ids[id] = d["id"].(string)
		ids = append(ids, id)
	}
	disc, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := w.AcceptAll(disc, "benchmark:auto-accept"); err != nil {
		return nil, err
	}
	pop, err := populateIfSchema(w, be, disc, ids)
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	slots, err := sw.slots(o)
	if err != nil {
		return nil, err
	}
	return &Induced{Slots: slots, Ontology: ontologyView(o),
		Runs: M{"discovery": M{"changeset_id": disc.ChangesetID, "stats": disc.Stats}, "population": pop}}, nil
}

// populateIfSchema runs population when discovery proposed a schema. With none there is nothing to fill.
func populateIfSchema(w *pipeline.World, be extraction.Backend, disc *extraction.Result, ids []string) (M, error) {
	if disc == nil || disc.ChangesetID == "" {
		return M{"skipped": "discovery proposed no schema"}, nil
	}
	p := extraction.DefaultPopParams()
	p.AuditRate, p.AuditRateCold = 0, 0
	return w.Populate(be, p, ids)
}

// ingestTranscript ingests one dialogue.
func ingestTranscript(w *pipeline.World, d M) (string, error) {
	b, err := jsonText(d)
	if err != nil {
		return "", err
	}
	return w.Ing.Content(w.Ctx, b, "transcript_json", d["id"].(string), "", nil)
}

// slots reads the induced properties (from live facts, per cited dialogue) and classes (from mentions).
func (s *sgdWorld) slots(o *registry.Ontology) ([]*Slot, error) {
	evDoc, err := s.evidenceDocs()
	if err != nil {
		return nil, err
	}
	ents, err := entityMap(s.w)
	if err != nil {
		return nil, err
	}
	facts, err := s.w.Assertions()
	if err != nil {
		return nil, err
	}
	byName := map[string]*Slot{}
	var out []*Slot
	for _, a := range facts {
		p, vals, ok := factValues(o, a, ents)
		if !ok {
			continue
		}
		name := "property: " + classLabel(o, p.Domain) + " / " + p.Label
		sl := byName[name]
		if sl == nil {
			sl = &Slot{Name: name, Kind: "property", Values: map[string][][]string{}}
			byName[name] = sl
			out = append(out, sl)
		}
		for _, d := range evDoc[store.Str(a, "id")] {
			sl.Values[d] = append(sl.Values[d], vals)
		}
	}
	classes, err := s.classSlots(o, ents)
	return append(out, classes...), err
}

// factValues is a live, not negated fact's property and its object's names or values.
func factValues(o *registry.Ontology, a store.Row, ents map[string]store.Row) (*registry.PropertyDef, []string,
	bool) {
	st := store.Str(a, "status")
	if st == "rejected" || st == "retracted" || store.Str(a, "assertion_status") == "negated" {
		return nil, nil, false
	}
	pid := store.Str(a, "property_id")
	if r := o.Resolve(pid); r != "" {
		pid = r
	}
	p := o.Properties[pid]
	if p == nil {
		return nil, nil, false
	}
	if oid := store.Str(a, "object_id"); oid != "" {
		if e, ok := ents[oid]; ok {
			return p, names(e), true
		}
		return p, nil, true
	}
	var vals []string
	for _, x := range []any{a["value"], a["value_norm"]} {
		if filled(x) {
			vals = append(vals, loose.Show(x))
		}
	}
	return p, vals, true
}

// classLabel is a class's label, or the id when it is not a class.
func classLabel(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// evidenceDocs are the dialogues each fact cites, in the order cited.
func (s *sgdWorld) evidenceDocs() (map[string][]string, error) {
	ev, err := s.w.K.Store().Rows(s.w.Ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion"),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	seen := map[[2]string]bool{}
	for _, e := range ev {
		k := [2]string{store.Str(e, "target_id"), s.docOf(store.Str(e, "doc_id"))}
		if !seen[k] {
			seen[k] = true
			out[k[0]] = append(out[k[0]], k[1])
		}
	}
	return out, nil
}

// classSlots are the classes with the entities mentioned as their instances, per dialogue.
func (s *sgdWorld) classSlots(o *registry.Ontology, ents map[string]store.Row) ([]*Slot, error) {
	men, err := s.w.K.Store().Rows(s.w.Ctx, knowledge.Mentions, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	by := map[string]map[string]map[string]bool{}
	var order []string
	for _, m := range men {
		e, ok := ents[store.Str(m, "entity_id")]
		c, isClass := o.Classes[store.Str(e, "class_id")]
		if !ok || !isClass {
			continue
		}
		if by[c.Label] == nil {
			by[c.Label] = map[string]map[string]bool{}
			order = append(order, c.Label)
		}
		d := s.docOf(store.Str(m, "doc_id"))
		if by[c.Label][d] == nil {
			by[c.Label][d] = map[string]bool{}
		}
		by[c.Label][d][store.Str(e, "name")] = true
	}
	var out []*Slot
	for _, cls := range order {
		sl := &Slot{Name: "class: " + cls, Kind: "class", Values: map[string][][]string{}}
		for d, ns := range by[cls] {
			for _, n := range basic.SortedKeys(ns) {
				sl.Values[d] = append(sl.Values[d], []string{n})
			}
		}
		out = append(out, sl)
	}
	return out, nil
}

// ontologyView is the induced ontology's active classes and properties by label.
func ontologyView(o *registry.Ontology) M {
	var classes, props []any
	for _, c := range o.ActiveClasses() {
		var parent any
		if c.Parent != nil {
			parent = classLabel(o, *c.Parent)
		}
		classes = append(classes, M{"label": c.Label, "parent": parent})
	}
	for _, p := range o.ActiveProperties("") {
		props = append(props, M{"label": p.Label, "kind": p.Kind, "domain": classLabel(o, p.Domain),
			"range": classLabel(o, p.Range)})
	}
	return M{"classes": classes, "properties": props}
}

// valueHit says whether a name is one of the gold values: exactly, or (for a property value) containing it or
// contained in it when both are at least three characters.
func valueHit(ns, gold []string, exact bool) bool {
	for _, n := range ns {
		k := NK(n)
		if k == "" {
			continue
		}
		for _, g := range gold {
			v := NK(g)
			if k == v || (!exact && len(k) >= 3 && len(v) >= 3 && (strings.Contains(v, k) || strings.Contains(k, v))) {
				return true
			}
		}
	}
	return false
}

// slotMapping is where an induced slot maps.
type slotMapping struct {
	Gold          any `json:"gold"`
	BestCandidate any `json:"best_candidate"`
	Values        int `json:"values"`
	Matched       int `json:"matched"`
}

// mapSlot maps one induced slot to the gold slot most of its values belong to.
func mapSlot(s *Slot, gold SlotGold) (slotMapping, int) {
	total := 0
	for _, vs := range s.Values {
		total += len(vs)
	}
	hits := map[string]int{}
	var first []string
	for _, d := range basic.SortedKeys(s.Values) {
		for _, ns := range s.Values[d] {
			for _, g := range gold.Slots {
				if vals, ok := gold.By[g][d]; ok && valueHit(ns, vals, s.Kind == "class") {
					if hits[g] == 0 {
						first = append(first, g)
					}
					hits[g]++
				}
			}
		}
	}
	m := slotMapping{Values: total}
	for _, g := range first {
		if hits[g] > m.Matched {
			m.BestCandidate, m.Matched = g, hits[g]
		}
	}
	if total > 0 && float64(m.Matched)/float64(total) >= 0.5 {
		m.Gold = m.BestCandidate
	}
	return m, total
}

// valueScores are value precision and recall through the mapping.
func valueScores(in *Induced, gold SlotGold, correct map[string]string) (float64, float64) {
	var found, nGold, nPred, tpPred float64
	for _, g := range gold.Slots {
		for d, vals := range gold.By[g] {
			nGold++
			found += metrics.Float(anyMapped(in, correct, g, d, vals))
		}
	}
	for _, s := range in.Slots {
		g, ok := correct[s.Name]
		if !ok {
			continue
		}
		for d, vs := range s.Values {
			for _, ns := range vs {
				nPred++
				vals, ok := gold.By[g][d]
				tpPred += metrics.Float(ok && valueHit(ns, vals, false))
			}
		}
	}
	return metrics.Div(tpPred, nPred), metrics.Div(found, nGold)
}

// anyMapped says whether a slot mapped to gold slot g has a matching value in dialogue d.
func anyMapped(in *Induced, correct map[string]string, g, d string, vals []string) bool {
	for _, s := range in.Slots {
		if correct[s.Name] != g {
			continue
		}
		for _, ns := range s.Values[d] {
			if valueHit(ns, vals, false) {
				return true
			}
		}
	}
	return false
}

// ScoreSGD scores slot schema induction: slot P, R and F1, and value P, R and F1 through the mapping. A slot seen
// fewer than minValues times is not a schema element.
func ScoreSGD(in *Induced, gold SlotGold, minValues int) M {
	mapping := M{}
	correct := map[string]string{}
	covered := map[string]bool{}
	for _, s := range in.Slots {
		m, total := mapSlot(s, gold)
		if total < minValues {
			continue
		}
		mapping[s.Name] = m
		if g, ok := m.Gold.(string); ok {
			correct[s.Name], covered[g] = g, true
		}
	}
	slot := metrics.PRF(float64(len(correct)), float64(len(mapping)), float64(len(gold.Slots)))
	r := basic.Round(metrics.Div(float64(len(covered)), float64(len(gold.Slots))), 4)
	p, _ := slot["p"].(float64)
	vp, vr := valueScores(in, gold, correct)
	var missed []string
	for _, g := range gold.Slots {
		if !covered[g] {
			missed = append(missed, g)
		}
	}
	sort.Strings(missed)
	return M{"slot": M{"p": p, "r": r, "f1": basic.Round(metrics.HMean(p, r), 4), "induced": len(mapping),
		"correct": len(correct), "gold": len(gold.Slots), "gold_covered": len(covered)},
		"value": M{"p": basic.Round(vp, 4), "r": basic.Round(vr, 4),
			"f1": basic.Round(metrics.HMean(vp, vr), 4)},
		"mapping": mapping, "gold_missed": missed}
}
