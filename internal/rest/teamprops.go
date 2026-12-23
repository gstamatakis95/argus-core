// Schema change proposals, version comparison, the conflicts screen and exports of the team routes (team.py).

package rest

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// proposalFields are the fields of a proposal a list shows.
var proposalFields = []string{"id", "title", "status", "author", "created_at", "decided_by", "decided_at",
	"version_after", "base_version"}

// proposalList lists the proposals in a state, newest first, with their votes and comments counted.
func proposalList(c *call, r *review.Review, state string) ([]map[string]any, error) {
	rows, err := proposalRows(c, r, state)
	if err != nil {
		return nil, err
	}
	cs, err := r.Store().Rows(c.ctx, review.Comments, store.Query{Where: expr.Eq("target_kind", "proposal")})
	if err != nil {
		return nil, err
	}
	talk := map[string]int{}
	for _, cm := range cs {
		talk[store.Str(cm, "target_id")]++
	}
	out := []map[string]any{}
	for _, p := range rows {
		m := map[string]any{}
		for _, k := range proposalFields {
			m[k] = p[k]
		}
		m["status"] = stateOf(p)
		yes, no := 0, 0
		for _, v := range store.Map(p, "votes") {
			switch v {
			case "approve":
				yes++
			case "changes":
				no++
			}
		}
		m["changes"], m["approvals"], m["objections"] = len(store.List(p, "ops")), yes, no
		m["comments"] = talk[store.Str(p, "id")]
		out = append(out, m)
	}
	return out, nil
}

// proposals answers GET /ui/team/proposals.
func (g *API) proposals(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return proposalList(c, r, c.q("status", ""))
}

// opsOf reads a list of ops.
func opsOf(v []any) []registry.Op {
	out := []registry.Op{}
	for _, x := range v {
		if m, ok := x.(map[string]any); ok {
			out = append(out, toMap(m))
		}
	}
	return out
}

// opsAny lists ops as JSON values.
func opsAny(ops []registry.Op) []any {
	out := make([]any, 0, len(ops))
	for _, op := range ops {
		out = append(out, op)
	}
	return out
}

// impactOf counts what hangs on a class (its entities, with its subclasses', and the facts of its properties)
// or on a property (its facts).
func (w *wb) impactOf() (func(id string) map[string]any, error) {
	inst, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	return func(id string) map[string]any {
		if _, ok := w.o.Classes[id]; !ok {
			return map[string]any{"entities": 0, "facts": facts[id]}
		}
		ne, nf := inst[id], 0
		for _, d := range w.o.Descendants(id) {
			ne += inst[d]
		}
		for _, p := range w.o.PropertyList() {
			if p.Domain == id || p.Range == id {
				nf += facts[p.ID]
			}
		}
		return map[string]any{"entities": ne, "facts": nf}
	}, nil
}

// newNames labels ids of elements the ops would add.
func (w *wb) newNames(ops []registry.Op) labeler {
	names := map[string]string{}
	for _, op := range ops {
		if id := loose.String(op["id"]); id != "" {
			names[id] = loose.String(op["label"])
		}
	}
	return func(x any) string {
		got := w.label(x)
		if s, ok := x.(string); ok && got == s {
			if n, ok := names[s]; ok {
				return n
			}
		}
		return got
	}
}

// preview dry-runs ops on a copy of the ontology: one line each, the diff, what hangs on what they touch and
// which touched elements are locked.
func (w *wb) preview(ops []registry.Op) (map[string]any, error) {
	sim, problems := w.o.Copy(), []any{}
	lab := w.newNames(ops)
	lines := []any{}
	for _, op := range ops {
		_, err := sim.Apply(toMap(op), "human")
		if err != nil {
			problems = append(problems, err.Error())
		}
		lines = append(lines, map[string]any{"text": describeOp(op, lab), "op": op, "applies": err == nil})
	}
	of, err := w.impactOf()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	ne, nf := 0, 0
	locked := []any{}
	for _, op := range ops {
		for _, id := range registry.Touched(op) {
			el := w.o.Get(id)
			if el == nil || seen[id] {
				continue
			}
			seen[id] = true
			imp := of(id)
			ne, nf = ne+imp["entities"].(int), nf+imp["facts"].(int)
			if elementLocked(el) {
				locked = append(locked, lab(id))
			}
		}
	}
	return map[string]any{"lines": lines, "diff": registry.Diff(w.o, sim).JSON(), "problems": problems,
		"names": elementNames(sim), "impact": map[string]any{"entities": ne, "facts": nf}, "locked": locked}, nil
}

// elementLocked tells whether a class or property is locked.
func elementLocked(el registry.Element) bool {
	switch v := el.(type) {
	case *registry.ClassDef:
		return v.Locked
	case *registry.PropertyDef:
		return v.Locked
	}
	return false
}

// elementNames labels every class and property of an ontology by id.
func elementNames(o *registry.Ontology) map[string]any {
	out := map[string]any{}
	for _, c := range o.ClassList() {
		out[c.ID] = c.Label
	}
	for _, p := range o.PropertyList() {
		out[p.ID] = p.Label
	}
	return out
}

// draft answers POST /ui/team/proposals/draft: plain words and ops become resolved ops with a preview.
func (g *API) draft(c *call) (any, error) {
	var body struct {
		Message string `json:"message"`
		Ops     []any  `json:"ops"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	ops := opsOf(body.Ops)
	if strings.TrimSpace(body.Message) != "" {
		ops = append(ops, curate(body.Message)...)
	}
	valid, problems, err := w.r.ResolveOps(c.ctx, ops)
	if err != nil {
		return nil, err
	}
	if len(valid) == 0 && len(problems) == 0 {
		problems = []string{"No edit was recognised. Name the classes or properties as they appear in the ontology."}
	}
	out, err := w.preview(valid)
	if err != nil {
		return nil, err
	}
	out["ops"], out["problems"] = opsAny(valid), problems
	return out, nil
}

// propose answers POST /ui/team/proposals.
func (g *API) propose(c *call) (any, error) {
	var body struct {
		Title     string `json:"title"`
		Rationale string `json:"rationale"`
		Ops       []any  `json:"ops"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	p, problems, err := r.Propose(c.ctx, body.Title, body.Rationale, opsOf(body.Ops), c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": p["id"], "problems": problems}}, nil
}

// proposal answers GET /ui/team/proposals/{id}: the proposal with its votes and a preview of its changes.
func (g *API) proposal(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	p, err := w.r.Proposal(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, status(http.StatusNotFound, "not found: '%s'", c.path("id"))
	}
	p = store.Copy(p)
	p["status"] = stateOf(p)
	out := withScope(c.ctx, store.Copy(p))
	votes := store.Map(p, "votes")
	members := make([]string, 0, len(votes))
	for k := range votes {
		members = append(members, k)
	}
	sort.Strings(members)
	vs := []any{}
	for _, m := range members {
		vs = append(vs, map[string]any{"member": m, "vote": votes[m]})
	}
	out["votes"] = vs
	ops := opsOf(store.List(p, "ops"))
	if store.Str(p, "status") != "open" {
		lab := w.newNames(ops)
		lines := []any{}
		for _, op := range ops {
			lines = append(lines, map[string]any{"text": describeOp(op, lab), "op": op, "applies": true})
		}
		out["preview"] = map[string]any{"lines": lines, "problems": []any{}, "diff": nil, "impact": nil,
			"locked": []any{}}
		return out, nil
	}
	if out["preview"], err = w.preview(ops); err != nil {
		return nil, err
	}
	out["moved_on"] = store.Str(p, "base_version") != w.o.VersionString()
	return out, nil
}

// vote answers POST /ui/team/proposals/{id}/vote.
func (g *API) vote(c *call) (any, error) {
	var body struct {
		Vote string `json:"vote"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	p, err := r.Vote(c.ctx, c.path("id"), body.Vote, c.actor())
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "votes": store.Map(p, "votes")}, nil
}

// decideProposal answers POST /ui/team/proposals/{id}/{action}: apply, decline or withdraw.
func (g *API) decideProposal(c *call) (any, error) {
	action := c.path("action")
	if action != "apply" && action != "decline" && action != "withdraw" {
		return nil, status(http.StatusNotFound, "apply, decline or withdraw")
	}
	var body struct {
		Note string `json:"note"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	p, err := r.DecideProposal(c.ctx, c.path("id"), action, body.Note, c.actor())
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": c.path("id"), "status": p["status"]}
	if action == "apply" {
		out["version"], out["applied"], out["failed"] = p["version_after"], len(store.List(p, "ops")), []any{}
	}
	return out, nil
}

// compare answers GET /ui/team/compare: what changed between two versions, what hangs on it and who changed it.
func (g *API) compare(c *call) (any, error) {
	frm := c.q("frm", "")
	if frm == "" {
		return nil, status(http.StatusUnprocessableEntity, "frm is required")
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	a, err := w.reg.Ontology(c.ctx, frm)
	if err != nil {
		return nil, err
	}
	b, err := w.reg.Ontology(c.ctx, c.q("to", ""))
	if err != nil {
		return nil, err
	}
	d := registry.Diff(a, b).JSON()
	of, err := w.impactOf()
	if err != nil {
		return nil, err
	}
	names := elementNames(a)
	maps.Copy(names, elementNames(b))
	touched := map[string]int{"entities": 0, "facts": 0}
	for _, grp := range []string{"added", "changed", "removed"} {
		for _, x := range d[grp].([]any) {
			m := x.(map[string]any)
			m["kind"] = "property"
			if _, ok := b.Classes[loose.String(m["id"])]; ok {
				m["kind"] = "class"
			}
			imp := of(loose.String(m["id"]))
			m["impact"] = imp
			if grp != "added" {
				touched["entities"] += imp["entities"].(int)
				touched["facts"] += imp["facts"].(int)
			}
		}
	}
	people, err := w.versionPeople(frm, b.VersionString())
	if err != nil {
		return nil, err
	}
	d["from"], d["to"], d["names"], d["people"] = frm, b.VersionString(), names, people
	d["summary"] = map[string]any{"added": len(d["added"].([]any)), "changed": len(d["changed"].([]any)),
		"removed": len(d["removed"].([]any)), "classes": []int{len(a.ActiveClasses()), len(b.ActiveClasses())},
		"properties":       []int{len(a.ActiveProperties("")), len(b.ActiveProperties(""))},
		"entities_touched": touched["entities"], "facts_touched": touched["facts"]}
	return d, nil
}

// versionPeople counts the TBox ops after one version up to another by who made them (agents as one).
func (w *wb) versionPeople(frm, to string) (map[string]any, error) {
	rows, err := w.regRows(registry.OpLog, expr.Eq("layer", "tbox"), expr.Asc("seq"))
	if err != nil {
		return nil, err
	}
	people := map[string]any{}
	inside, reached := frm == "0.0.0", to == "0.0.0"
	for _, r := range rows {
		v := store.Str(r, "version")
		if reached && v != to {
			break
		}
		reached = v == to
		if inside && v != frm {
			who := "Agents"
			if store.Str(r, "author_kind") == "human" {
				who = store.Str(r, "author")
			}
			people[who] = intOr(people[who]) + 1
		}
		if v == frm {
			inside = true
		}
	}
	return people, nil
}

// conflicts answers GET /ui/team/conflicts.
func (g *API) conflicts(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	cg, err := w.r.ConflictList(c.ctx, 40)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, grp := range append(append([][]store.Row{}, cg.Values...), cg.Contradictions...) {
		for _, a := range grp {
			ids = append(ids, store.Str(a, "id"))
		}
	}
	ev, err := w.evidence(ids)
	if err != nil {
		return nil, err
	}
	locks, err := w.lockConflicts()
	if err != nil {
		return nil, err
	}
	schema := w.nearNames()
	out := map[string]any{
		"values":         w.conflictGroups(cg.Values, ev, "Only one value is allowed, and the sources give several"),
		"contradictions": w.conflictGroups(cg.Contradictions, ev, "One source states it, another denies it"),
		"duplicates":     cg.Duplicates, "schema": schema, "locks": locks}
	counts := map[string]any{"values": len(cg.Values), "contradictions": len(cg.Contradictions),
		"duplicates": len(cg.Duplicates), "schema": len(schema), "locks": len(locks)}
	total := 0
	for _, n := range counts {
		total += n.(int)
	}
	out["counts"], out["total"] = counts, total
	return out, nil
}

// conflictGroups shows each group of facts, the surest first.
func (w *wb) conflictGroups(groups [][]store.Row, ev map[string][]map[string]any, why string) []any {
	out := []any{}
	for _, grp := range groups {
		rows := append([]store.Row(nil), grp...)
		sort.SliceStable(rows, func(i, j int) bool {
			return store.Float(rows[i], "confidence") > store.Float(rows[j], "confidence")
		})
		facts := []map[string]any{}
		for _, a := range rows {
			facts = append(facts, w.factWithEvidence(a, ev))
		}
		out = append(out, map[string]any{"why": why, "subject": facts[0]["subject"], "property": facts[0]["property"],
			"facts": facts})
	}
	return out
}

// nearEl is a class or property as the near-name check reads it.
type nearEl struct {
	kind, id, label, def, domain string
	names                        map[string]bool
}

// nearNames lists pairs of classes, or of properties of one domain, that share or nearly share a name.
func (w *wb) nearNames() []any {
	var els []nearEl
	for _, c := range w.o.ActiveClasses() {
		els = append(els, nearEl{"class", c.ID, c.Label, c.Definition, "", lowerNames(c.Label, c.Aliases)})
	}
	for _, p := range w.o.ActiveProperties("") {
		els = append(els, nearEl{"property", p.ID, p.Label, p.Definition, p.Domain, lowerNames(p.Label, p.Aliases)})
	}
	var out []map[string]any
	for i, a := range els {
		for _, b := range els[i+1:] {
			if a.kind != b.kind || (a.kind == "property" && a.domain != b.domain) {
				continue
			}
			share := false
			for k := range a.names {
				share = share || b.names[k]
			}
			score := 1.0
			if !share {
				score = knowledge.SeqRatio(strings.ToLower(a.label), strings.ToLower(b.label))
			}
			if score < 0.84 {
				continue
			}
			why := "have nearly the same name"
			if share {
				why = "share a name"
			}
			out = append(out, map[string]any{"kind": a.kind, "score": round2(score),
				"a": map[string]any{"id": a.id, "label": a.label, "definition": a.def},
				"b": map[string]any{"id": b.id, "label": b.label, "definition": b.def}, "why": why})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["score"].(float64) > out[j]["score"].(float64) })
	res := []any{}
	for _, x := range page(out, 0, 30) {
		res = append(res, x)
	}
	return res
}

// lowerNames is the lower-cased label and aliases of an element.
func lowerNames(label string, aliases []string) map[string]bool {
	out := map[string]bool{strings.ToLower(label): true}
	for _, a := range aliases {
		out[strings.ToLower(a)] = true
	}
	return out
}

// lockConflicts are the open review items of agent ops refused on locked elements.
func (w *wb) lockConflicts() ([]any, error) {
	rows, err := w.reviewRows(review.Items, expr.And(inState(stateOpen), expr.Eq("kind", "lock_conflict")),
		expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, i := range rows {
		op, _ := store.Map(i, "payload")["op"].(map[string]any)
		if op == nil {
			op = map[string]any{}
		}
		out = append(out, map[string]any{"id": i["id"], "text": describeOp(op, w.label), "at": i["created_at"]})
	}
	return out, nil
}

// exportList answers GET /ui/team/export/{what}: the glossary, entities or facts as CSV, JSON lines or Markdown.
func (g *API) exportList(c *call) (any, error) {
	what, format := c.path("what"), c.q("format", "csv")
	var cols []string
	var rows []map[string]any
	var err error
	switch what {
	case "glossary":
		if format == "md" {
			return g.glossaryMarkdown(c)
		}
		cols, rows, err = g.glossaryRows(c)
	case "entities":
		cols, rows, err = g.exportEntities(c)
	case "facts":
		cols, rows, err = g.factRows(c)
	default:
		return nil, status(http.StatusNotFound, "not found: '%s'", what)
	}
	if err != nil {
		return nil, err
	}
	switch format {
	case "jsonl":
		return download(c, exportJSONL(cols, rows), "application/x-ndjson", what+".jsonl"), nil
	case "csv":
		return download(c, exportCSV(cols, rows), "text/csv", what+".csv"), nil
	}
	msg := "format is csv, jsonl"
	if what == "glossary" {
		msg += " or md"
	}
	return nil, status(http.StatusBadRequest, "%s", msg)
}

// download is a file answer.
func download(c *call, body, media, name string) *Raw {
	c.w.Header().Set("content-disposition", `attachment; filename="`+name+`"`)
	return &Raw{Media: media, Body: body}
}

// exportCSV writes rows as CSV.
func exportCSV(cols []string, rows []map[string]any) string {
	if len(rows) == 0 {
		cols = []string{"id"}
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	cw.UseCRLF = true
	_ = cw.Write(cols)
	for _, r := range rows {
		rec := make([]string, len(cols))
		for i, k := range cols {
			rec[i] = csvCell(r[k])
		}
		_ = cw.Write(rec)
	}
	cw.Flush()
	return buf.String()
}

// csvCell is a value as a spreadsheet reads it.
func csvCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	return loose.Show(v)
}

// exportJSONL writes one JSON object per row, keys in column order.
func exportJSONL(cols []string, rows []map[string]any) string {
	var sb strings.Builder
	for i, r := range rows {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("{")
		for j, k := range cols {
			if j > 0 {
				sb.WriteString(", ")
			}
			kb, _ := marshal(k)
			vb, err := marshal(r[k])
			if err != nil {
				vb, _ = json.Marshal(loose.Show(r[k]))
			}
			sb.Write(kb)
			sb.WriteString(": ")
			sb.Write(vb)
		}
		sb.WriteString("}")
	}
	return sb.String() + "\n"
}

// glossaryCols are the columns of the glossary export.
var glossaryCols = []string{"term", "kind", "context", "definition", "also_called", "owner", "review", "uses", "id"}

// glossaryRows are the glossary terms as export rows.
func (g *API) glossaryRows(c *call) ([]string, []map[string]any, error) {
	terms, err := g.glossaryTerms(c)
	if err != nil {
		return nil, nil, err
	}
	rows := []map[string]any{}
	for _, t := range terms {
		owner := t["owner"]
		if owner == nil {
			owner = ""
		}
		rows = append(rows, map[string]any{"term": t["label"], "kind": t["kind"], "context": t["context"],
			"definition": t["definition"], "also_called": strings.Join(t["aliases"].([]string), "; "),
			"owner": owner, "review": t["review"], "uses": t["uses"], "id": t["id"]})
	}
	return glossaryCols, rows, nil
}

// glossaryMarkdown is the glossary as a Markdown document.
func (g *API) glossaryMarkdown(c *call) (any, error) {
	terms, err := g.glossaryTerms(c)
	if err != nil {
		return nil, err
	}
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	lines := []string{"# Glossary\n\nOntology version " + o.VersionString() + ", " + strconv.Itoa(len(terms)) +
		" terms.\n"}
	for _, t := range terms {
		def := loose.String(t["definition"])
		if def == "" {
			def = "_No definition yet._"
		}
		lines = append(lines, fmt.Sprintf("## %s\n\n*%s, %s*\n\n%s\n", loose.String(t["label"]),
			loose.String(t["kind"]), loose.String(t["context"]), def))
		if al := t["aliases"].([]string); len(al) > 0 {
			lines = append(lines, "Also called: "+strings.Join(al, ", ")+"\n")
		}
		if o := loose.String(t["owner"]); o != "" {
			lines = append(lines, "Owner: "+o+"\n")
		}
	}
	return download(c, strings.Join(lines, "\n"), "text/markdown", "glossary.md"), nil
}

// entityCols are the columns of the entity export.
var entityCols = []string{"name", "class", "also_called", "review", "facts", "sources", "assignee",
	"open_discussions", "origin", "id"}

// exportEntities are the filtered entity list as export rows.
func (g *API) exportEntities(c *call) ([]string, []map[string]any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, nil, err
	}
	res, err := w.entities(entityQuery{q: c.q("q", ""), classID: c.q("class_id", ""), review: c.q("review", ""),
		sort: cmp.Or(c.q("sort", ""), "name"), limit: 1_000_000})
	if err != nil {
		return nil, nil, err
	}
	talk, err := g.marksOf(c)
	if err != nil {
		return nil, nil, err
	}
	rows := []map[string]any{}
	for _, e := range res["items"].([]map[string]any) {
		m := talk[loose.String(e["id"])]
		rows = append(rows, map[string]any{"name": e["name"], "class": e["class"],
			"also_called": joinAny(e["aliases"].([]any), "; "), "review": e["review"], "facts": e["facts"],
			"sources": e["documents"], "assignee": orBlank(m["assignee"]), "open_discussions": intOr(m["open"]),
			"origin": e["origin"], "id": e["id"]})
	}
	return entityCols, rows, nil
}

// factCols are the columns of the fact export.
var factCols = []string{"subject", "subject_class", "property", "object", "value", "statement", "confidence",
	"review", "state", "origin", "valid_from", "sources", "quote", "source", "assignee", "id"}

// factRows are the filtered fact list as export rows.
func (g *API) factRows(c *call) ([]string, []map[string]any, error) {
	q, err := factQueryOf(c)
	if err != nil {
		return nil, nil, err
	}
	q.offset, q.limit = 0, 1_000_000
	if q.flagged != nil && !*q.flagged {
		q.flagged = nil
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, nil, err
	}
	res, err := w.facts(q)
	if err != nil {
		return nil, nil, err
	}
	talk, err := g.marksOf(c)
	if err != nil {
		return nil, nil, err
	}
	rows := []map[string]any{}
	for _, f := range res["items"].([]map[string]any) {
		rows = append(rows, factRow(f, talk))
	}
	return factCols, rows, nil
}

// factRow is one fact as an export row.
func factRow(f map[string]any, talk map[string]map[string]any) map[string]any {
	subj, _ := f["subject"].(map[string]any)
	obj, _ := f["object"].(map[string]any)
	prop, _ := f["property"].(map[string]any)
	ev := map[string]any{}
	if evs, _ := f["evidence"].([]map[string]any); len(evs) > 0 && evs[0] != nil {
		ev = evs[0]
	}
	value := f["value"]
	if obj != nil {
		value = ""
	}
	return map[string]any{"subject": orBlank(subj["name"]), "subject_class": orBlank(subj["class"]),
		"property": prop["label"], "object": orBlank(obj["name"]), "value": value, "statement": f["assertion_status"],
		"confidence": f["confidence"], "review": f["review"], "state": f["state"], "origin": f["origin"],
		"valid_from": orBlank(f["valid_from"]), "sources": intOr(f["evidence_count"]), "quote": orBlank(ev["quote"]),
		"source": orBlank(ev["doc_title"]), "assignee": orBlank(talk[loose.String(f["id"])]["assignee"]), "id": f["id"]}
}

// marksOf reads the marks of every item.
func (g *API) marksOf(c *call) (map[string]map[string]any, error) {
	m, err := g.marks(c)
	if err != nil {
		return nil, err
	}
	return m.(map[string]map[string]any), nil
}

// orBlank is a value, else the empty string.
func orBlank(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// joinAny joins a list of strings.
func joinAny(xs []any, sep string) string {
	parts := make([]string, 0, len(xs))
	for _, x := range xs {
		parts = append(parts, loose.Show(x))
	}
	return strings.Join(parts, sep)
}
