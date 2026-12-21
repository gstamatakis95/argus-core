// The entity screens of the workbench: the filtered list with its facets, one entity with its facts, documents,
// likely duplicates and history, and a person's edits (rename, aliases, add, merge, retype, keep apart).

package gateway

import (
	"math"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// entityQuery filters the entity list.
type entityQuery struct {
	q, classID, review, sort string
	offset, limit            int
}

// entitiesRoute answers GET /ui/entities.
func (g *Gateway) entitiesRoute(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 50)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	return w.entities(entityQuery{q: c.q("q", ""), classID: c.q("class_id", ""), review: c.q("review", ""),
		sort: c.q("sort", "name"), offset: offset, limit: min(limit, 500)})
}

// entityCounts are the live facts and the documents of every entity.
func (w *wb) entityCounts() (map[string]int, map[string]map[string]bool, error) {
	facts, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, nil, err
	}
	nfacts := map[string]int{}
	for _, a := range facts {
		nfacts[store.Str(a, "subject_id")]++
		if o := store.Str(a, "object_id"); o != "" {
			nfacts[o]++
		}
	}
	ms, err := w.rows(knowledge.Mentions, nil)
	if err != nil {
		return nil, nil, err
	}
	ndocs := map[string]map[string]bool{}
	for _, m := range ms {
		e := store.Str(m, "entity_id")
		if ndocs[e] == nil {
			ndocs[e] = map[string]bool{}
		}
		ndocs[e][store.Str(m, "doc_id")] = true
	}
	return nfacts, ndocs, nil
}

// wanted parses a comma list of review tags.
func wanted(review string) map[string]bool {
	out := map[string]bool{}
	for _, r := range strings.Split(strings.ToUpper(review), ",") {
		if r != "" {
			out[r] = true
		}
	}
	return out
}

// classSet is a class and its descendants, nil for no class.
func (w *wb) classSet(id string) map[string]bool {
	if id == "" {
		return nil
	}
	out := map[string]bool{id: true}
	for _, d := range w.o.Descendants(id) {
		out[d] = true
	}
	return out
}

// nameMatches says whether a lower-cased query is in an entity's name or aliases.
func nameMatches(e store.Row, ql string) bool {
	if ql == "" || strings.Contains(lower(store.Str(e, "name")), ql) {
		return true
	}
	for _, a := range strList(e["aliases"]) {
		if strings.Contains(lower(a), ql) {
			return true
		}
	}
	return false
}

// entities is the entity list with its review and class facets.
func (w *wb) entities(q entityQuery) (map[string]any, error) {
	nfacts, ndocs, err := w.entityCounts()
	if err != nil {
		return nil, err
	}
	want, classes, ql := wanted(q.review), w.classSet(q.classID), strings.TrimSpace(lower(q.q))
	rows, byReview, byClass := []map[string]any{}, &counter{}, &counter{}
	for _, e := range w.ents {
		if store.Str(e, "status") == "merged" || !nameMatches(e, ql) {
			continue
		}
		tag := w.tagOf(e)
		inClass := classes == nil || classes[store.Str(e, "class_id")]
		inReview := len(want) == 0 || want[tag]
		if inClass {
			byReview.add(tag)
		}
		if inReview {
			byClass.add(store.Str(e, "class_id"))
		}
		if !inClass || !inReview {
			continue
		}
		id := store.Str(e, "id")
		rows = append(rows, map[string]any{"id": id, "name": e["name"], "aliases": orStrings(e["aliases"]),
			"class_id": e["class_id"], "class": w.className(store.Str(e, "class_id")), "status": e["status"],
			"review": tag, "locked": store.Bool(e, "locked"), "origin": e["origin"], "facts": nfacts[id],
			"documents": len(ndocs[id]), "created_at": e["created_at"]})
	}
	sortEntities(rows, q.sort)
	facet := []map[string]any{}
	for _, k := range byClass.common() {
		l := any(k)
		if c, ok := w.o.Classes[k]; ok {
			l = c.Label
		}
		facet = append(facet, map[string]any{"id": k, "label": l, "n": byClass.n[k]})
	}
	return map[string]any{"total": len(rows), "items": page(rows, q.offset, q.limit),
		"facets": map[string]any{"review": byReview.dict(), "class": facet}}, nil
}

// orStrings keeps a missing list as an empty one.
func orStrings(v any) []any {
	return anyList(strList(v))
}

// sortEntities orders the entity list as the sort key asks.
func sortEntities(rows []map[string]any, key string) {
	name := func(i int) string { return lower(str(rows[i]["name"])) }
	less := map[string]func(i, j int) bool{
		"facts":     func(i, j int) bool { return rows[i]["facts"].(int) > rows[j]["facts"].(int) },
		"documents": func(i, j int) bool { return rows[i]["documents"].(int) > rows[j]["documents"].(int) },
		"recent":    func(i, j int) bool { return str(rows[i]["created_at"]) > str(rows[j]["created_at"]) },
		"class": func(i, j int) bool {
			a, b := pyStrOr(rows[i]["class"]), pyStrOr(rows[j]["class"])
			return a < b || (a == b && name(i) < name(j))
		},
	}
	f, ok := less[key]
	if !ok {
		f = func(i, j int) bool { return name(i) < name(j) }
	}
	sort.SliceStable(rows, f)
}

// pyStrOr is a string value, empty for nil.
func pyStrOr(v any) string {
	s, _ := v.(string)
	return s
}

// entity answers GET /ui/entities/{id}.
func (g *Gateway) entity(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	e := knowledgeResolve(w, c.path("id"))
	if e == nil {
		return nil, notFoundErr(c.path("id"))
	}
	return w.entityPage(e)
}

// knowledgeResolve follows merge redirects among the loaded entities.
func knowledgeResolve(w *wb, id string) store.Row {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		e, ok := w.c.Ents[id]
		if !ok {
			return nil
		}
		seen[id] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e
		}
		id = store.Str(e, "merged_into")
	}
	return nil
}

// entityPage is everything about one entity.
func (w *wb) entityPage(e store.Row) (map[string]any, error) {
	id := store.Str(e, "id")
	rows, err := w.rows(knowledge.Assertions, expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)),
		expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	facts, err := w.entityFacts(rows)
	if err != nil {
		return nil, err
	}
	docs, err := w.entityDocs(id)
	if err != nil {
		return nil, err
	}
	dup, err := w.duplicates(e)
	if err != nil {
		return nil, err
	}
	hist, err := w.entityHistory(id, rows)
	if err != nil {
		return nil, err
	}
	tag, err := w.r.Store().Get(w.ctx, review.ReviewTags, id)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": id, "name": e["name"], "aliases": orStrings(e["aliases"]), "class_id": e["class_id"],
		"class": w.className(store.Str(e, "class_id")), "class_path": w.classPath(store.Str(e, "class_id")),
		"status": e["status"], "review": w.tagOf(e), "reviewed_by": nil, "reviewed_at": nil,
		"locked": store.Bool(e, "locked"), "origin": e["origin"], "created_at": e["created_at"], "facts": facts,
		"documents": docs, "possible_duplicates": page(dup, 0, 6), "history": page(hist, 0, 40),
		"merged_from": w.mergedFrom(id)}
	if tag != nil {
		out["reviewed_by"], out["reviewed_at"] = tag["by"], tag["at"]
	}
	return out, nil
}

// classPath is a class and its ancestors from the root.
func (w *wb) classPath(cid string) []map[string]any {
	out := []map[string]any{}
	if _, ok := w.o.Classes[cid]; !ok {
		return out
	}
	anc := w.o.Ancestors(cid)
	for i := len(anc) - 1; i >= 0; i-- {
		out = append(out, map[string]any{"id": anc[i], "label": w.label(anc[i])})
	}
	return append(out, map[string]any{"id": cid, "label": w.label(cid)})
}

// mergedFrom lists the entities merged into one.
func (w *wb) mergedFrom(id string) []map[string]any {
	out := []map[string]any{}
	for _, x := range w.ents {
		if store.Str(x, "merged_into") == id {
			out = append(out, map[string]any{"id": x["id"], "name": x["name"]})
		}
	}
	return out
}

// entityFacts are an entity's facts, live first, by property and start.
func (w *wb) entityFacts(rows []store.Row) ([]map[string]any, error) {
	ids := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, store.Str(a, "id"))
	}
	ev, err := w.evidence(ids)
	if err != nil {
		return nil, err
	}
	facts := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		facts = append(facts, w.factWithEvidence(a, ev))
	}
	sort.SliceStable(facts, func(i, j int) bool {
		li, lj := !liveStates[str(facts[i]["state"])], !liveStates[str(facts[j]["state"])]
		if li != lj {
			return !li
		}
		pi, pj := propLabel(facts[i]), propLabel(facts[j])
		if pi != pj {
			return pi < pj
		}
		return str(facts[i]["valid_from"]) < str(facts[j]["valid_from"])
	})
	return facts, nil
}

// entityDocs are the documents that name an entity, most mentions first.
func (w *wb) entityDocs(id string) ([]map[string]any, error) {
	titles, _, err := w.docs()
	if err != nil {
		return nil, err
	}
	ms, err := w.rows(knowledge.Mentions, expr.Eq("entity_id", id), expr.Asc("start"))
	if err != nil {
		return nil, err
	}
	var order []string
	docs, surface := map[string]map[string]any{}, map[string]map[string]bool{}
	for _, m := range ms {
		did := store.Str(m, "doc_id")
		if docs[did] == nil {
			t := titles[did]
			docs[did] = map[string]any{"id": did, "title": firstOr(t["title"], ""), "source_type": t["source_type"],
				"mentions": 0, "first": m["start"]}
			surface[did] = map[string]bool{}
			order = append(order, did)
		}
		docs[did]["mentions"] = docs[did]["mentions"].(int) + 1
		surface[did][store.Str(m, "text")] = true
	}
	out := make([]map[string]any, 0, len(order))
	for _, did := range order {
		var s []string
		for k := range surface[did] {
			s = append(s, k)
		}
		sort.Strings(s)
		docs[did]["surface"] = anyList(s)
		out = append(out, docs[did])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["mentions"].(int) > out[j]["mentions"].(int) })
	return out, nil
}

// duplicates are the active entities whose names are close to one's, unless people kept them apart.
func (w *wb) duplicates(e store.Row) ([]map[string]any, error) {
	rules, err := w.r.ActiveRules(w.ctx, "cannot_link")
	if err != nil {
		return nil, err
	}
	apart := map[[2]string]bool{}
	for _, r := range rules {
		a, b := pyStr(r.Payload["a"]), pyStr(r.Payload["b"])
		apart[[2]string{a, b}], apart[[2]string{b, a}] = true, true
	}
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	namesA := append([]string{store.Str(e, "name")}, strList(e["aliases"])...)
	out := []map[string]any{}
	for _, other := range w.ents {
		oid, ocid := store.Str(other, "id"), store.Str(other, "class_id")
		if oid == id || store.Str(other, "status") != "active" {
			continue
		}
		if apart[[2]string{extraction.NameKey(store.Str(e, "name")), oid}] ||
			apart[[2]string{extraction.NameKey(store.Str(other, "name")), id}] {
			continue
		}
		score := bestRatio(namesA, append([]string{store.Str(other, "name")}, strList(other["aliases"])...))
		threshold := 0.9
		if w.o.IsA(ocid, cid) || w.o.IsA(cid, ocid) {
			threshold = 0.72
		}
		if score >= threshold {
			out = append(out, map[string]any{"id": oid, "name": other["name"], "class": w.label(ocid),
				"score": math.Round(score*100) / 100})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["score"].(float64) > out[j]["score"].(float64) })
	return out, nil
}

// bestRatio is the best similarity between two lists of names.
func bestRatio(a, b []string) float64 {
	best := 0.0
	for _, x := range a {
		for _, y := range b {
			best = math.Max(best, knowledge.SeqRatio(lower(x), lower(y)))
		}
	}
	return best
}

// entityHistory is the ABox log entries about an entity and people's edits of its facts, newest first.
func (w *wb) entityHistory(id string, facts []store.Row) ([]map[string]any, error) {
	ids := map[string]bool{}
	for _, a := range facts {
		ids[store.Str(a, "id")] = true
	}
	rows, err := w.rows(knowledge.Oplog, expr.Eq("layer", "abox"), expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		op := store.Map(r, "op")
		human := store.Str(r, "author_kind") == "human" && ids[str(op["id"])]
		if !touches(op, id, "id", "target", "source") && !human {
			continue
		}
		out = append(out, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label), "author": r["author"],
			"author_kind": r["author_kind"], "at": r["created_at"]})
	}
	return out, nil
}

// entityPatch is the body of PATCH /ui/entities/{id}.
type entityPatch struct {
	Name      *string   `json:"name"`
	Aliases   *[]string `json:"aliases"`
	Effective string    `json:"effective"`
	Reviewer  string    `json:"reviewer"`
}

// patchEntity answers PATCH /ui/entities/{id}: a rename keeps the old name as an alias, and both are rules.
func (g *Gateway) patchEntity(c *call) (any, error) {
	body := entityPatch{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	e, err := w.k.Entity(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, notFoundErr(c.path("id"))
	}
	vals, op, err := w.entityEdit(e, body)
	if err != nil || vals == nil {
		return map[string]any{"id": e["id"], "changed": false}, err
	}
	if err := w.logABox(op, body.Reviewer); err != nil {
		return nil, err
	}
	why := "set aliases"
	if _, ok := vals["name"]; ok {
		why = "rename entity"
	}
	vals["locked"] = true
	actx := w.k.Store().Acting(c.ctx, "human", body.Reviewer, why, false)
	where := expr.Eq("id", e["id"])
	if _, err := w.k.Store().Update(actx, knowledge.Entities, where, body.Effective, vals); err != nil {
		return nil, err
	}
	if err := w.r.SetTag(c.ctx, "entity", store.Str(e, "id"), "REVIEWED", body.Reviewer); err != nil {
		return nil, err
	}
	return map[string]any{"id": e["id"], "changed": true}, nil
}

// entityEdit works out the new values and the log op of a patch, and records its must_link rules.
func (w *wb) entityEdit(e store.Row, body entityPatch) (store.Row, map[string]any, error) {
	if n := body.Name; n != nil && strings.TrimSpace(*n) != "" && strings.TrimSpace(*n) != store.Str(e, "name") {
		return w.renameEdit(e, body)
	}
	return w.aliasEdit(e, body)
}

// renameEdit is a rename: the old name stays an alias, and the new name always means this entity.
func (w *wb) renameEdit(e store.Row, body entityPatch) (store.Row, map[string]any, error) {
	old := store.Str(e, "name")
	name := strings.TrimSpace(*body.Name)
	aliases := strList(e["aliases"])
	if body.Aliases != nil {
		aliases = append([]string(nil), *body.Aliases...)
	}
	if textutil.NormName(old) != textutil.NormName(name) && !contains(aliases, old) {
		aliases = append(aliases, old)
	}
	var keep []string
	for _, a := range aliases {
		if textutil.NormName(a) != textutil.NormName(name) {
			keep = append(keep, a)
		}
	}
	_, err := w.r.AddRule(w.ctx, "must_link", map[string]any{"name": name, "entity_id": e["id"]}, body.Reviewer,
		"review")
	return store.Row{"name": name, "norm": textutil.NormName(name), "aliases": anyList(keep)},
		map[string]any{"op": "rename_entity", "id": e["id"], "from": old, "to": name}, err
}

// aliasEdit sets the aliases, each always meaning this entity; nil when nothing changes.
func (w *wb) aliasEdit(e store.Row, body entityPatch) (store.Row, map[string]any, error) {
	if body.Aliases == nil || equalStrings(*body.Aliases, strList(e["aliases"])) {
		return nil, nil, nil
	}
	var clean []string
	for _, a := range *body.Aliases {
		a = strings.TrimSpace(a)
		if a != "" && textutil.NormName(a) != store.Str(e, "norm") && !contains(clean, a) {
			clean = append(clean, a)
		}
	}
	for _, a := range clean {
		if _, err := w.r.AddRule(w.ctx, "must_link", map[string]any{"name": a, "entity_id": e["id"]}, body.Reviewer,
			"review"); err != nil {
			return nil, nil, err
		}
	}
	return store.Row{"aliases": anyList(clean)}, map[string]any{"op": "set_aliases", "id": e["id"],
		"aliases": anyList(clean)}, nil
}

// equalStrings compares two lists.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// logABox appends a person's op to the ABox log.
func (w *wb) logABox(op map[string]any, author string) error {
	_, err := w.k.Store().Insert(w.ctx, knowledge.Oplog, store.Row{"layer": "abox", "op": op, "author_kind": "human",
		"author": author, "version": "", "created_at": bitemporal.Today()})
	return err
}

// entityNew is the body of POST /ui/entities.
type entityNew struct {
	Name      string   `json:"name"`
	ClassID   string   `json:"class_id"`
	Aliases   []string `json:"aliases"`
	ValidFrom string   `json:"valid_from"`
	ValidTo   string   `json:"valid_to"`
	Reviewer  string   `json:"reviewer"`
}

// addEntity answers POST /ui/entities.
func (g *Gateway) addEntity(c *call) (any, error) {
	body := entityNew{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(body.Name)
	if _, ok := w.o.Classes[body.ClassID]; !ok || name == "" {
		return nil, status(400, "a name and an existing class are required")
	}
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && store.Str(e, "norm") == textutil.NormName(body.Name) &&
			store.Str(e, "class_id") == body.ClassID {
			return nil, status(400, "“%s” already exists in this class", store.Str(e, "name"))
		}
	}
	vf, err := bitemporal.NormTime(body.ValidFrom)
	if err != nil {
		return nil, status(400, "%v", err)
	}
	vt, err := bitemporal.NormTime(body.ValidTo)
	if err != nil {
		return nil, status(400, "%v", err)
	}
	id, err := w.k.AddEntity(c.ctx, knowledge.NewEntity{ClassID: body.ClassID, Name: name, Origin: "human",
		Aliases: body.Aliases, Author: body.Reviewer, ValidFrom: vf, ValidTo: vt})
	if err != nil {
		return nil, err
	}
	if _, err := w.r.AddRule(c.ctx, "type_example", map[string]any{"name": name, "class": body.ClassID},
		body.Reviewer, "review"); err != nil {
		return nil, err
	}
	return &Raw{Status: 201, JSON: map[string]any{"id": id}}, nil
}

// mergeMany answers POST /ui/entities/merge.
func (g *Gateway) mergeMany(c *call) (any, error) {
	var body struct {
		Target   string   `json:"target"`
		Sources  []string `json:"sources"`
		Reviewer string   `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	done := []any{}
	for _, src := range body.Sources {
		if src == body.Target {
			continue
		}
		if err := w.mergeEntity(src, body.Target, body.Reviewer); err != nil {
			return nil, err
		}
		done = append(done, src)
	}
	return map[string]any{"merged": done, "into": body.Target}, nil
}

// mergeEntity is review.merge_entities: merge, tag the survivor and keep the merged names linked to it.
func (w *wb) mergeEntity(src, target, reviewer string) error {
	row, err := w.k.Store().Get(w.ctx, knowledge.Entities, src)
	if err != nil {
		return err
	}
	if err := w.k.MergeEntities(w.ctx, src, target, "human", reviewer); err != nil {
		return err
	}
	if err := w.r.SetTag(w.ctx, "entity", target, "REVIEWED", reviewer); err != nil {
		return err
	}
	if row == nil {
		return nil
	}
	for _, n := range append([]string{store.Str(row, "name")}, strList(row["aliases"])...) {
		if _, err := w.r.AddRule(w.ctx, "must_link", map[string]any{"name": n, "entity_id": target}, reviewer,
			"review"); err != nil {
			return err
		}
	}
	return nil
}

// retypeMany answers POST /ui/entities/retype.
func (g *Gateway) retypeMany(c *call) (any, error) {
	var body struct {
		IDs      []string `json:"ids"`
		ClassID  string   `json:"class_id"`
		Reviewer string   `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	k, err := g.D.K(c.ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range body.IDs {
		if _, err := k.Retype(c.ctx, id, body.ClassID, body.Reviewer); err != nil {
			return nil, err
		}
		if _, err := k.Revalidate(c.ctx); err != nil {
			return nil, err
		}
	}
	return map[string]any{"retyped": len(body.IDs), "class_id": body.ClassID}, nil
}

// notDuplicate answers POST /ui/entities/not-duplicate.
func (g *Gateway) notDuplicate(c *call) (any, error) {
	var body struct {
		A        string `json:"a"`
		B        string `json:"b"`
		Reviewer string `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	a, err := w.k.Entity(c.ctx, body.A)
	if err != nil {
		return nil, err
	}
	b, err := w.k.Entity(c.ctx, body.B)
	if err != nil {
		return nil, err
	}
	if a == nil || b == nil {
		return nil, notFoundErr(map[bool]string{true: body.A, false: body.B}[a == nil])
	}
	for _, p := range [][2]store.Row{{a, b}, {b, a}} {
		if _, err := w.r.AddRule(c.ctx, "cannot_link", map[string]any{"a": extraction.NameKey(store.Str(p[0], "name")),
			"b": p[1]["id"]}, body.Reviewer, "review"); err != nil {
			return nil, err
		}
	}
	return map[string]any{"kept_apart": []any{a["id"], b["id"]}}, nil
}

// propLabel is the property label of a fact view.
func propLabel(f map[string]any) string {
	return str(f["property"].(map[string]any)["label"])
}
