// The oracle's schema review (reviewer_sim._oracle_map and review_schema): which gold element each proposed label
// stands for, taken from a scratch end-to-end run, and every op of a proposed change set decided the way a
// reviewer holding the gold ontology would, with what the proposal missed added by hand.

package pipeline

import (
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// reviewer is the oracle's name.
const reviewer = "oracle"

// weights are the tier 5 cost of each kind of correction.
var weights = review.CorrectionCost

// omapKey is a kind and a normalised label.
type omapKey struct{ kind, label string }

// omapVal is the gold element and whether it matched backwards.
type omapVal struct {
	gold string
	inv  bool
}

// oracleMap aligns a scratch run on documents and keys the alignment by label.
func (h *Harness) oracleMap(g *Gold, cfg Config, docs []*gold.Document) (map[omapKey]omapVal, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	loc, err := ingestGold(w, g, docs)
	if err != nil {
		return nil, err
	}
	ids := docIDs(loc, docs)
	be := h.Backend()
	r, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := accept(w, r, "scratch"); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, newEmbedCache())
	if err != nil {
		return nil, err
	}
	out := map[omapKey]omapVal{}
	for _, kind := range []string{"class", "relation", "attribute"} {
		for _, pid := range ls.al.order[kind] {
			m := ls.al.Pairs[kind][pid]
			if l, ok := labelOf(o, pid); ok {
				out[omapKey{kind, textutil.NormLabel(l)}] = omapVal{m.Gold, m.Inverse}
			}
		}
	}
	return out, nil
}

// labelOf is an element's label.
func labelOf(o *registry.Ontology, id string) (string, bool) {
	if c, ok := o.Classes[id]; ok {
		return c.Label, true
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label, true
	}
	return "", false
}

// kindOf is class, relation or attribute.
func kindOf(o *registry.Ontology, id string) string {
	if _, ok := o.Classes[id]; ok {
		return "class"
	}
	if p, ok := o.Properties[id]; ok && p.Kind == "object" {
		return "relation"
	}
	return "attribute"
}

// schemaReview is the state of one oracle review of a change set.
type schemaReview struct {
	g          *Gold
	omap       map[omapKey]omapVal
	preview    *registry.Ontology
	predOf     map[string]string
	goldLabels map[string]map[string]string
	gdis       map[[2]string]bool
	kept       map[string]map[string]string
	cost       int
	opsCost    map[string]int
	costOrder  []string
	buckets    map[string][]bool
}

// goldOf is the gold element a preview element stands for.
func (s *schemaReview) goldOf(x string) (string, bool) {
	l, ok := labelOf(s.preview, x)
	if !ok {
		return "", false
	}
	v, ok := s.omap[omapKey{kindOf(s.preview, x), textutil.NormLabel(l)}]
	return v.gold, ok && v.inv
}

// goldID is goldOf without the orientation.
func (s *schemaReview) goldID(x any) string {
	str, _ := x.(string)
	g, _ := s.goldOf(str)
	return g
}

// charge adds the cost of a kind of correction.
func (s *schemaReview) charge(k string) {
	if _, ok := s.opsCost[k]; !ok {
		s.costOrder = append(s.costOrder, k)
	}
	s.opsCost[k]++
	s.cost += weights[k]
}

// reviewSchema decides every op of a proposed change set and adds what it missed.
func reviewSchema(w *World, g *Gold, csID string, omap map[omapKey]omapVal) (M, error) {
	rows, err := w.Reg.St.Rows(w.Ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", csID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	s := &schemaReview{g: g, omap: omap, preview: o.Copy(), predOf: map[string]string{}, gdis: map[[2]string]bool{},
		kept: map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}, opsCost: map[string]int{},
		buckets: map[string][]bool{}}
	for _, r := range rows {
		_, _ = s.preview.Apply(store.Map(r, "op"), "seed")
	}
	s.prepare()
	var decisions []review.OpDecision
	for _, r := range rows {
		d, kinds := s.decide(r)
		decisions = append(decisions, d)
		for _, k := range kinds {
			s.charge(k)
		}
		s.buckets[bucket(store.Float(r, "confidence"))] = append(s.buckets[bucket(store.Float(r, "confidence"))],
			len(kinds) == 0 && d.Action == "accept")
	}
	res, err := w.Rv.DecideChangeset(w.Ctx, w.Reg, csID, decisions, reviewer, false)
	if err != nil {
		return nil, err
	}
	addFailed, err := s.addMissing(w)
	if err != nil {
		return nil, err
	}
	return s.result(w, len(rows), len(res.Failed)+addFailed)
}

// prepare indexes the preview and the gold labels.
func (s *schemaReview) prepare() {
	for _, c := range s.preview.ClassList() {
		if gid := s.goldID(c.ID); gid != "" {
			if _, ok := s.predOf[gid]; !ok {
				s.predOf[gid] = c.ID
			}
		}
	}
	s.goldLabels = map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}
	for _, c := range s.g.Data.Ontology.Classes {
		for _, x := range append([]string{c.Label}, c.Aliases...) {
			s.goldLabels["class"][textutil.NormLabel(x)] = c.ID
		}
	}
	for _, r := range s.g.Data.Ontology.Relations {
		for _, x := range append([]string{r.Label}, r.Aliases...) {
			s.goldLabels["relation"][textutil.NormLabel(strings.TrimLeft(x, "~"))] = r.ID
		}
	}
	for _, a := range s.g.Data.Ontology.Attributes {
		for _, x := range append([]string{a.Label}, a.Aliases...) {
			s.goldLabels["attribute"][textutil.NormLabel(x)] = a.ID
		}
	}
	for _, x := range s.g.Data.Ontology.Disjoint {
		s.gdis[pairOf(x[0], x[1])] = true
	}
}

// pairOf is an unordered pair.
func pairOf(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}
	return [2]string{a, b}
}

// bucket is a confidence band.
func bucket(c float64) string {
	switch {
	case c < 0.5:
		return "<0.5"
	case c < 0.75:
		return "0.5-0.75"
	case c < 0.9:
		return "0.75-0.9"
	}
	return ">=0.9"
}

// decide decides one op and names the corrections it costs.
func (s *schemaReview) decide(r store.Row) (review.OpDecision, []string) {
	op := store.Map(r, "op")
	id := store.Str(r, "id")
	switch registry.Kind(op) {
	case "add_class":
		return s.addClass(id, op)
	case "set_parent":
		return s.setParent(id, op)
	case "add_property":
		return s.addProperty(id, op)
	case "add_alias":
		return s.addAlias(id, op)
	case "set_key", "set_disjoint":
		if !s.holds(op) {
			return reject(id, "other"), []string{"delete"}
		}
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// holds tells whether the gold ontology has the key or the disjoint pair that an op states.
func (s *schemaReview) holds(op registry.Op) bool {
	if registry.Kind(op) == "set_disjoint" {
		a, b := s.goldID(op["a"]), s.goldID(op["b"])
		return a != "" && b != "" && s.gdis[pairOf(a, b)]
	}
	class, a := s.goldID(op["target"]), s.g.Attributes[s.goldID(op["property"])]
	return class != "" && a != nil && a.Key && s.g.IsA(class, a.Domain)
}

// reject is a rejection with a reason.
func reject(id, reason string) review.OpDecision {
	return review.OpDecision{OpID: id, Action: "reject", Reason: reason}
}

// setParent decides a proposed parent.
func (s *schemaReview) setParent(id string, op map[string]any) (review.OpDecision, []string) {
	gid := s.goldID(op["target"])
	want := s.g.Parent[gid]
	if gid == "" {
		return reject(id, "not_relevant"), nil
	}
	if s.goldID(op["parent"]) == want {
		return review.OpDecision{OpID: id, Action: "accept"}, nil
	}
	if p, ok := s.predOf[want]; ok {
		return review.OpDecision{OpID: id, Action: "edit", Op: M{"parent": p}}, []string{"move"}
	}
	return reject(id, "wrong_type"), []string{"move"}
}

// addClass decides a proposed class.
func (s *schemaReview) addClass(id string, op map[string]any) (review.OpDecision, []string) {
	v, ok := s.omap[omapKey{"class", textutil.NormLabel(strOf(op, "label"))}]
	if prev, dup := s.kept["class"][v.gold]; !ok || dup {
		d := review.OpDecision{OpID: id, Action: "reject", Reason: "not_relevant"}
		if ok {
			d.Reason, d.MergeInto = "duplicate", prev
		}
		return d, []string{"delete"}
	}
	s.kept["class"][v.gold] = strOf(op, "id")
	edit := M{}
	var kinds []string
	if textutil.NormLabel(strOf(op, "label")) != textutil.NormLabel(s.g.Classes[v.gold].Label) {
		edit["label"] = s.g.Classes[v.gold].Label
		kinds = append(kinds, "rename")
	}
	if p := strOf(op, "parent"); p != "" {
		want := s.g.Parent[v.gold]
		if s.goldID(p) != want {
			if pp, ok := s.predOf[want]; ok && want != "" {
				edit["parent"] = pp
			} else {
				edit["parent"] = nil
			}
			kinds = append(kinds, "move")
		}
	}
	if len(edit) > 0 {
		return review.OpDecision{OpID: id, Action: "edit", Op: edit}, kinds
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// addProperty decides a proposed property.
func (s *schemaReview) addProperty(id string, op map[string]any) (review.OpDecision, []string) {
	kind := "attribute"
	if strOf(op, "kind") == "object" {
		kind = "relation"
	}
	v, ok := s.omap[omapKey{kind, textutil.NormLabel(strOf(op, "label"))}]
	if _, dup := s.kept[kind][v.gold]; !ok || dup {
		reason := "not_relevant"
		if ok {
			reason = "duplicate"
		}
		return review.OpDecision{OpID: id, Action: "reject", Reason: reason}, []string{"delete"}
	}
	s.kept[kind][v.gold] = strOf(op, "id")
	edit := M{}
	var kinds []string
	var label string
	var aliases []string
	if kind == "relation" {
		label, aliases = s.g.Relations[v.gold].Label, s.g.Relations[v.gold].Aliases
	} else {
		label, aliases = s.g.Attributes[v.gold].Label, s.g.Attributes[v.gold].Aliases
	}
	nl := textutil.NormLabel(strOf(op, "label"))
	if !v.inv && nl != textutil.NormLabel(label) && !normIn(aliases, nl) {
		edit["label"] = label
		kinds = append(kinds, "rename")
	}
	if kind == "relation" {
		kinds = append(kinds, s.relationEdits(op, v, edit)...)
	} else {
		kinds = append(kinds, s.attributeEdits(op, v, edit)...)
	}
	if len(edit) > 0 {
		return review.OpDecision{OpID: id, Action: "edit", Op: edit}, kinds
	}
	return review.OpDecision{OpID: id, Action: "accept"}, kinds
}

// normIn tells whether a normalised label is among aliases.
func normIn(aliases []string, nl string) bool {
	for _, a := range aliases {
		if textutil.NormLabel(a) == nl {
			return true
		}
	}
	return false
}

// relationEdits corrects a relation's domain, range and cardinality.
func (s *schemaReview) relationEdits(op map[string]any, v omapVal, edit M) []string {
	spec := s.g.Relations[v.gold]
	wantD, wantR := spec.Domain, spec.Range
	if v.inv {
		wantD, wantR = spec.Range, spec.Domain
	}
	var kinds []string
	if s.goldID(op["domain"]) != wantD || s.goldID(op["range"]) != wantR {
		pd, okD := s.predOf[wantD]
		pr, okR := s.predOf[wantR]
		if okD && okR {
			edit["domain"], edit["range"] = pd, pr
		}
		kinds = append(kinds, "redomain")
	}
	want := spec.Cardinality
	if v.inv {
		want = "many"
	}
	card := strOf(op, "cardinality")
	if _, ok := op["cardinality"]; !ok {
		card = "many"
	}
	if card != want {
		edit["cardinality"] = want
		kinds = append(kinds, "edit_definition")
	}
	return kinds
}

// attributeEdits corrects an attribute's domain and datatype.
func (s *schemaReview) attributeEdits(op map[string]any, v omapVal, edit M) []string {
	spec := s.g.Attributes[v.gold]
	var kinds []string
	if s.goldID(op["domain"]) != spec.Domain {
		if p, ok := s.predOf[spec.Domain]; ok {
			edit["domain"] = p
		}
		kinds = append(kinds, "redomain")
	}
	rng := strOf(op, "range")
	if (!isStrEnum(rng) || !isStrEnum(spec.Datatype)) && rng != spec.Datatype {
		edit["range"] = spec.Datatype
		kinds = append(kinds, "retype")
	}
	return kinds
}

// addAlias decides a proposed alias.
func (s *schemaReview) addAlias(id string, op map[string]any) (review.OpDecision, []string) {
	t := strOf(op, "target")
	gid := s.goldID(t)
	other := ""
	if _, ok := labelOf(s.preview, t); ok {
		other = s.goldLabels[kindOf(s.preview, t)][textutil.NormLabel(strings.TrimLeft(strOf(op, "alias"), "~"))]
	}
	switch {
	case gid == "":
		return review.OpDecision{OpID: id, Action: "reject", Reason: "not_relevant"}, nil
	case other != "" && other != gid:
		return review.OpDecision{OpID: id, Action: "reject", Reason: "wrong_type"}, []string{"delete"}
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// strOf reads a string field.
func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// addMissing adds by hand the gold elements the reviewed schema still lacks, and returns how many failed.
func (s *schemaReview) addMissing(w *World) (int, error) {
	o, err := w.Ontology()
	if err != nil {
		return 0, err
	}
	have := map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}
	var els []string
	for _, c := range o.ActiveClasses() {
		els = append(els, c.ID)
	}
	for _, p := range o.ActiveProperties("") {
		els = append(els, p.ID)
	}
	for _, id := range els {
		k := kindOf(o, id)
		l, _ := labelOf(o, id)
		gid := s.goldLabels[k][textutil.NormLabel(l)]
		if gid == "" {
			gid = s.omap[omapKey{k, textutil.NormLabel(l)}].gold
		}
		if _, ok := have[k][gid]; gid != "" && !ok {
			have[k][gid] = id
		}
	}
	adds := s.missingOps(o, have)
	if len(adds) == 0 {
		return 0, nil
	}
	res, err := w.Rv.HumanOps(w.Ctx, adds, reviewer, "missing elements added in review")
	if err != nil {
		return 0, err
	}
	return len(res.Failed), nil
}

// missingOps are the ops that add or re-parent what is missing.
func (s *schemaReview) missingOps(o *registry.Ontology, have map[string]map[string]string) []registry.Op {
	var adds []registry.Op
	for _, cid := range goldOrderByDepth(s.g) {
		c := s.g.Classes[cid]
		par := c.ParentID()
		if _, ok := have["class"][cid]; !ok {
			have["class"][cid] = "cls_h_" + strings.ToLower(cid)
			var p any
			if hp, ok := have["class"][par]; ok && par != "" {
				p = hp
			}
			adds = append(adds, registry.Op{"op": "add_class", "id": have["class"][cid], "label": c.Label,
				"definition": c.Definition, "parent": p})
			s.charge("add")
		} else if par != "" && basic.Deref(o.Classes[have["class"][cid]].Parent) != have["class"][par] {
			adds = append(adds, registry.Op{"op": "set_parent", "target": have["class"][cid],
				"parent": have["class"][par]})
			s.charge("move")
		}
	}
	for _, r := range s.g.Data.Ontology.Relations {
		if _, ok := have["relation"][r.ID]; !ok {
			adds = append(adds, registry.Op{"op": "add_property", "id": "prp_h_" + strings.ToLower(r.ID),
				"kind": "object", "label": r.Label, "definition": r.Definition, "domain": have["class"][r.Domain],
				"range": have["class"][r.Range], "cardinality": r.Cardinality, "aliases": strs(r.Aliases)})
			s.charge("add")
		}
	}
	for _, a := range s.g.Data.Ontology.Attributes {
		if _, ok := have["attribute"][a.ID]; !ok {
			adds = append(adds, registry.Op{"op": "add_property", "id": "prp_h_" + strings.ToLower(a.ID),
				"kind": "data", "label": a.Label, "definition": a.Definition, "domain": have["class"][a.Domain],
				"range": a.Datatype, "cardinality": "one", "aliases": strs(a.Aliases),
				"enum_values": strs(a.EnumValues)})
			s.charge("add")
		}
	}
	return adds
}

// goldOrderByDepth lists the gold classes by depth, ties in gold order.
func goldOrderByDepth(g *Gold) []string {
	ids := classIDs(g)
	sort.SliceStable(ids, func(i, j int) bool { return g.classDepth(ids[i]) < g.classDepth(ids[j]) })
	return ids
}

// result is the schema review's report.
func (s *schemaReview) result(w *World, n, failed int) (M, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	unchanged := 0
	byConf := M{}
	keys := make([]string, 0, len(s.buckets))
	for k := range s.buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ok := 0
		for _, x := range s.buckets[k] {
			ok += metrics.Int(x)
		}
		unchanged += ok
		byConf[k] = M{"n": len(s.buckets[k]), "accepted": ratio(ok, len(s.buckets[k]))}
	}
	edits := M{}
	for _, k := range s.costOrder {
		edits[k] = s.opsCost[k]
	}
	out := M{"proposed_ops": n, "cost": s.cost, "wec_per_10_schema_ops": nil, "acceptance_rate": ratio(unchanged, n),
		"edits_by_type": edits, "acceptance_by_confidence": byConf, "failed_ops": failed, "version": o.VersionString()}
	if n > 0 {
		out["wec_per_10_schema_ops"] = metrics.Round(10*float64(s.cost)/float64(n), 2)
	}
	return out, nil
}
