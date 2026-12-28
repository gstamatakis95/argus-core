// The entity screens of the workbench: the filtered list with its facets, one entity with its facts, documents,
// likely duplicates and history, and a person's edits (rename, aliases, add, merge, retype, keep apart).

package rest

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// entityQuery filters the entity list.
type entityQuery struct {
	q, classID, review, sort string
	offset, limit            int
	// fold leaves out the numbered things of a class that has many, unless a name or a class is asked for. Then it says
	// what they are about.
	fold bool
}

// entitiesRoute answers GET /ui/entities.
func (g *API) entitiesRoute(c *call) (any, error) {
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
		sort: c.q("sort", "name"), offset: offset, limit: min(limit, mostRows), fold: c.qbool("fold", false)})
}

// entityCounts are the live facts, and how many of them and which documents name every entity.
func (w *wb) entityCounts() ([]store.Row, map[string]int, map[string]map[string]bool, error) {
	facts, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"), expr.Asc("created_at"),
		expr.Asc("id"))
	if err != nil {
		return nil, nil, nil, err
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
		return nil, nil, nil, err
	}
	ndocs := map[string]map[string]bool{}
	for _, m := range ms {
		e := store.Str(m, "entity_id")
		if ndocs[e] == nil {
			ndocs[e] = map[string]bool{}
		}
		ndocs[e][store.Str(m, "doc_id")] = true
	}
	return facts, nfacts, ndocs, nil
}

// nameMatches says whether a folded query is in an entity's name or aliases.
func nameMatches(e store.Row, ql string) bool {
	if ql == "" || strings.Contains(textutil.Fold(store.Str(e, "name")), ql) {
		return true
	}
	for _, a := range strList(e["aliases"]) {
		if strings.Contains(textutil.Fold(a), ql) {
			return true
		}
	}
	return false
}

// entityListPage is one page of the entity list with the facets of the whole list. Folded are the classes whose
// numbered things were left out, and Common is what the things of such a class share.
type entityListPage struct {
	Total  int            `json:"total"`
	Items  []listedEntity `json:"items"`
	Facets entityFacets   `json:"facets"`
	Folded []foldedClass  `json:"folded,omitempty"`
	Common []link         `json:"common,omitempty"`
}

// entityFacets counts the entities of a list by review tag and by class.
type entityFacets struct {
	Review map[string]int `json:"review"`
	Class  []facet        `json:"class"`
}

// listedEntity is an entity in a list, with how many live facts and documents name it. About says what one with a
// number for a name is about.
type listedEntity struct {
	factview.Entity
	Aliases   []string   `json:"aliases"`
	Status    string     `json:"status"`
	Review    string     `json:"review"`
	Locked    bool       `json:"locked"`
	Origin    loose.Text `json:"origin"`
	Facts     int        `json:"facts"`
	Documents int        `json:"documents"`
	CreatedAt loose.Text `json:"created_at"`
	About     string     `json:"about,omitempty"`
}

// entities is the entity list with its review and class facets.
func (w *wb) entities(q entityQuery) (*entityListPage, error) {
	facts, nfacts, ndocs, err := w.entityCounts()
	if err != nil {
		return nil, err
	}
	tags, classes, text := search.TagSet(q.review), w.c.Schema.Family(q.classID), foldQuery(q.q)
	found, byReview, byClass := []listedEntity{}, &counter{}, &counter{}
	for _, e := range w.ents {
		if store.Str(e, "status") == "merged" || !nameMatches(e, text) {
			continue
		}
		tag, cid := w.tagOf(e), store.Str(e, "class_id")
		inClass, inReview := classes == nil || classes[cid], len(tags) == 0 || tags[tag]
		if inClass {
			byReview.add(tag)
		}
		if inReview {
			byClass.add(cid)
		}
		if inClass && inReview {
			id := store.Str(e, "id")
			found = append(found, listedEntity{Entity: *w.c.Entity(e), Aliases: aliases(e),
				Status: store.Str(e, "status"), Review: tag, Locked: store.Bool(e, "locked"),
				Origin: loose.Text(store.Str(e, "origin")), Facts: nfacts[id], Documents: len(ndocs[id]),
				CreatedAt: loose.Text(store.Str(e, "created_at"))})
		}
	}
	sortEntities(found, q.sort)
	out := &entityListPage{Items: found,
		Facets: entityFacets{Review: byReview.dict(), Class: byClass.facets(w.label)}}
	if q.fold {
		w.foldList(out, facts, q.q == "" && q.classID == "")
	}
	out.Total, out.Items = len(out.Items), page(out.Items, q.offset, q.limit)
	return out, nil
}

// aliases are the other names of an entity, never nil.
func aliases(e store.Row) []string {
	if as := store.Strings(e, "aliases"); as != nil {
		return as
	}
	return []string{}
}

// sortEntities orders the entity list as the sort key asks, by name when it is unknown.
func sortEntities(es []listedEntity, key string) {
	byName := func(a, b listedEntity) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) }
	order, ok := map[string]func(a, b listedEntity) int{
		"facts":     func(a, b listedEntity) int { return cmp.Compare(b.Facts, a.Facts) },
		"documents": func(a, b listedEntity) int { return cmp.Compare(b.Documents, a.Documents) },
		"recent":    func(a, b listedEntity) int { return cmp.Compare(b.CreatedAt, a.CreatedAt) },
		"class":     func(a, b listedEntity) int { return cmp.Or(cmp.Compare(a.Class, b.Class), byName(a, b)) },
	}[key]
	if !ok {
		order = byName
	}
	slices.SortStableFunc(es, order)
}

// entity answers GET /ui/entities/{id}.
func (g *API) entity(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	e := w.c.Resolve(c.path("id"))
	if e == nil {
		return nil, notFoundErr(c.path("id"))
	}
	return w.entityPage(e)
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
	out := map[string]any{"id": id, "name": e["name"], "aliases": aliases(e), "class_id": e["class_id"],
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
	for _, a := range slices.Backward(anc) {
		out = append(out, map[string]any{"id": a, "label": w.label(a)})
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
func (w *wb) entityFacts(rows []store.Row) ([]factview.Cited, error) {
	facts, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(facts, func(a, b factview.Cited) int {
		if a.Live() != b.Live() {
			return map[bool]int{true: -1, false: 1}[a.Live()]
		}
		return cmp.Or(cmp.Compare(a.Property.Label, b.Property.Label), cmp.Compare(a.ValidFrom, b.ValidFrom))
	})
	return facts, nil
}

// entityDocs are the documents that name an entity, most mentions first.
func (w *wb) entityDocs(id string) ([]map[string]any, error) {
	titles, err := w.docs()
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
	apart, err := w.k.KeptApart(w.ctx)
	if err != nil {
		return nil, err
	}
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	namesA := append([]string{store.Str(e, "name")}, strList(e["aliases"])...)
	out := []map[string]any{}
	for _, other := range w.ents {
		oid, ocid := store.Str(other, "id"), store.Str(other, "class_id")
		if oid == id || store.Str(other, "status") != "active" ||
			!knowledge.SameNumbers(store.Str(e, "name"), store.Str(other, "name")) {
			continue
		}
		if apart[[2]string{textutil.EntityKey(store.Str(e, "name")), oid}] ||
			apart[[2]string{textutil.EntityKey(store.Str(other, "name")), id}] {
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
			best = math.Max(best, knowledge.SeqRatio(strings.ToLower(x), strings.ToLower(y)))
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
		human := store.Str(r, "author_kind") == "human" && ids[loose.String(op["id"])]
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

// check refuses names that are too long.
func (p entityPatch) check() error {
	return knowledge.CheckNames(append([]string{basic.Deref(p.Name)}, basic.Deref(p.Aliases)...)...)
}

// patchEntity answers PATCH /ui/entities/{id}: a rename keeps the old name as an alias, and both are rules.
func (g *API) patchEntity(c *call) (any, error) {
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
	effective, err := pastDay(body.Effective)
	if err != nil {
		return nil, err
	}
	if err := body.check(); err != nil {
		return nil, err
	}
	vals, op, names := entityEdit(e, body)
	if vals == nil {
		return map[string]any{"id": e["id"], "changed": false}, nil
	}
	why := "set aliases"
	if _, ok := vals["name"]; ok {
		why = "rename entity"
	}
	if err := knowledge.Yields(c.ctx, e); err != nil {
		return nil, err
	}
	vals["locked"] = !access.ByAgent(c.ctx)
	actx := w.k.Store().Acting(c.ctx, "human", body.Reviewer, why, false)
	err = w.k.Store().InTx(actx, func(ctx context.Context) error {
		if _, err := w.k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", e["id"]), effective, vals); err != nil {
			return err
		}
		return w.logABox(ctx, op, body.Reviewer)
	})
	if err != nil {
		return nil, err
	}
	if err := w.keepNames(c.ctx, store.Str(e, "id"), names, body.Reviewer); err != nil {
		return nil, err
	}
	return map[string]any{"id": e["id"], "changed": true}, nil
}

// keepNames makes rules of the names a person gave an entity, and marks it as reviewed.
func (w *wb) keepNames(ctx context.Context, id string, names []string, by string) error {
	for _, n := range names {
		if _, err := w.r.AddRule(ctx, "must_link", map[string]any{"name": n, "entity_id": id}, by,
			"review"); err != nil {
			return err
		}
	}
	return w.r.SetTag(ctx, "entity", id, "REVIEWED", by)
}

// pastDay normalises the day a change took effect in the world, which has to have come.
func pastDay(v string) (string, error) {
	t, err := bitemporal.NormTime(v)
	if err != nil {
		return "", status(400, "effective: %v", err)
	}
	if t != "" && startsBefore(bitemporal.Today(), t) {
		return "", status(400, "effective must not be in the future")
	}
	return t, nil
}

// entityEdit works out the new values and the log op of a patch, nil when nothing changes, and the names that always
// mean this entity from then on.
func entityEdit(e store.Row, body entityPatch) (store.Row, map[string]any, []string) {
	if n := body.Name; n != nil && strings.TrimSpace(*n) != "" && strings.TrimSpace(*n) != store.Str(e, "name") {
		return renameEdit(e, body)
	}
	return aliasEdit(e, body)
}

// renameEdit is a rename: the old name stays an alias, and the new name always means this entity.
func renameEdit(e store.Row, body entityPatch) (store.Row, map[string]any, []string) {
	old := store.Str(e, "name")
	name := strings.TrimSpace(*body.Name)
	aliases := strList(e["aliases"])
	if body.Aliases != nil {
		aliases = append([]string(nil), *body.Aliases...)
	}
	if textutil.NormName(old) != textutil.NormName(name) && !slices.Contains(aliases, old) {
		aliases = append(aliases, old)
	}
	var keep []string
	for _, a := range aliases {
		if textutil.NormName(a) != textutil.NormName(name) {
			keep = append(keep, a)
		}
	}
	return store.Row{"name": name, "norm": textutil.NormName(name), "aliases": anyList(keep)},
		map[string]any{"op": "rename_entity", "id": e["id"], "from": old, "to": name}, []string{name}
}

// aliasEdit sets the aliases, each always meaning this entity, nil when nothing changes.
func aliasEdit(e store.Row, body entityPatch) (store.Row, map[string]any, []string) {
	if body.Aliases == nil || equalStrings(*body.Aliases, strList(e["aliases"])) {
		return nil, nil, nil
	}
	var clean []string
	for _, a := range *body.Aliases {
		a = strings.TrimSpace(a)
		if a != "" && textutil.NormName(a) != store.Str(e, "norm") && !slices.Contains(clean, a) {
			clean = append(clean, a)
		}
	}
	return store.Row{"aliases": anyList(clean)}, map[string]any{"op": "set_aliases", "id": e["id"],
		"aliases": anyList(clean)}, clean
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
func (w *wb) logABox(ctx context.Context, op map[string]any, author string) error {
	_, err := w.k.Store().Insert(ctx, knowledge.Oplog, store.Row{"layer": "abox", "op": op,
		"author_kind": access.Hand(ctx), "author": author, "version": "", "created_at": store.NowOf(ctx)})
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
func (g *API) addEntity(c *call) (any, error) {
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
	if err := cmp.Or(knowledge.CheckClass(ontoview.View{O: w.o}, body.ClassID),
		knowledge.CheckNames(append([]string{name}, body.Aliases...)...)); err != nil {
		return nil, err
	}
	vf, err := bitemporal.NormTime(body.ValidFrom)
	if err != nil {
		return nil, status(400, "%v", err)
	}
	vt, err := bitemporal.NormTime(body.ValidTo)
	if err != nil {
		return nil, status(400, "%v", err)
	}
	if err := checkSpan(vf, vt); err != nil {
		return nil, err
	}
	id, err := w.addNew(knowledge.NewEntity{ClassID: body.ClassID, Name: name, Origin: access.Hand(c.ctx),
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

// addNew adds an entity unless its class has one of that name. Whoever adds the same name at the same time waits, and
// is told that it is there.
func (w *wb) addNew(e knowledge.NewEntity) (string, error) {
	var id string
	key, st := textutil.EntityKey(e.Name), w.k.Store()
	err := st.Exclusive(w.ctx, "add entity:"+e.ClassID+":"+key, func(ctx context.Context) error {
		there, err := st.Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", e.ClassID),
			expr.Eq("status", "active"))})
		if err != nil {
			return err
		}
		for _, x := range there {
			if textutil.EntityKey(store.Str(x, "name")) == key {
				return status(400, "“%s” already exists in this class", store.Str(x, "name"))
			}
		}
		id, err = w.k.AddEntity(ctx, e)
		return err
	})
	return id, err
}

// mergeMany answers POST /ui/entities/merge. Each merge is recorded, so that it can be undone.
func (g *API) mergeMany(c *call) (any, error) {
	var body struct {
		Target   string   `json:"target"`
		Sources  []string `json:"sources"`
		Reviewer string   `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	done := []string{}
	for _, src := range body.Sources {
		if src != body.Target {
			done = append(done, src)
		}
	}
	fit, err := g.mergeInto(c.ctx, body.Target, done, body.Reviewer)
	if err != nil {
		return nil, err
	}
	return map[string]any{"merged": done, "into": body.Target, "revalidation": fit}, nil
}

// mergeInto merges entities into one and counts the facts that fit the ontology or each other differently now.
func (g *API) mergeInto(ctx context.Context, target string, sources []string, reviewer string) (map[string]int,
	error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	dst, err := k.Entity(ctx, target)
	if err != nil {
		return nil, err
	}
	part := knowledge.Part{Entities: append([]string{target, cmp.Or(store.Str(dst, "id"), target)}, sources...)}
	var fit map[string]int
	err = g.d.Together(ctx, func(ctx context.Context) error {
		fit, err = r.Refit(ctx, part, func(ctx context.Context) error {
			_, err := k.MergeByPerson(ctx, target, sources, reviewer)
			return err
		})
		return err
	})
	return fit, err
}

// retypeMany answers POST /ui/entities/retype. All of them move, or none when one cannot.
func (g *API) retypeMany(c *call) (any, error) {
	var body struct {
		IDs      []string `json:"ids"`
		ClassID  string   `json:"class_id"`
		Reviewer string   `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	err = g.d.Together(c.ctx, func(ctx context.Context) error {
		for _, id := range body.IDs {
			if _, err := k.Retype(ctx, id, body.ClassID, body.Reviewer); err != nil {
				return err
			}
		}
		_, err := k.Revalidate(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"retyped": len(body.IDs), "class_id": body.ClassID}, nil
}

// notDuplicate answers POST /ui/entities/not-duplicate.
func (g *API) notDuplicate(c *call) (any, error) {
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
		if _, err := w.r.AddRule(c.ctx, "cannot_link", map[string]any{"a": textutil.EntityKey(store.Str(p[0], "name")),
			"b": p[1]["id"]}, body.Reviewer, "review"); err != nil {
			return nil, err
		}
	}
	return map[string]any{"kept_apart": []any{a["id"], b["id"]}}, nil
}
