// The calls that browse the graph: entities, facts, sources, the instance graph itself, one place in it,
// what is folded because it only differs by a number, and SPARQL.

package rest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	workbenchv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/workbench/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// entityQuery filters the entity list.
type entityQuery struct {
	q, classID, review, sort string
	offset, limit            int
	// fold leaves out the numbered things of a class that has many, unless a name or a class is asked for. Then it says
	// what they are about.
	fold   bool
	usable bool // none that waits or was rejected
}

// inUse tells whether a file of a list leaves out what waits or was rejected: not when it asks for what was rejected.
func inUse(review string) bool {
	return !search.TagSet(review)["REJECTED"]
}

// listEntities answers ListEntities.
func (g *API) listEntities(ctx context.Context, m *knowledgev1.ListEntitiesRequest) (any, error) {
	offset := int(m.GetOffset())
	limit := cmp.Or(int(m.GetLimit()), 50)
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	return w.entities(entityQuery{q: m.GetQ(), classID: m.GetClassId(), review: m.GetReview(),
		sort: cmp.Or(m.GetSort(), "name"), offset: offset, limit: min(limit, mostRows), fold: m.GetFold()})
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
	knowledge.EntityView
	Aliases   []string   `json:"aliases"`
	Status    string     `json:"status"`
	Review    string     `json:"review"`
	Locked    bool       `json:"locked"`
	Origin    basic.Text `json:"origin"`
	Facts     int        `json:"facts"`
	Documents int        `json:"documents"`
	CreatedAt basic.Text `json:"created_at"`
	About     string     `json:"about,omitempty"`
}

// entities is the entity list with its review and class facets.
func (w *wb) entities(q entityQuery) (*entityListPage, error) {
	if err := search.CheckTags(q.review); err != nil {
		return nil, err
	}
	facts, nfacts, ndocs, err := w.entityCounts()
	if err != nil {
		return nil, err
	}
	tags, classes, text := search.TagSet(q.review), w.c.Schema.Family(q.classID), foldQuery(q.q)
	found, byReview, byClass := []listedEntity{}, &counter{}, &counter{}
	for _, e := range w.ents {
		if !q.lists(e, text) {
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
			found = append(found, listedEntity{EntityView: *w.c.Entity(e), Aliases: aliases(e),
				Status: store.Str(e, "status"), Review: tag, Locked: store.Bool(e, "locked"),
				Origin: basic.Text(store.Str(e, "origin")), Facts: nfacts[id], Documents: len(ndocs[id]),
				CreatedAt: basic.Text(store.Str(e, "created_at"))})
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

// lists tells whether an entity belongs in the list before its facets are looked at: it is still there, may be used
// when only such ones are asked for, and has the text in a name.
func (q entityQuery) lists(e store.Row, text string) bool {
	gone := slices.Contains([]string{"merged", knowledge.Orphaned}, store.Str(e, "status"))
	return !gone && (!q.usable || !knowledge.IsAside(e)) && nameMatches(e, text)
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

// getEntity answers GetEntity.
func (g *API) getEntity(ctx context.Context, w *wb, m *knowledgev1.GetEntityRequest) (any, error) {
	e := w.c.Resolve(m.GetId())
	if e == nil {
		return nil, notFoundErr(m.GetId())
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
	lacks, err := w.missingOn(e, rows)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": id, "name": e["name"], "aliases": aliases(e), "class_id": e["class_id"],
		"missing": lacks, "class": w.className(store.Str(e, "class_id")),
		"class_path": w.classPath(store.Str(e, "class_id")),
		"status":     e["status"], "review": w.tagOf(e), "reviewed_by": nil, "reviewed_at": nil,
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
func (w *wb) entityFacts(rows []store.Row) ([]knowledge.Cited, error) {
	facts, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(facts, func(a, b knowledge.Cited) int {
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
		docs[did]["surface"] = basic.Anys(s)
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
			best = math.Max(best, textutil.Similarity(strings.ToLower(x), strings.ToLower(y)))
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
	rows, err := w.rows(knowledge.Oplog, nil, expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		op := store.Map(r, "op")
		human := store.Str(r, "author_kind") == "human" && ids[basic.String(op["id"])]
		if !touches(op, id, "id", "target", "source") && !human {
			continue
		}
		out = append(out, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label), "author": r["author"],
			"author_kind": r["author_kind"], "at": r["created_at"]})
	}
	return out, nil
}

// textsOf are the texts of a list that a request may leave out.
func textsOf(l *structpb.ListValue) []string {
	var out []string
	for _, v := range l.GetValues() {
		out = append(out, v.GetStringValue())
	}
	return out
}

// editEntity answers EditEntity: a rename keeps the old name as an alias, and both are rules.
func (g *API) editEntity(ctx context.Context, w *wb, m *knowledgev1.EditEntityRequest) (any, error) {
	e, err := w.k.Entity(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, notFoundErr(m.GetId())
	}
	effective, err := pastDay(m.GetEffective())
	if err != nil {
		return nil, err
	}
	names := textsOf(m.GetAliases())
	if err := knowledge.CheckNames(append([]string{m.GetName()}, names...)...); err != nil {
		return nil, err
	}
	vals, op, keep := entityEdit(e, m.GetName(), names, m.Aliases != nil)
	if vals == nil {
		return map[string]any{"id": e["id"], "changed": false}, nil
	}
	why := "set aliases"
	if _, ok := vals["name"]; ok {
		why = "rename entity"
	}
	if err := knowledge.Yields(ctx, e); err != nil {
		return nil, err
	}
	vals["locked"] = !access.ByAgent(ctx)
	actx := w.k.Store().Acting(ctx, "human", m.GetReviewer(), why, false)
	err = w.k.Store().InTx(actx, func(ctx context.Context) error {
		if _, err := w.k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", e["id"]), effective, vals); err != nil {
			return err
		}
		return w.logABox(ctx, op, m.GetReviewer())
	})
	if err != nil {
		return nil, err
	}
	if err := w.keepNames(ctx, store.Str(e, "id"), keep, m.GetReviewer()); err != nil {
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
		return "", fault.Invalid("effective: %v", err)
	}
	if t != "" && startsBefore(bitemporal.Today(), t) {
		return "", fault.Invalid("effective must not be in the future")
	}
	return t, nil
}

// entityEdit works out the new values and the log op of a patch, nil when nothing changes, and the names that always
// mean this entity from then on.
func entityEdit(e store.Row, name string, names []string, listed bool) (store.Row, map[string]any, []string) {
	if n := strings.TrimSpace(name); n != "" && n != store.Str(e, "name") {
		return renameEdit(e, n, names, listed)
	}
	return aliasEdit(e, names, listed)
}

// renameEdit is a rename: the old name stays an alias, and the new name always means this entity.
func renameEdit(e store.Row, name string, names []string, listed bool) (store.Row, map[string]any, []string) {
	old := store.Str(e, "name")
	aliases := strList(e["aliases"])
	if listed {
		aliases = slices.Clone(names)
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
	return store.Row{"name": name, "norm": textutil.NormName(name), "aliases": basic.Anys(keep)},
		map[string]any{"op": "rename_entity", "id": e["id"], "from": old, "to": name}, []string{name}
}

// aliasEdit sets the aliases, each always meaning this entity, nil when nothing changes.
func aliasEdit(e store.Row, names []string, listed bool) (store.Row, map[string]any, []string) {
	if !listed || slices.Equal(names, strList(e["aliases"])) {
		return nil, nil, nil
	}
	var clean []string
	for _, a := range names {
		a = strings.TrimSpace(a)
		if a != "" && textutil.NormName(a) != store.Str(e, "norm") && !slices.Contains(clean, a) {
			clean = append(clean, a)
		}
	}
	return store.Row{"aliases": basic.Anys(clean)}, map[string]any{"op": "set_aliases", "id": e["id"],
		"aliases": basic.Anys(clean)}, clean
}

// logABox appends a person's op to the ABox log.
func (w *wb) logABox(ctx context.Context, op map[string]any, author string) error {
	_, err := w.k.Store().Insert(ctx, knowledge.Oplog, store.Row{"op": op,
		"author_kind": access.Hand(ctx), "author": author, "version": "", "created_at": store.NowOf(ctx)})
	return err
}

// addEntity answers AddEntity.
func (g *API) addEntity(ctx context.Context, w *wb, m *knowledgev1.AddEntityRequest) (any, error) {
	name := strings.TrimSpace(m.GetName())
	view := knowledge.OntologyView{O: w.o}
	class, ok := view.Class(m.GetClassId())
	if !ok || name == "" {
		return nil, fault.Invalid("a name and an existing class are required")
	}
	if err := cmp.Or(knowledge.CheckClass(view, class.ID), knowledge.Stays(ctx, class.Leaves),
		knowledge.CheckNames(append([]string{name}, m.GetAliases()...)...)); err != nil {
		return nil, err
	}
	vf, err := bitemporal.NormTime(m.GetValidFrom())
	if err != nil {
		return nil, fault.Invalid("%v", err)
	}
	vt, err := bitemporal.NormTime(m.GetValidTo())
	if err != nil {
		return nil, fault.Invalid("%v", err)
	}
	if err := checkSpan(vf, vt); err != nil {
		return nil, err
	}
	id, err := w.addNew(knowledge.NewEntity{ClassID: m.GetClassId(), Name: name, Origin: access.Hand(ctx),
		Aliases: m.GetAliases(), Author: m.GetReviewer(), ValidFrom: vf, ValidTo: vt})
	if err != nil {
		return nil, err
	}
	if _, err := w.r.AddRule(ctx, "type_example", map[string]any{"name": name, "class": m.GetClassId()},
		m.GetReviewer(), "review"); err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

// addNew adds an entity unless its class has one of that name. Whoever adds the same name at the same time waits, and
// is told that it is there. One that waits for its fixed list is put on it when a person adds the name.
func (w *wb) addNew(e knowledge.NewEntity) (string, error) {
	var id string
	key, st := textutil.EntityKey(e.Name), w.k.Store()
	err := st.Exclusive(w.ctx, "add entity:"+e.ClassID+":"+key, func(ctx context.Context) error {
		there, err := st.Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", e.ClassID),
			knowledge.Present)})
		if err != nil {
			return err
		}
		for _, x := range there {
			if textutil.EntityKey(store.Str(x, "name")) != key {
				continue
			}
			if id = store.Str(x, "id"); store.Str(x, "status") == knowledge.Waiting && !access.ByAgent(w.ctx) {
				return w.k.ReviewEntity(ctx, id, "ACCEPTED", e.Author, "added by a person")
			}
			return fault.Invalid("“%s” already exists in this class", store.Str(x, "name"))
		}
		id, err = w.k.AddEntity(ctx, e)
		return err
	})
	return id, err
}

// mergeEntities answers MergeEntities. Each merge is recorded, so that it can be undone.
func (g *API) mergeEntities(ctx context.Context, m *knowledgev1.MergeEntitiesRequest) (any, error) {
	done := []string{}
	for _, src := range m.GetSources() {
		if src != m.GetTarget() {
			done = append(done, src)
		}
	}
	into, fit, err := g.mergeInto(ctx, m.GetTarget(), done, m.GetReviewer())
	if err != nil {
		return nil, err
	}
	return map[string]any{"merged": done, "into": into, "revalidation": fit}, nil
}

// mergeInto merges entities into one, says which one is left, and counts the facts that fit the ontology or each other
// differently now.
func (g *API) mergeInto(ctx context.Context, target string, sources []string, reviewer string) (into string,
	fit map[string]int, err error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return "", nil, err
	}
	dst, err := k.Entity(ctx, target)
	if err != nil {
		return "", nil, err
	}
	part := knowledge.Part{Entities: append([]string{target, cmp.Or(store.Str(dst, "id"), target)}, sources...)}
	err = g.d.Together(ctx, func(ctx context.Context) error {
		fit, err = r.Refit(ctx, part, func(ctx context.Context) error {
			done, err := k.MergeByPerson(ctx, target, sources, reviewer)
			if err == nil {
				into = store.Str(done.Survivor, "id")
			}
			return err
		})
		return err
	})
	return into, fit, err
}

// retypeEntities answers RetypeEntities. All of them move, or none when one cannot.
func (g *API) retypeEntities(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.RetypeEntitiesRequest) (
	any, error) {
	err := g.d.Together(ctx, func(ctx context.Context) error {
		for _, id := range m.GetIds() {
			if _, err := k.Retype(ctx, id, m.GetClassId(), m.GetReviewer()); err != nil {
				return err
			}
		}
		_, err := k.Revalidate(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"retyped": len(m.GetIds()), "class_id": m.GetClassId()}, nil
}

// keepEntitiesApart answers KeepEntitiesApart.
func (g *API) keepEntitiesApart(ctx context.Context, w *wb, m *knowledgev1.KeepEntitiesApartRequest) (any, error) {
	a, err := w.k.Entity(ctx, m.GetA())
	if err != nil {
		return nil, err
	}
	b, err := w.k.Entity(ctx, m.GetB())
	if err != nil {
		return nil, err
	}
	if a == nil || b == nil {
		return nil, notFoundErr(map[bool]string{true: m.GetA(), false: m.GetB()}[a == nil])
	}
	for _, p := range [][2]store.Row{{a, b}, {b, a}} {
		if _, err := w.r.AddRule(ctx, "cannot_link", map[string]any{"a": textutil.EntityKey(store.Str(p[0], "name")),
			"b": p[1]["id"]}, m.GetReviewer(), "review"); err != nil {
			return nil, err
		}
	}
	return map[string]any{"kept_apart": []any{a["id"], b["id"]}}, nil
}

// The fact screens of the workbench: the filtered fact list with its facets, one fact, and a person's correction or
// new fact.

// factQuery filters the fact list.
type factQuery struct {
	q, review, state, propertyID, classID, entityID, docID, sort string
	flagged                                                      *bool
	minConf, maxConf                                             *float64
	offset, limit                                                int
	usable                                                       bool // no facts about what waits or was rejected
}

// listFacts answers ListFacts.
func (g *API) listFacts(ctx context.Context, w *wb, m *knowledgev1.ListFactsRequest) (any, error) {
	return w.facts(factQueryOf(m))
}

// factQueryOf reads the fact filters of a request.
func factQueryOf(m *knowledgev1.ListFactsRequest) factQuery {
	return factQuery{q: m.GetQ(), review: m.GetReview(), state: cmp.Or(m.GetState(), "live"),
		propertyID: m.GetPropertyId(), classID: m.GetClassId(), entityID: m.GetEntityId(), docID: m.GetDocId(),
		sort: cmp.Or(m.GetSort(), "recent"), flagged: m.Flagged, minConf: m.MinConf, maxConf: m.MaxConf,
		offset: int(m.GetOffset()), limit: min(cmp.Or(int(m.GetLimit()), 50), mostRows)}
}

// factWhere is the store filter of a fact query.
func (w *wb) factWhere(q factQuery) (expr.Expr, error) {
	var where []expr.Expr
	if q.propertyID != "" {
		where = append(where, expr.Eq("property_id", q.propertyID))
	}
	if q.entityID != "" {
		where = append(where, expr.Or(expr.Eq("subject_id", q.entityID), expr.Eq("object_id", q.entityID)))
	}
	if q.docID != "" {
		evs, err := w.rows(knowledge.Evidence, expr.Eq("doc_id", q.docID))
		if err != nil {
			return nil, err
		}
		ids := []string{}
		for _, e := range evs {
			ids = append(ids, store.Str(e, "target_id"))
		}
		where = append(where, expr.In("id", ids...))
	}
	return expr.And(where...), nil
}

// keep says whether a fact passes the class, flag, confidence and text filters.
func (q factQuery) keep(f knowledge.FactView, classes map[string]bool, text string) bool {
	switch {
	case q.usable && f.Aside, !f.TouchesClass(classes), q.flagged != nil && f.Flagged != *q.flagged,
		q.minConf != nil && f.Confidence < *q.minConf, q.maxConf != nil && f.Confidence > *q.maxConf:
		return false
	}
	return search.Mentions(f, text)
}

// factPage is one page of the fact list with the facets of the whole list.
type factPage struct {
	Total  int          `json:"total"`
	Items  []listedFact `json:"items"`
	Facets factFacets   `json:"facets"`
}

// factFacets counts the facts of a list by review tag and by property.
type factFacets struct {
	Review   map[string]int `json:"review"`
	Property []facet        `json:"property"`
}

// facet is how many items of a list have one class or property.
type facet struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	N     int    `json:"n"`
}

// listedFact is a fact in a list, with the open review item about it.
type listedFact struct {
	knowledge.Cited
	OpenItem *openItem `json:"open_item"`
}

// openItem names an open review item.
type openItem struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// facts is the fact list with its review and property facets.
func (w *wb) facts(q factQuery) (*factPage, error) {
	if err := cmp.Or(search.CheckTags(q.review), search.CheckState(q.state)); err != nil {
		return nil, err
	}
	where, err := w.factWhere(q)
	if err != nil {
		return nil, err
	}
	rows, err := w.rows(knowledge.Assertions, where, expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	tags, classes, text := search.TagSet(q.review), w.c.Schema.Family(q.classID), foldQuery(q.q)
	states := search.StateSet(q.state, tags)
	var facts []knowledge.FactView
	byReview, byProperty := &counter{}, &counter{}
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := w.c.Fact(a)
		if !q.keep(f, classes, text) {
			continue
		}
		byReview.add(f.Review)
		if len(tags) == 0 || tags[f.Review] {
			byProperty.add(f.Property.ID)
			facts = append(facts, f)
		}
	}
	sortFacts(facts, q.sort)
	items, err := w.listed(page(facts, q.offset, q.limit))
	if err != nil {
		return nil, err
	}
	return &factPage{Total: len(facts), Items: items,
		Facets: factFacets{Review: byReview.dict(), Property: byProperty.facets(w.label)}}, nil
}

// foldQuery is a typed search text as names are matched against it.
func foldQuery(q string) string {
	return strings.TrimSpace(textutil.Fold(q))
}

// factOrders are the sort keys of the fact list. A minus before one turns it around.
var factOrders = map[string]func(a, b knowledge.FactView) int{
	"recent":     func(a, b knowledge.FactView) int { return cmp.Compare(b.CreatedAt, a.CreatedAt) },
	"confidence": func(a, b knowledge.FactView) int { return cmp.Compare(a.Confidence, b.Confidence) },
	"property":   func(a, b knowledge.FactView) int { return cmp.Compare(a.Property.Label, b.Property.Label) },
	"subject": func(a, b knowledge.FactView) int {
		return cmp.Compare(strings.ToLower(a.SubjectName()), strings.ToLower(b.SubjectName()))
	},
}

// sortFacts orders the fact list as the sort key asks, the newest first when the key is unknown.
func sortFacts(facts []knowledge.FactView, key string) {
	name, down := strings.CutPrefix(key, "-")
	order, ok := factOrders[name]
	if !ok {
		order, down = factOrders["recent"], false
	}
	slices.SortStableFunc(facts, func(a, b knowledge.FactView) int {
		if down {
			return order(b, a)
		}
		return order(a, b)
	})
}

// listed adds the evidence and the open review item to each fact of a page.
func (w *wb) listed(facts []knowledge.FactView) ([]listedFact, error) {
	out := make([]listedFact, len(facts))
	if len(facts) == 0 {
		return out, nil
	}
	cited, err := w.x.Cite(w.ctx, facts)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = f.ID
	}
	items, err := w.reviewRows(review.Items, expr.And(review.InState(review.StateOpen), expr.In("target_id", ids...)))
	if err != nil {
		return nil, err
	}
	open := map[string]*openItem{}
	for _, it := range items {
		open[store.Str(it, "target_id")] = &openItem{ID: store.Str(it, "id"), Kind: store.Str(it, "kind")}
	}
	for i, f := range cited {
		out[i] = listedFact{Cited: f, OpenItem: open[f.ID]}
	}
	return out, nil
}

// getFact answers GetFact.
func (g *API) getFact(ctx context.Context, w *wb, m *knowledgev1.GetFactRequest) (any, error) {
	f, err := w.x.Fact(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, notFoundErr(m.GetId())
	}
	return f, nil
}

// editFact answers EditFact.
func (g *API) editFact(ctx context.Context, w *wb, m *knowledgev1.EditFactRequest) (any, error) {
	fid := m.GetId()
	a, err := w.k.Store().Get(ctx, knowledge.Assertions, fid)
	if err != nil {
		return nil, err
	}
	if err := w.checkEdit(fid, a, m.GetEdit().AsMap()); err != nil {
		return nil, err
	}
	res, err := w.applyEdit(a, m)
	if err != nil {
		return nil, err
	}
	_, err = w.r.Store().Update(ctx, review.Items,
		expr.And(expr.Eq("target_id", fid), review.InState(review.StateOpen)),
		"", store.Row{"status": "edited", "decided_by": m.GetReviewer(), "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	_, err = w.k.Revalidate(ctx)
	return res, err
}

// checkEdit refuses an edit of a missing or ended fact, an unknown property, or an object fact with no end.
func (w *wb) checkEdit(fid string, a store.Row, edit map[string]any) error {
	if a == nil {
		return notFoundErr(fid)
	}
	switch s := store.Str(a, "status"); s {
	case "rejected", "retracted", "superseded":
		return fault.Invalid("this fact is %s and can no longer be edited", s)
	}
	pid := store.Str(a, "property_id")
	if v, ok := edit["property_id"]; ok {
		pid = basic.Show(v)
	}
	p, ok := w.o.Properties[pid]
	if !ok {
		return notFoundErr(pid)
	}
	oid := basic.String(edit["object_id"])
	if p.Kind == "object" && oid == "" && store.Str(a, "object_id") == "" {
		return fault.Invalid("choose the entity this fact points to")
	}
	if oid != "" {
		e, err := w.k.Entity(w.ctx, oid)
		if err != nil {
			return err
		}
		if e == nil {
			return notFoundErr(oid)
		}
	}
	return nil
}

// applyEdit is review._edit: retype the subject if asked, then accept the fact as it is or correct it.
func (w *wb) applyEdit(a store.Row, m *knowledgev1.EditFactRequest) (map[string]any, error) {
	e := m.GetEdit().AsMap()
	if sc := basic.String(e["subject_class"]); sc != "" {
		if _, err := w.k.Retype(w.ctx, store.Str(a, "subject_id"), sc, m.GetReviewer()); err != nil {
			return nil, err
		}
		if _, err := w.k.Revalidate(w.ctx); err != nil {
			return nil, err
		}
	}
	id := store.Str(a, "id")
	_, hp := e["property_id"]
	_, ho := e["object_id"]
	v, hv := e["value"]
	_, hs := e["assertion_status"]
	if !hp && !ho && !hv && !hs {
		return map[string]any{"assertion_id": id}, w.k.AcceptFact(w.ctx, id, m.GetReviewer(), "edit fact")
	}
	fe := knowledge.FactEdit{PropertyID: basic.String(e["property_id"]), ObjectID: basic.String(e["object_id"]),
		Value:    v,
		HasValue: hv, AssertionStatus: basic.String(e["assertion_status"])}
	nid, err := w.k.EditFact(w.ctx, id, fe, m.GetReviewer(), m.GetReason())
	return map[string]any{"assertion_id": nid}, err
}

// addFact answers AddFact: a person's statement, locked, taking its place on the timeline.
func (g *API) addFact(ctx context.Context, m *knowledgev1.AddFactRequest) (any, error) {
	m.AssertionStatus = cmp.Or(m.GetAssertionStatus(), "asserted")
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	row, err := w.newFact(m)
	if err != nil {
		return nil, err
	}
	ctx = w.k.Store().Acting(ctx, "human", m.GetReviewer(), "add fact", true)
	var fid string
	turn := "add fact:" + m.GetSubjectId() + ":" + m.GetPropertyId()
	err = w.k.Store().Exclusive(ctx, turn, func(ctx context.Context) error {
		if err := w.placeOnTimeline(ctx, m, row); err != nil {
			return err
		}
		fid, err = w.k.Store().Insert(ctx, knowledge.Assertions, row)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := w.r.SetTag(ctx, "fact", fid, "REVIEWED", m.GetReviewer()); err != nil {
		return nil, err
	}
	if err := w.logABox(ctx, map[string]any{"op": "assert", "id": fid, "manual": true}, m.GetReviewer()); err != nil {
		return nil, err
	}
	return map[string]any{"assertion_id": fid}, nil
}

// addFacts answers AddFacts: facts that an agent or a program read in documents, each with its quote.
func (g *API) addFacts(ctx context.Context, r *review.Review, m *knowledgev1.AddFactsRequest) (any, error) {
	facts := make([]review.FoundFact, 0, len(m.GetFacts()))
	for _, f := range m.GetFacts() {
		facts = append(facts, review.FoundFact{Subject: f.GetSubject(), SubjectClass: f.GetSubjectClass(),
			Property: f.GetProperty(), Object: f.GetObject().AsInterface(), ObjectClass: f.GetObjectClass(),
			ValidFrom: f.GetValidFrom(), ValidTo: f.GetValidTo(), AssertionStatus: f.GetAssertionStatus(),
			Quote: f.GetQuote(),
			DocID: f.GetDocId(), Confidence: f.GetConfidence()})
	}
	return r.AddFacts(ctx, facts, m.GetReviewer())
}

// newFact checks a new fact and builds its row (without its final valid_to and status).
func (w *wb) newFact(m *knowledgev1.AddFactRequest) (store.Row, error) {
	if err := cmp.Or(knowledge.CheckProperty(knowledge.OntologyView{O: w.o}, m.GetPropertyId()),
		knowledge.CheckStance(m.GetAssertionStatus())); err != nil {
		return nil, err
	}
	p := w.o.Properties[m.GetPropertyId()]
	s, err := w.k.Entity(w.ctx, m.GetSubjectId())
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, notFoundErr(m.GetSubjectId())
	}
	view := knowledge.OntologyView{O: w.o}
	def, _ := view.Property(p.ID)
	if err := cmp.Or(knowledge.Stays(w.ctx, def.Leaves),
		knowledge.CheckDomain(view, store.Str(s, "class_id"), def)); err != nil {
		return nil, err
	}
	row := store.Row{"subject_id": s["id"], "property_id": p.ID, "object_id": nil, "value": nil, "value_norm": nil,
		"assertion_status": m.GetAssertionStatus(), "confidence": knowledge.SureOf(w.ctx), "speaker": nil,
		"ontology_version": w.o.VersionString(), "origin": access.Hand(w.ctx), "locked": !access.ByAgent(w.ctx),
		"features": map[string]any{}, "run_id": nil}
	if m.GetNote() != "" {
		row["features"] = map[string]any{"note": m.GetNote()}
	}
	if p.Kind == "object" {
		ob, err := w.k.Entity(w.ctx, m.GetObjectId())
		if err != nil {
			return nil, err
		}
		if ob == nil {
			return nil, fault.Invalid("choose the entity this fact points to")
		}
		row["object_id"] = ob["id"]
	} else {
		value := knowledge.Trimmed(m.GetValue().AsInterface())
		if err := knowledge.CheckValueOf(def, value); err != nil {
			return nil, err
		}
		dt := p.Range
		if dt == "string" {
			dt = ""
		}
		_, norm := knowledge.Normalize(value, dt)
		row["value"], row["value_norm"] = value, norm
	}
	return row, w.factTimes(m, row)
}

// factTimes sets a new fact's valid interval.
func (w *wb) factTimes(m *knowledgev1.AddFactRequest, row store.Row) error {
	vf, err := bitemporal.NormTime(m.GetValidFrom())
	if err != nil {
		return fault.Invalid("%v", err)
	}
	if vf == "" {
		vf = store.Now()[:10]
	}
	vt, err := bitemporal.NormTime(m.GetValidTo())
	if err != nil {
		return fault.Invalid("%v", err)
	}
	if err := checkSpan(vf, vt); err != nil {
		return err
	}
	row["valid_from"], row["valid_to"] = vf, basic.OrNil(vt)
	return nil
}

// placeOnTimeline ends the value that held when a one-valued statement starts, and ends the statement where the
// next known value starts, then it sets the status.
func (w *wb) placeOnTimeline(ctx context.Context, m *knowledgev1.AddFactRequest, row store.Row) error {
	vt := basic.String(row["valid_to"])
	p := w.o.Properties[m.GetPropertyId()]
	if p.Cardinality == "one" && m.GetAssertionStatus() == "asserted" {
		var err error
		if vt, err = w.fitBetween(ctx, row, p.ID, basic.String(row["valid_from"]), vt); err != nil {
			return err
		}
	}
	row["valid_to"] = basic.OrNil(vt)
	row["status"] = "committed"
	if vt != "" && vt <= bitemporal.Today()[:min(len(vt), len(bitemporal.Today()))] {
		row["status"] = "superseded"
	}
	return nil
}

// fitBetween ends the asserted value that holds when a statement starts and returns where the statement ends: at
// the start of the next known value, else where it was asked to. A value that starts with the statement is replaced
// from its first moment. It reads in the transaction of ctx.
func (w *wb) fitBetween(ctx context.Context, row store.Row, pid, vf, vt string) (string, error) {
	others, err := w.k.Store().Rows(ctx, knowledge.Assertions, store.Query{
		Where: expr.And(expr.Eq("subject_id", row["subject_id"]), expr.Eq("property_id", pid),
			expr.In("status", "committed", "superseded")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return "", err
	}
	for _, o := range others {
		if store.Str(o, "assertion_status") != "asserted" {
			continue
		}
		of, ot := store.Str(o, "valid_from"), store.Str(o, "valid_to")
		switch {
		case (of == "" || !startsBefore(vf, of)) && (ot == "" || startsBefore(vf, ot)):
			if err := knowledge.Yields(ctx, o); err != nil {
				return "", err
			}
			if _, err := w.k.CloseValid(ctx, store.Str(o, "id"), vf, "replaced by a person's statement",
				""); err != nil {
				return "", err
			}
		case of != "" && startsBefore(vf, of) && (vt == "" || startsBefore(of, vt)):
			vt = of
		}
	}
	return vt, nil
}

// The read models behind the workbench screens: rows of every domain joined with labels, counted, filtered and paged. A
// request loads the ontology, the entities and the review tags once and joins in memory.

// liveStates are the statuses of facts in the live view.
var liveStates = map[string]bool{"committed": true, "pending": true}

// wb is what one workbench request reads: every domain bound to the request's scope and the shared lookups.
type wb struct {
	ctx  context.Context
	g    *API
	k    *knowledge.Knowledge
	r    *review.Review
	in   *ingest.Ingest
	reg  *registry.Store
	o    *registry.Ontology
	c    *search.Lookups
	ents []store.Row
	x    *search.Explorer
}

// load binds the domains to the request's scope and reads the ontology, the entities and the tags.
func (g *API) load(ctx context.Context) (*wb, error) {
	w := &wb{ctx: ctx, g: g}
	var err error
	if w.k, err = g.d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	if w.r, err = g.d.ReviewIn(ctx); err != nil {
		return nil, err
	}
	if w.in, err = g.d.IngestIn(ctx); err != nil {
		return nil, err
	}
	if w.reg, err = g.d.RegistryIn(ctx); err != nil {
		return nil, err
	}
	if w.o, err = w.reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	w.x = &search.Explorer{K: w.k.Store(), Review: w.r, Docs: g.d.Docs,
		Registry: fixedSchema{core.SchemaOf(w.o)}}
	if w.c, err = w.x.Load(ctx); err != nil {
		return nil, err
	}
	w.ents, err = w.rows(knowledge.Entities, nil, expr.Asc("created_at"), expr.Asc("id"))
	return w, err
}

// explorer reads facts with the names of what they are about, for a call that looks at a few facts only.
func (g *API) explorer(ctx context.Context) (*search.Explorer, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	return &search.Explorer{K: k.Store(), Review: r, Docs: g.d.Docs, Registry: fixedSchema{core.SchemaOf(o)}}, nil
}

// fixedSchema is search's Registry port over an ontology already read.
type fixedSchema struct {
	s *search.Schema
}

// Schema returns the schema.
func (f fixedSchema) Schema(context.Context) (*search.Schema, error) {
	return f.s, nil
}

// rows reads rows of a knowledge table.
func (w *wb) rows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.k.Store().Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// reviewRows reads rows of a review table.
func (w *wb) reviewRows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.r.Store().Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// regRows reads rows of a registry table.
func (w *wb) regRows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.reg.St.Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// docs reads every document row by id.
func (w *wb) docs() (map[string]store.Row, error) {
	all, err := w.g.d.Docs.List(w.ctx, documents.Query{})
	if err != nil {
		return nil, err
	}
	by := make(map[string]store.Row, len(all))
	for _, d := range all {
		by[d.ID] = documentRow(d)
	}
	return by, nil
}

// label names an id: a class or property label, an entity name, else the id itself.
func (w *wb) label(x any) string {
	s, ok := x.(string)
	if !ok {
		return basic.Show(x)
	}
	if el := w.o.Get(s); el != nil {
		return elementLabel(el)
	}
	if e, ok := w.c.Entities[s]; ok {
		return store.Str(e, "name")
	}
	return s
}

// elementLabel is the label of a class or property.
func elementLabel(el registry.Element) string {
	switch v := el.(type) {
	case *registry.ClassDef:
		return v.Label
	case *registry.PropertyDef:
		return v.Label
	}
	return ""
}

// className is a class's label, nil when there is no such class.
func (w *wb) className(id string) any {
	if c, ok := w.o.Classes[id]; ok {
		return c.Label
	}
	return nil
}

// cited shows fact rows with their first passages, in the order given.
func (w *wb) cited(rows []store.Row) ([]knowledge.Cited, error) {
	facts := make([]knowledge.FactView, len(rows))
	for i, a := range rows {
		facts[i] = w.c.Fact(a)
	}
	return w.x.Cite(w.ctx, facts)
}

// factRows reads facts by id, in the order of the ids and without those that are gone.
func (w *wb) factRows(ids []string) ([]store.Row, error) {
	found, err := w.rows(knowledge.Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	by := make(map[string]store.Row, len(found))
	for _, a := range found {
		by[store.Str(a, "id")] = a
	}
	out := make([]store.Row, 0, len(found))
	for _, id := range ids {
		if a, ok := by[id]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// tagOf is the review tag of a row.
func (w *wb) tagOf(r store.Row) string {
	return w.c.ReviewTag(r)
}

// counter counts strings and lists them most common first, ties in first-seen order.
type counter struct {
	n     map[string]int
	order []string
}

// add counts one more of k.
func (c *counter) add(k string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[k]; !ok {
		c.order = append(c.order, k)
	}
	c.n[k]++
}

// dict is the counts as a JSON object.
func (c *counter) dict() map[string]int {
	if c.n == nil {
		return map[string]int{}
	}
	return c.n
}

// facets lists the counts with the label of what each counts, most common first.
func (c *counter) facets(label func(any) string) []facet {
	out := make([]facet, 0, len(c.order))
	for _, k := range c.common() {
		out = append(out, facet{ID: k, Label: label(k), N: c.n[k]})
	}
	return out
}

// common lists the keys most common first.
func (c *counter) common() []string {
	keys := append([]string(nil), c.order...)
	sort.SliceStable(keys, func(i, j int) bool { return c.n[keys[i]] > c.n[keys[j]] })
	return keys
}

// page cuts a list to offset and limit. A negative one counts as zero.
func page[T any](xs []T, offset, limit int) []T {
	offset = max(offset, 0)
	if offset >= len(xs) {
		return []T{}
	}
	end := min(len(xs), offset+max(limit, 0))
	return xs[offset:end]
}

// strList reads a JSON list of strings.
func strList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, s := range x {
			out = append(out, basic.Show(s))
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// unmapped reads what population could not map in a document.
func (g *API) unmapped(ctx context.Context, docID string) ([]store.Row, error) {
	st, err := g.d.Extraction.St.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	return st.Rows(ctx, extraction.Unmapped, store.Query{Where: expr.Eq("doc_id", docID)})
}

// The entity page's side panels: the merges that touched it, the contradictions that ended its facts, and its summary.

// listMerges answers ListMerges: the latest merges, with both names.
func (g *API) listMerges(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.ListMergesRequest) (any, error) {
	var w []expr.Expr
	if s := m.GetStatus(); s != "" {
		w = append(w, expr.Eq("status", s))
	}
	if e := m.GetEntityId(); e != "" {
		w = append(w, expr.Or(expr.Eq("target_id", e), expr.Eq("source_id", e)))
	}
	rows, err := k.Store().Rows(ctx, knowledge.EntityMerges, store.Query{Where: expr.And(w...),
		Order: []expr.Order{expr.Desc("created_at")}, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		v := withScope(ctx, m)
		for _, side := range []string{"source", "target"} {
			v[side+"_name"] = nil
			if e, err := k.Store().Get(ctx, knowledge.Entities, store.Str(m, side+"_id")); err == nil && e != nil {
				v[side+"_name"] = e["name"]
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// listContradictions answers ListContradictions: facts ended by a newer fact, with both facts.
func (g *API) listContradictions(ctx context.Context, w *wb, m *knowledgev1.ListContradictionsRequest) (any, error) {
	var mine map[string]bool
	if e := m.GetEntityId(); e != "" {
		rows, err := w.rows(knowledge.Assertions, expr.Or(expr.Eq("subject_id", e), expr.Eq("object_id", e)))
		if err != nil {
			return nil, err
		}
		mine = map[string]bool{}
		for _, a := range rows {
			mine[store.Str(a, "id")] = true
		}
	}
	links, err := w.k.Links(ctx, m.GetAssertionId(), cmp.Or(m.GetStatus(), "applied"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, l := range links {
		if mine != nil && !mine[store.Str(l, "b_id")] {
			continue
		}
		newer, err := w.contradictionSide(store.Str(l, "a_id"))
		if err != nil {
			return nil, err
		}
		older, err := w.contradictionSide(store.Str(l, "b_id"))
		if err != nil {
			return nil, err
		}
		v := withScope(ctx, l)
		v["newer"], v["older"] = newer, older
		out = append(out, v)
	}
	return out, nil
}

// getSummary answers GetSummary.
func (g *API) getSummary(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.GetSummaryRequest) (any, error) {
	id := m.GetId()
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.NotFound("no such entity")
	}
	s, err := k.NewSummaries(ctx, nil).Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return map[string]any{"entity_id": id, "text": "", "sentences": []any{}, "proof_count": 0, "fact_count": 0,
			"version": 0, "stale": false, "locked": false}, nil
	}
	return withScope(ctx, s), nil
}

// listThemes answers ListThemes: groups of linked entities.
func (g *API) listThemes(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.ListThemesRequest) (any, error) {
	if m.GetLevel() < 0 || m.GetOffset() < 0 || m.GetLimit() < 0 {
		return nil, fault.Invalid("level, offset and limit cannot be below 0")
	}
	return k.ListThemes(ctx, knowledge.ThemeQuery{Level: int(m.GetLevel()), ParentID: m.GetParentId(),
		EntityID: m.GetEntityId(), Offset: int(m.GetOffset()), Limit: int(m.GetLimit())})
}

// getTheme answers GetTheme: what one theme is about.
func (g *API) getTheme(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.GetThemeRequest) (any, error) {
	return k.Theme(ctx, m.GetId())
}

// writeThemeReport answers WriteThemeReport: a model writes what a theme is about.
func (g *API) writeThemeReport(ctx context.Context, k *knowledge.Knowledge,
	m *knowledgev1.WriteThemeReportRequest) (any, error) {
	return k.WriteTheme(ctx, m.GetId(), nil)
}

// The knowledge base API beside the workbench: one entity with its facts, running the knowledge passes, the summary
// writes, the scored duplicate pairs, and undoing what the agents merged or ended.

// mostRows is the most rows that a list answers with, whatever limit is asked for.
const mostRows = 500

// factsWithEvidence are fact rows with their review tags and their evidence in text order, read at once for all.
func (w *wb) factsWithEvidence(facts []store.Row) ([]store.Row, error) {
	out := make([]store.Row, len(facts))
	if len(facts) == 0 {
		return out, nil
	}
	ids := make([]string, len(facts))
	for i, a := range facts {
		ids[i] = store.Str(a, "id")
	}
	all, err := w.rows(knowledge.Evidence, expr.In("target_id", ids...), expr.Asc("start"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	of := map[string][]store.Row{}
	for _, e := range all {
		id := store.Str(e, "target_id")
		of[id] = append(of[id], withScope(w.ctx, e))
	}
	for i, a := range facts {
		out[i] = withScope(w.ctx, a)
		out[i]["review"], out[i]["evidence"] = w.tagOf(a), basic.OrEmpty(of[ids[i]])
	}
	return out, nil
}

// entName is the name of an entity, nil when there is none.
func (w *wb) entName(id any) any {
	if e := w.c.Resolve(basic.String(id)); e != nil {
		return e["name"]
	}
	return nil
}

// scopedRows adds the scope to every row.
func scopedRows(ctx context.Context, rows []store.Row) []store.Row {
	out := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, withScope(ctx, r))
	}
	return out
}

// runPasses answers RunPasses: entity resolution, contradiction handling and the summary refresh now.
func (g *API) runPasses(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.RunPassesRequest) (any, error) {
	var only []string
	for x := range strings.SplitSeq(m.GetOnly(), ",") {
		if x != "" {
			only = append(only, x)
		}
	}
	return k.AfterPopulation(ctx, nil, only...)
}

// summaries is the summariser of the request, with summaries off, the template one.
func summaries(ctx context.Context, k *knowledge.Knowledge) *knowledge.Summaries {
	s := k.NewSummaries(ctx, nil)
	if knowledge.ModesOf(ctx).Summaries == "off" {
		s = s.WithMode("template")
	}
	return s
}

// listSummaries answers ListSummaries.
func (g *API) listSummaries(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.ListSummariesRequest) (
	any, error) {
	rows, err := summaries(ctx, k).History(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	return scopedRows(ctx, rows), nil
}

// refreshSummary answers RefreshSummary.
func (g *API) refreshSummary(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.RefreshSummaryRequest) (
	any, error) {
	e, err := k.Entity(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.NotFound("no such entity")
	}
	s, id := summaries(ctx, k), store.Str(e, "id")
	if _, err := s.Refresh(ctx, []string{id}, false); err != nil {
		return nil, err
	}
	got, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if got == nil {
		return map[string]any{"entity_id": id, "text": "", "sentences": []any{}}, nil
	}
	return withScope(ctx, got), nil
}

// writeSummary answers WriteSummary: a person's own wording.
func (g *API) writeSummary(ctx context.Context, m *knowledgev1.WriteSummaryRequest) (any, error) {
	if strings.TrimSpace(m.GetText()) == "" {
		return nil, fault.Invalid("text is required")
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	r, err := summaries(ctx, k).Write(ctx, m.GetId(), m.GetText(), m.GetReviewer())
	if err != nil {
		return nil, err
	}
	return withScope(ctx, r), nil
}

// releaseSummary answers ReleaseSummary: the summary goes back to the agents.
func (g *API) releaseSummary(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.ReleaseSummaryRequest) (
	any, error) {
	r, err := summaries(ctx, k).Release(ctx, m.GetId(), m.GetReviewer())
	if err != nil {
		return nil, err
	}
	if r == nil {
		return map[string]any{}, nil
	}
	return withScope(ctx, r), nil
}

// listCandidates answers ListCandidates: scored pairs and what a run would do with them.
func (g *API) listCandidates(ctx context.Context, m *knowledgev1.ListCandidatesRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 100)
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	res, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	if m.GetFrom() < 0 || m.GetFrom() > 1 {
		return nil, fault.Invalid("from is a score from 0 to 1")
	}
	cands, err := knowledge.Wider(ctx, res, m.GetFrom())
	if err != nil {
		return nil, err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	names := map[string]any{}
	for _, e := range ents {
		names[store.Str(e, "id")] = e["name"]
	}
	out := []map[string]any{}
	for _, cd := range cands[:min(len(cands), max(limit, 0))] {
		cd.Decision = res.Decision(cd)
		out = append(out, candidateJSON(cd, names))
	}
	return out, nil
}

// candidateJSON is a scored pair with both names.
func candidateJSON(cd *knowledge.Candidate, names map[string]any) map[string]any {
	list := func(xs []string) []string {
		if xs == nil {
			return []string{}
		}
		return xs
	}
	return map[string]any{"a": cd.A, "b": cd.B, "score": cd.Score, "name": cd.Name, "name_reason": cd.NameReason,
		"context": cd.Context, "key_equal": cd.KeyEqual, "vetoes": list(cd.Vetoes),
		"shared_facts": list(cd.SharedFacts), "shared_company": list(cd.SharedCompany),
		"names": []any{names[cd.A], names[cd.B]}, "decision": cd.Decision}
}

// undoMerge answers UndoMerge: the source entity returns and the pair is kept apart.
func (g *API) undoMerge(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.UndoMergeRequest) (any, error) {
	var src, dst string
	err := g.d.Together(ctx, func(ctx context.Context) (err error) {
		if src, dst, err = k.UndoMerge(ctx, m.GetId(), m.GetReviewer()); err != nil {
			return err
		}
		_, err = k.RevalidatePart(ctx, knowledge.Part{Entities: []string{src, dst}})
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, err := summaries(ctx, k).Refresh(ctx, nil, false); err != nil {
		return nil, err
	}
	return map[string]any{"restored": src, "kept_apart_from": dst}, nil
}

// undoContradiction answers UndoContradiction: the ended fact is current again.
func (g *API) undoContradiction(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.UndoContradictionRequest) (
	any, error) {
	id, err := k.UndoLink(ctx, m.GetId(), m.GetReviewer())
	if err != nil {
		return nil, err
	}
	if _, err := summaries(ctx, k).Refresh(ctx, nil, false); err != nil {
		return nil, err
	}
	return map[string]any{"reopened": id}, nil
}

// The instance graph of the workbench: entities as nodes, the facts
// that link two entities as edges, folded into one edge per subject, property and object. Every answer is a
// bounded slice: the most connected entities that pass the filters, or the neighbourhood of the focused ones.

// maxGraphNodes is the most nodes one answer draws.
const maxGraphNodes = 800

// reviewOrder ranks review tags, the least trusted first: an edge shows the least trusted of its facts.
var reviewOrder = map[string]int{"REJECTED": 0, "UNREVIEWED": 1, "REVIEWED": 2, "ACCEPTED": 3}

// round2 rounds to cents.
func round2(x float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	return v
}

// graphQuery is what a graph request asks for.
type graphQuery struct {
	focus   []string
	depth   int
	classes map[string]bool
	props   map[string]bool
	want    map[string]bool
	minConf float64
	flagged bool
	hidden  map[string]bool
	limit   int
	// fold draws the numbered things of a class that has many as one node, but for the classes in unfold.
	fold   bool
	unfold map[string]bool
}

// graphQueryOf reads what a request asks for.
func (w *wb) graphQueryOf(m *knowledgev1.GetGraphRequest) *graphQuery {
	q := &graphQuery{fold: m.GetFold(), unfold: basic.SetOf(m.GetUnfold()), depth: 1, minConf: m.GetMinConf(),
		limit: max(2, min(maxGraphNodes, cmp.Or(int(m.GetLimit()), 150))), props: basic.SetOf(m.GetPropertyId()),
		want:   search.TagSet(strings.Join(m.GetReview(), ",")),
		hidden: basic.SetOf(m.GetHide()), flagged: m.GetFlagged()}
	if m.GetDepth() >= 2 {
		q.depth = 2
	}
	if len(m.GetClassId()) > 0 {
		q.classes = map[string]bool{}
	}
	for _, x := range m.GetClassId() {
		q.classes[x] = true
		for _, d := range w.o.Descendants(x) {
			q.classes[d] = true
		}
	}
	for _, f := range m.GetFocus() {
		if e := w.c.Resolve(f); e != nil && !slices.Contains(q.focus, store.Str(e, "id")) {
			q.focus = append(q.focus, store.Str(e, "id"))
		}
	}
	return q
}

// graphEdge is one edge: the facts between two entities under one property.
type graphEdge struct {
	m     map[string]any
	facts []string
}

// graphBuild is the graph as it is folded together.
type graphBuild struct {
	w      *wb
	q      *graphQuery
	keep   map[string]bool
	edges  map[string]*graphEdge
	order  []string
	byProp counter
	adj    map[string]map[string]bool
	nodes  []string
	// folded maps the entities that are drawn as one to their class, groups are the nodes that stand for them, and
	// members the entities behind each.
	folded  map[string]string
	groups  map[string]store.Row
	members map[string]map[string]bool
}

// okNode tells whether an entity passes the node filters.
func (b *graphBuild) okNode(id string) bool {
	if b.keep[id] {
		return true
	}
	return !b.q.hidden[id] && (b.q.classes == nil || b.q.classes[store.Str(b.w.c.Entities[id], "class_id")])
}

// passes tells whether a fact passes the edge filters, with its tag, confidence and whether it is flagged.
func (b *graphBuild) passes(a store.Row) (string, float64, bool, bool) {
	tag := b.w.tagOf(a)
	conf := 1.0
	if a["confidence"] != nil {
		conf = store.Float(a, "confidence")
	}
	flagged := basic.Present(store.Map(a, "features")["flagged"]) && tag == "UNREVIEWED"
	if (len(b.q.want) > 0 && !b.q.want[tag]) || conf < b.q.minConf || (b.q.flagged && !flagged) {
		return tag, conf, flagged, false
	}
	return tag, conf, flagged, true
}

// add folds one fact into its edge.
func (b *graphBuild) add(a store.Row) {
	s := b.w.c.Resolve(store.Str(a, "subject_id"))
	ob := b.w.c.Resolve(store.Str(a, "object_id"))
	if s == nil || ob == nil || store.Str(s, "id") == store.Str(ob, "id") {
		return
	}
	tag, conf, flagged, ok := b.passes(a)
	sid, oid, pid := store.Str(s, "id"), store.Str(ob, "id"), store.Str(a, "property_id")
	if !ok || !b.okNode(sid) || !b.okNode(oid) {
		return
	}
	b.byProp.add(pid)
	if len(b.q.props) > 0 && !b.q.props[pid] {
		return
	}
	if sid, oid = b.home(sid), b.home(oid); sid == oid || b.q.hidden[sid] || b.q.hidden[oid] {
		return
	}
	b.edge(sid, pid, oid, a["assertion_status"]).fold(a, tag, conf, flagged)
}

// fold adds a fact to the edge, which shows the best confidence and the review that is most needed.
func (e *graphEdge) fold(a store.Row, tag string, conf float64, flagged bool) {
	e.facts = append(e.facts, store.Str(a, "id"))
	e.m["confidence"] = max(e.m["confidence"].(float64), round2(conf))
	e.m["flagged"] = e.m["flagged"].(bool) || flagged
	if reviewOrder[tag] < reviewOrder[e.m["review"].(string)] {
		e.m["review"] = tag
	}
	if store.Str(a, "assertion_status") == "asserted" {
		e.m["stance"] = "asserted"
	}
}

// edge is the edge between two nodes under a property, made when it is the first fact of its kind.
func (b *graphBuild) edge(sid, pid, oid string, stance any) *graphEdge {
	k := sid + "|" + pid + "|" + oid
	e := b.edges[k]
	if e == nil {
		label := pid
		if p, ok := b.w.o.Properties[pid]; ok {
			label = p.Label
		}
		e = &graphEdge{m: map[string]any{"id": k, "source": sid, "target": oid, "property_id": pid, "label": label,
			"confidence": 0.0, "review": "ACCEPTED", "flagged": false, "stance": stance}}
		b.edges[k] = e
		b.order = append(b.order, k)
	}
	return e
}

// link records the adjacency of every edge, nodes in the order they first appear.
func (b *graphBuild) link() {
	b.adj = map[string]map[string]bool{}
	touch := func(x, y string) {
		if b.adj[x] == nil {
			b.adj[x] = map[string]bool{}
			b.nodes = append(b.nodes, x)
		}
		b.adj[x][y] = true
	}
	for _, k := range b.order {
		e := b.edges[k].m
		touch(e["source"].(string), e["target"].(string))
		touch(e["target"].(string), e["source"].(string))
	}
}

// rank orders entities by how many neighbours they have, then by name.
func (b *graphBuild) rank(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := len(b.adj[out[i]]), len(b.adj[out[j]])
		if di != dj {
			return di > dj
		}
		a, b := store.Str(b.entity(out[i]), "name"), store.Str(b.entity(out[j]), "name")
		return strings.ToLower(a) < strings.ToLower(b)
	})
	return out
}

// neighbours lists an entity's neighbours in the order they were linked.
func (b *graphBuild) neighbours(n string) []string {
	out := []string{}
	for _, m := range b.nodes {
		if b.adj[n][m] {
			out = append(out, m)
		}
	}
	return out
}

// choose picks the nodes to draw and how many could be reached.
func (b *graphBuild) choose() ([]string, int) {
	if len(b.q.focus) == 0 {
		r := b.rank(b.nodes)
		return r[:min(b.q.limit, len(r))], len(b.nodes)
	}
	chosen := append([]string(nil), b.q.focus...)
	seen := basic.SetOf(chosen)
	ring := append([]string(nil), b.q.focus...)
	for range b.q.depth {
		var next []string
		for _, n := range ring {
			for _, m := range b.rank(b.neighbours(n)) {
				if !seen[m] {
					seen[m] = true
					next = append(next, m)
				}
			}
		}
		chosen = append(chosen, next...)
		ring = next
	}
	return chosen[:min(len(chosen), max(b.q.limit, len(b.q.focus)))], len(seen)
}

// getGraph answers GetGraph.
func (g *API) getGraph(ctx context.Context, w *wb, m *knowledgev1.GetGraphRequest) (any, error) {
	if err := search.CheckTags(m.GetReview()...); err != nil {
		return nil, err
	}
	q := w.graphQueryOf(m)
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"), expr.Asc("created_at"),
		expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	b := &graphBuild{w: w, q: q, keep: basic.SetOf(q.focus), edges: map[string]*graphEdge{}}
	rows = slices.DeleteFunc(linkedFacts(rows), w.c.Aside)
	if q.fold {
		b.fold(rows)
	}
	for _, a := range rows {
		b.add(a)
	}
	b.link()
	return b.answer(), nil
}

// answer is the graph as the screen reads it.
func (b *graphBuild) answer() map[string]any {
	chosen, reachable := b.choose()
	shown := basic.SetOf(chosen)
	nfacts := 0
	edges := []map[string]any{}
	for _, k := range b.order {
		e := b.edges[k]
		nfacts += len(e.facts)
		if shown[e.m["source"].(string)] && shown[e.m["target"].(string)] {
			e.m["count"] = len(e.facts)
			e.m["facts"] = e.facts[:min(25, len(e.facts))]
			edges = append(edges, e.m)
		}
	}
	sort.SliceStable(edges, func(i, j int) bool { return edges[i]["id"].(string) < edges[j]["id"].(string) })
	nodes, byClass := b.nodeViews(chosen, shown)
	focus := []map[string]any{}
	for _, f := range b.q.focus {
		focus = append(focus, map[string]any{"id": f, "name": b.w.c.Entities[f]["name"]})
	}
	return map[string]any{"nodes": nodes, "edges": edges,
		"total":     map[string]any{"nodes": len(b.nodes), "edges": len(b.edges), "facts": nfacts},
		"truncated": len(shown) < reachable, "reachable": reachable, "focus": focus,
		"facets": map[string]any{"class": b.classFacet(byClass), "property": b.propertyFacet()}}
}

// nodeViews are the drawn nodes, with how many of each class are drawn.
func (b *graphBuild) nodeViews(chosen []string, shown map[string]bool) ([]map[string]any, map[string]int) {
	focus := basic.SetOf(b.q.focus)
	byClass := map[string]int{}
	nodes := []map[string]any{}
	for _, n := range chosen {
		e := b.entity(n)
		cid := store.Str(e, "class_id")
		byClass[cid]++
		more := 0
		for m := range b.adj[n] {
			if !shown[m] {
				more++
			}
		}
		nodes = append(nodes, map[string]any{"id": n, "name": e["name"], "class_id": e["class_id"],
			"class": b.w.className(cid), "review": b.w.tagOf(e), "degree": len(b.adj[n]), "more": more,
			"focus": focus[n], "folded": len(b.members[n])})
	}
	return nodes, byClass
}

// classFacet counts the linked entities by class, most first.
func (b *graphBuild) classFacet(shown map[string]int) []map[string]any {
	var all counter
	for _, n := range b.nodes {
		for range max(1, len(b.members[n])) {
			all.add(store.Str(b.entity(n), "class_id"))
		}
	}
	out := []map[string]any{}
	for _, k := range all.common() {
		label := k
		if c, ok := b.w.o.Classes[k]; ok {
			label = c.Label
		}
		out = append(out, map[string]any{"id": k, "label": label, "n": all.n[k], "shown": shown[k]})
	}
	return out
}

// propertyFacet counts the facts that passed the filters by property, most first.
func (b *graphBuild) propertyFacet() []map[string]any {
	out := []map[string]any{}
	for _, k := range b.byProp.common() {
		label := k
		if p, ok := b.w.o.Properties[k]; ok {
			label = p.Label
		}
		out = append(out, map[string]any{"id": k, "label": label, "n": b.byProp.n[k]})
	}
	return out
}

// listFactsBetween answers ListFactsBetween: the facts behind an edge, at most 25.
func (g *API) listFactsBetween(ctx context.Context, m *knowledgev1.ListFactsBetweenRequest) (any, error) {
	want := m.GetIds()
	want = want[:min(25, len(want))]
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.factRows(want)
	if err != nil {
		return nil, err
	}
	return w.cited(rows)
}

// findPaths answers FindPaths: the shortest chains of live facts between two entities.
func (g *API) findPaths(ctx context.Context, k *knowledge.Knowledge, m *knowledgev1.FindPathsRequest) (any, error) {
	hops := max(1, min(cmp.Or(int(m.GetMaxHops()), 4), 6))
	ends := [2]store.Row{}
	for i, id := range []string{m.GetA(), m.GetB()} {
		e, err := k.Entity(ctx, id)
		if err != nil {
			return nil, err
		}
		if e == nil {
			return nil, fault.NotFound("not found: '%s'", id)
		}
		ends[i] = e
	}
	a, b := ends[0], ends[1]
	limit := max(1, min(cmp.Or(int(m.GetLimit()), 3), 10))
	by := knowledge.Follow{Properties: m.GetPropertyId()}
	if v := store.ViewOf(ctx); v == nil || v.ValidAt == "" {
		by.ValidFrom = bitemporal.Today()[:len(time.DateOnly)]
	}
	chains, err := k.Paths(ctx, store.Str(a, "id"), store.Str(b, "id"), by, hops, limit)
	if err != nil {
		return nil, err
	}
	paths, err := g.pathViews(ctx, store.Str(a, "id"), chains)
	if err != nil {
		return nil, err
	}
	return map[string]any{"from": map[string]any{"id": a["id"], "name": a["name"]},
		"to": map[string]any{"id": b["id"], "name": b["name"]}, "max_hops": hops, "engine": "in-process",
		"paths": paths}, nil
}

// pathViews describes each chain step by step, with a quote for each.
func (g *API) pathViews(ctx context.Context, from string, chains [][]knowledge.Edge) ([]pathView, error) {
	ids := map[string]bool{}
	for _, ch := range chains {
		for _, e := range ch {
			ids[e.FactID] = true
		}
	}
	x, err := g.explorer(ctx)
	if err != nil {
		return nil, err
	}
	cited, err := x.FactsNamed(ctx, basic.SortedKeys(ids))
	if err != nil {
		return nil, err
	}
	facts := make(map[string]knowledge.Cited, len(cited))
	for _, f := range cited {
		facts[f.ID] = f
	}
	out := []pathView{}
	for _, ch := range chains {
		if steps, ok := pathSteps(from, ch, facts); ok {
			out = append(out, pathView{Hops: len(steps), Steps: steps})
		}
	}
	return out, nil
}

// pathView is one chain of facts between two entities.
type pathView struct {
	Hops  int            `json:"hops"`
	Steps []pathStepView `json:"steps"`
}

// pathStepView is one fact of a chain. Forward tells whether the chain walks it from its subject to its object.
type pathStepView struct {
	Fact       string     `json:"fact"`
	Subject    string     `json:"subject"`
	Property   string     `json:"property"`
	Object     string     `json:"object"`
	Forward    bool       `json:"forward"`
	Stance     string     `json:"assertion_status"`
	Review     string     `json:"review"`
	Confidence float64    `json:"confidence"`
	ValidFrom  basic.Text `json:"valid_from"`
	ValidTo    basic.Text `json:"valid_to"`
	Quote      basic.Text `json:"quote"`
}

// pathSteps describes one chain, false when one of its facts or their ends is gone.
func pathSteps(at string, chain []knowledge.Edge, facts map[string]knowledge.Cited) ([]pathStepView, bool) {
	steps := []pathStepView{}
	for _, e := range chain {
		f, ok := facts[e.FactID]
		if !ok || f.Subject == nil || f.Object == nil {
			return nil, false
		}
		step := pathStepView{Fact: e.FactID, Subject: f.Subject.Name, Property: f.Property.Label, Object: f.Object.Name,
			Forward: f.Subject.ID == at, Stance: f.AssertionStatus, Review: f.Review, Confidence: f.Confidence,
			ValidFrom: basic.Text(e.ValidFrom), ValidTo: basic.Text(e.ValidTo)}
		if at = f.Subject.ID; step.Forward {
			at = f.Object.ID
		}
		if len(f.Evidence) > 0 {
			step.Quote = basic.Text(f.Evidence[0].Quote)
		}
		steps = append(steps, step)
	}
	return steps, true
}

// Folding: many things that are only told apart by a number or a code, such as incident-123 and the 400 like it, are
// shown as one until somebody opens them. The things stay as they are. Which ones fold is counted from the names that
// are there, so it needs no list of patterns, and a class with a few numbered names, such as aircraft, stays whole.

const (
	// foldFrom is how many names of one series a class needs before they are shown as one.
	foldFrom = 12
	// commonShown is how many links that the things of a class share are listed.
	commonShown = 6
	// aboutShown is how many links tell what a numbered thing is about.
	aboutShown = 2
	// foldID starts the id of a node that stands for many things. The id of their class follows.
	foldID = "fold:"
)

// foldedClass is a class whose numbered things are shown as one.
type foldedClass struct {
	ClassID string `json:"class_id"`
	Class   string `json:"class"`
	N       int    `json:"n"`
}

// link is something that many things of a class have in common, and how many do.
type link struct {
	Property string `json:"property"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	N        int    `json:"n"`
}

// folds finds the entities to show as one, each with its class. open are the classes somebody opened.
func (w *wb) folds(open map[string]bool) map[string]string {
	type series struct{ class, word string }
	members := map[series][]string{}
	for _, e := range w.ents {
		cid := store.Str(e, "class_id")
		if store.Str(e, "status") != "active" || cid == "" || open[cid] {
			continue
		}
		if r, ok := textutil.ParseRef(store.Str(e, "name")); ok {
			s := series{cid, r.Series()}
			members[s] = append(members[s], store.Str(e, "id"))
		}
	}
	out := map[string]string{}
	for s, ids := range members {
		if len(ids) < foldFrom {
			continue
		}
		for _, id := range ids {
			out[id] = s.class
		}
	}
	return out
}

// foldList tells what the numbered things of a list are about and what they share, or leaves out those of a class that
// has many and counts them.
func (w *wb) foldList(out *entityListPage, facts []store.Row, leaveOut bool) {
	folded, left := w.folds(nil), map[string]int{}
	if leaveOut {
		out.Items = slices.DeleteFunc(out.Items, func(e listedEntity) bool {
			cid := folded[e.ID]
			if cid != "" {
				left[cid]++
			}
			return cid != ""
		})
		out.Folded = w.foldedClasses(left)
	} else {
		out.Common = w.common(facts, out.Items, folded)
	}
	w.tellAbout(out.Items, facts)
}

// foldedClasses counts the folded entities by class, most first.
func (w *wb) foldedClasses(count map[string]int) []foldedClass {
	out := []foldedClass{}
	for _, cid := range basic.SortedKeys(count) {
		out = append(out, foldedClass{ClassID: cid, Class: w.label(cid), N: count[cid]})
	}
	slices.SortStableFunc(out, func(a, b foldedClass) int { return cmp.Compare(b.N, a.N) })
	return out
}

// other is what a fact links an entity to, "" when it links it to nothing.
func other(f store.Row, id string) string {
	if o := store.Str(f, "object_id"); store.Str(f, "subject_id") == id {
		return o
	}
	return ""
}

// common lists what the listed things that would be shown as one are most often linked to.
func (w *wb) common(facts []store.Row, listed []listedEntity, folded map[string]string) []link {
	in := map[string]bool{}
	for _, e := range listed {
		in[e.ID] = folded[e.ID] != ""
	}
	type key struct{ prop, to string }
	who := map[key]map[string]bool{}
	var order []key
	for _, f := range facts {
		s := store.Str(f, "subject_id")
		o := other(f, s)
		if !in[s] || o == "" || store.Str(f, "assertion_status") != "asserted" {
			continue
		}
		k := key{store.Str(f, "property_id"), o}
		if who[k] == nil {
			who[k] = map[string]bool{}
			order = append(order, k)
		}
		who[k][s] = true
	}
	slices.SortStableFunc(order, func(a, b key) int { return cmp.Compare(len(who[b]), len(who[a])) })
	out := []link{}
	for _, k := range order {
		if len(who[k]) < 2 || len(out) == commonShown {
			break
		}
		out = append(out, link{Property: w.label(k.prop), ID: k.to, Name: w.label(k.to), N: len(who[k])})
	}
	return out
}

// tellAbout says what the numbered things of a page are about, in the words of their first links: a number alone tells
// a reader nothing.
func (w *wb) tellAbout(items []listedEntity, facts []store.Row) {
	at := map[string]int{}
	for i, e := range items {
		if _, ok := textutil.ParseRef(e.Name); ok {
			at[e.ID] = i
		}
	}
	said := map[string][]string{}
	for _, f := range facts {
		id := store.Str(f, "subject_id")
		if _, ok := at[id]; !ok || store.Str(f, "assertion_status") != "asserted" || len(said[id]) == aboutShown {
			continue
		}
		if o := other(f, id); o != "" {
			said[id] = append(said[id], w.label(store.Str(f, "property_id"))+" "+w.label(o))
		}
	}
	for id, i := range at {
		items[i].About = strings.Join(said[id], ", ")
	}
}

// fold settles which entities of the graph are drawn as one. Around a focus only what the walk reaches counts, so a
// handful of numbered neighbours is drawn one by one.
func (b *graphBuild) fold(facts []store.Row) {
	b.folded, b.groups, b.members = b.w.folds(b.q.unfold), map[string]store.Row{}, map[string]map[string]bool{}
	if len(b.q.focus) == 0 {
		return
	}
	reach, n := b.reach(facts), map[string]int{}
	for id, cid := range b.folded {
		if reach[id] {
			n[cid]++
		}
	}
	for id, cid := range b.folded {
		if b.keep[id] || !reach[id] || n[cid] < foldFrom {
			delete(b.folded, id)
		}
	}
}

// reach is every entity within the steps of the walk from the focus.
func (b *graphBuild) reach(facts []store.Row) map[string]bool {
	out := basic.SetOf(b.q.focus)
	for range b.q.depth {
		var next []string
		for _, f := range facts {
			s, o := store.Str(f, "subject_id"), store.Str(f, "object_id")
			if out[s] {
				next = append(next, o)
			}
			if out[o] {
				next = append(next, s)
			}
		}
		for _, id := range next {
			out[id] = true
		}
	}
	return out
}

// home is the node an entity is drawn as: itself, or the one that stands for its class.
func (b *graphBuild) home(id string) string {
	cid := b.folded[id]
	if cid == "" {
		return id
	}
	g := foldID + cid
	if b.members[g] == nil {
		b.members[g] = map[string]bool{}
	}
	b.members[g][id] = true
	b.groups[g] = store.Row{"id": g, "class_id": cid}
	return g
}

// entity is the row behind a node, one made up for a node that stands for many.
func (b *graphBuild) entity(id string) store.Row {
	g := b.groups[id]
	if g == nil {
		return b.w.c.Entities[id]
	}
	g["name"] = fmt.Sprintf("%s (%d)", b.w.label(g["class_id"]), len(b.members[id]))
	return g
}

// linkedFacts keeps the facts that link two things.
func linkedFacts(rows []store.Row) []store.Row {
	return slices.DeleteFunc(rows, func(f store.Row) bool { return store.Str(f, "object_id") == "" })
}

// The change set, source and search screens of the workbench: change sets with their op counts and sentences,
// the document list and one document with its highlighted evidence and mentions, and the quick search.

// listChanges answers ListChanges: the latest hundred change sets with their op counts.
func (g *API) listChanges(ctx context.Context, reg *registry.Store, _ *registryv1.ListChangesRequest) (any, error) {
	sets, err := reg.St.Rows(ctx, registry.ChangeSets, store.Query{Order: []expr.Order{expr.Desc("created_at")},
		Limit: 100})
	if err != nil {
		return nil, err
	}
	ops, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{})
	if err != nil {
		return nil, err
	}
	by := map[string]*counter{}
	for _, o := range ops {
		id := store.Str(o, "changeset_id")
		if by[id] == nil {
			by[id] = &counter{}
		}
		by[id].add(store.Str(o, "status"))
	}
	out := make([]map[string]any, 0, len(sets))
	for _, cs := range sets {
		m := map[string]any{}
		for _, k := range []string{"id", "status", "kind", "author", "base_version", "version_after", "rationale",
			"created_at", "decided_at"} {
			m[k] = cs[k]
		}
		cnt := by[store.Str(cs, "id")]
		if cnt == nil {
			cnt = &counter{}
		}
		n := 0
		for _, v := range cnt.n {
			n += v
		}
		m["ops"], m["op_count"] = cnt.dict(), n
		out = append(out, m)
	}
	return out, nil
}

// getChange answers GetChange: a change set with each op worded.
func (g *API) getChange(ctx context.Context, w *wb, m *registryv1.GetChangeRequest) (any, error) {
	id := m.GetId()
	cs, err := w.reg.St.Get(ctx, registry.ChangeSets, id)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFoundErr(id)
	}
	rows, err := w.regRows(registry.ChangeOps, expr.Eq("changeset_id", id), expr.Asc("idx"))
	if err != nil {
		return nil, err
	}
	names := opNames(rows)
	lab := func(x any) string {
		got := w.label(x)
		if s, ok := x.(string); ok && got == s {
			if n, ok := names[s]; ok {
				return n
			}
		}
		return got
	}
	docs, err := w.docs()
	if err != nil {
		return nil, err
	}
	ops := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		ops = append(ops, w.changeOp(r, lab, docs))
	}
	out := withScope(ctx, cs)
	out["ops"] = ops
	return out, nil
}

// opNames are the labels the ops of a change set give the ids they make.
func opNames(rows []store.Row) map[string]string {
	names := map[string]string{}
	for _, r := range rows {
		op := store.Map(r, "op")
		if id := basic.String(op["id"]); id != "" {
			names[id] = basic.String(op["label"])
		}
		into, _ := op["into"].([]any)
		for _, p := range into {
			m, _ := p.(map[string]any)
			names[basic.String(m["id"])] = basic.String(m["label"])
		}
	}
	return names
}

// changeOp is one op of a change set as the review screen shows it.
func (w *wb) changeOp(r store.Row, lab labeler, docs map[string]store.Row) map[string]any {
	op := store.Map(r, "op")
	target := firstOf(op, "id", "target", "source")
	var kind any
	if s, ok := target.(string); ok {
		switch w.o.Get(s).(type) {
		case *registry.ClassDef:
			kind = "class"
		case *registry.PropertyDef:
			kind = "property"
		}
	}
	return map[string]any{"id": r["id"], "op": op, "text": describeOp(op, lab), "status": r["status"],
		"confidence": r["confidence"], "support": r["support"], "reason": r["reason"], "note": r["note"],
		"target": target, "target_kind": kind, "evidence": withTitles(r["evidence"], docs, 3)}
}

// listSources answers ListSources.
func (g *API) listSources(ctx context.Context, m *knowledgev1.ListSourcesRequest) (any, error) {
	offset := int(m.GetOffset())
	limit := cmp.Or(int(m.GetLimit()), 50)
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	return w.documents(m.GetQ(), m.GetSourceType(), offset, min(limit, 500))
}

// docCounts are the facts and entities each document backs.
func (w *wb) docCounts() (map[string]map[string]bool, map[string]map[string]bool, error) {
	add := func(m map[string]map[string]bool, k, v string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	evs, err := w.rows(knowledge.Evidence, expr.Eq("target_kind", "assertion"))
	if err != nil {
		return nil, nil, err
	}
	facts, ents := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, e := range evs {
		add(facts, store.Str(e, "doc_id"), store.Str(e, "target_id"))
	}
	ms, err := w.rows(knowledge.Mentions, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		add(ents, store.Str(m, "doc_id"), store.Str(m, "entity_id"))
	}
	return facts, ents, nil
}

// documentPage is one page of the document list, and how many documents each source type has.
type documentPage struct {
	Total  int              `json:"total"`
	Items  []listedDocument `json:"items"`
	Facets struct {
		SourceType map[string]int `json:"source_type"`
	} `json:"facets"`
}

// listedDocument is one document of the list, with how many facts and entities cite it.
type listedDocument struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	SourceType string     `json:"source_type"`
	SourceRef  string     `json:"source_ref"`
	Revision   int        `json:"revision"`
	Date       any        `json:"date"`
	Length     int        `json:"length"`
	Snippet    basic.Text `json:"snippet"`
	Facts      int        `json:"facts"`
	Entities   int        `json:"entities"`
}

// documents is the document list, newest date first, with its source type facet.
func (w *wb) documents(q, sourceType string, offset, limit int) (*documentPage, error) {
	facts, ents, err := w.docCounts()
	if err != nil {
		return nil, err
	}
	all, err := w.g.d.Docs.List(w.ctx, documents.Query{SourceType: sourceType, Current: true, Order: documents.Newest,
		Body: true})
	if err != nil {
		return nil, err
	}
	ql := strings.TrimSpace(strings.ToLower(q))
	rows := []listedDocument{}
	types := &counter{}
	for _, d := range all {
		row, ok := docRow(d, ql)
		if !ok {
			continue
		}
		row.Facts, row.Entities = len(facts[d.ID]), len(ents[d.ID])
		rows = append(rows, row)
		types.add(row.SourceType)
	}
	slices.SortStableFunc(rows, func(a, b listedDocument) int {
		return cmp.Or(cmp.Compare(basic.String(b.Date), basic.String(a.Date)), cmp.Compare(b.Title, a.Title))
	})
	out := &documentPage{Total: len(rows), Items: page(rows, offset, limit)}
	out.Facets.SourceType = types.dict()
	return out, nil
}

// docRow is one document of the list, with a snippet around the query, false when the query misses it.
func docRow(d documents.Document, ql string) (listedDocument, bool) {
	body := []rune(d.Body)
	row := listedDocument{ID: d.ID, Title: d.Name(), SourceType: d.SourceType, SourceRef: d.SourceRef,
		Revision: d.Revision, Date: d.Meta["date"], Length: len(body)}
	if ql == "" {
		return row, true
	}
	pos := runeIndex(strings.ToLower(d.Body), ql)
	if pos < 0 {
		return row, strings.Contains(strings.ToLower(d.Title), ql)
	}
	row.Snippet = basic.Text(strings.ReplaceAll(string(body[max(0, pos-60):min(len(body), pos+120)]), "\n", " "))
	return row, true
}

// runeIndex is the index in runes of a substring, -1 when absent.
func runeIndex(s, sub string) int {
	before, _, ok := strings.Cut(s, sub)
	if !ok {
		return -1
	}
	return len([]rune(before))
}

// getSource answers GetSource.
func (g *API) getSource(ctx context.Context, w *wb, m *knowledgev1.GetSourceRequest) (any, error) {
	id := m.GetId()
	d, err := g.d.Docs.Get(ctx, id)
	if errors.Is(err, documents.ErrNotFound) {
		return nil, notFoundErr(id)
	}
	if err != nil {
		return nil, err
	}
	return w.document(d)
}

// document is one document with its segments, evidence spans, mentions, facts and unmapped words.
func (w *wb) document(d *documents.Document) (map[string]any, error) {
	id := d.ID
	spans, facts, err := w.docEvidence(id)
	if err != nil {
		return nil, err
	}
	mentions, err := w.docMentions(id)
	if err != nil {
		return nil, err
	}
	um, err := w.g.unmapped(w.ctx, id)
	if err != nil {
		return nil, err
	}
	unmapped := []map[string]any{}
	for _, u := range um {
		unmapped = append(unmapped, map[string]any{"label": u["label"], "kind": u["kind"], "context": u["context"]})
	}
	return map[string]any{"id": id, "title": d.Name(), "source_type": d.SourceType, "source_ref": d.SourceRef,
		"revision": d.Revision, "meta": d.Meta, "body": d.Body, "segments": segmentRows(w.ctx, d), "evidence": spans,
		"mentions": mentions, "facts": facts, "unmapped": unmapped}, nil
}

// docEvidence are a document's evidence spans, each with the facts read there, and those facts.
func (w *wb) docEvidence(id string) ([]map[string]any, map[string]knowledge.FactView, error) {
	evs, err := w.rows(knowledge.Evidence, expr.And(expr.Eq("doc_id", id), expr.Eq("target_kind", "assertion")),
		expr.Asc("start"))
	if err != nil {
		return nil, nil, err
	}
	facts := map[string]knowledge.FactView{}
	spans := []map[string]any{}
	if len(evs) == 0 {
		return spans, facts, nil
	}
	ids := make([]string, 0, len(evs))
	for _, e := range evs {
		ids = append(ids, store.Str(e, "target_id"))
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, nil, err
	}
	for _, a := range rows {
		facts[store.Str(a, "id")] = w.c.Fact(a)
	}
	type key struct{ s, e int64 }
	at := map[key][]any{}
	var order []key
	for _, e := range evs {
		k, t := key{store.Int(e, "start"), store.Int(e, "end")}, store.Str(e, "target_id")
		if _, ok := facts[t]; !ok || slices.Contains(strList(at[k]), t) {
			continue
		}
		if at[k] == nil {
			order = append(order, k)
		}
		at[k] = append(at[k], t)
	}
	sort.Slice(order, func(i, j int) bool {
		return order[i].s < order[j].s || (order[i].s == order[j].s && order[i].e < order[j].e)
	})
	for _, k := range order {
		spans = append(spans, map[string]any{"start": k.s, "end": k.e, "facts": at[k]})
	}
	return spans, facts, nil
}

// docMentions are the places a document names an entity.
func (w *wb) docMentions(id string) ([]map[string]any, error) {
	ms, err := w.rows(knowledge.Mentions, expr.Eq("doc_id", id), expr.Asc("start"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, m := range ms {
		if e := w.c.Resolve(store.Str(m, "entity_id")); e != nil {
			out = append(out, map[string]any{"start": m["start"], "end": m["end"], "entity_id": e["id"],
				"name": e["name"], "class_id": e["class_id"]})
		}
	}
	return out, nil
}

// quickHits is what the quick search finds, the best six of each kind.
type quickHits struct {
	Classes    []quickHit       `json:"classes"`
	Properties []quickHit       `json:"properties"`
	Entities   []quickHit       `json:"entities"`
	Facts      []listedFact     `json:"facts"`
	Documents  []listedDocument `json:"documents"`
}

// quickHit is one class, property or entity that the quick search found.
type quickHit struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
}

// searchAll answers SearchAll: the best classes, properties, entities, facts and documents for a query.
func (g *API) searchAll(ctx context.Context, m *workbenchv1.SearchAllRequest) (any, error) {
	ql := strings.TrimSpace(strings.ToLower(m.GetQ()))
	if ql == "" {
		return &quickHits{Classes: []quickHit{}, Properties: []quickHit{}, Entities: []quickHit{},
			Facts: []listedFact{}, Documents: []listedDocument{}}, nil
	}
	most, err := kset.SearchTimeout(ctx, m.GetTimeoutMs())
	if err != nil {
		return nil, err
	}
	ctx, stop := fault.Within(ctx, most, "The search")
	defer stop()
	hits, err := g.quick(ctx, m.GetQ(), ql)
	return hits, fault.InTime(ctx, err)
}

// quick finds the best of each kind by names, values and the words of the sources.
func (g *API) quick(ctx context.Context, asked, ql string) (*quickHits, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	var cls, prp, ent []ranked
	for _, cl := range w.o.ActiveClasses() {
		if r := rank(ql, cl.Label, cl.Aliases); r >= 0 {
			cls = append(cls, ranked{r, quickHit{cl.ID, cl.Label, cl.Definition}})
		}
	}
	for _, p := range w.o.ActiveProperties("") {
		if r := rank(ql, p.Label, p.Aliases); r >= 0 {
			hint := basic.String(w.className(p.Domain)) + " to " + p.Range
			if cl, ok := w.o.Classes[p.Range]; ok {
				hint = basic.String(w.className(p.Domain)) + " to " + cl.Label
			}
			prp = append(prp, ranked{r, quickHit{p.ID, p.Label, hint}})
		}
	}
	for _, e := range w.ents {
		if store.Str(e, "status") != "active" {
			continue
		}
		if r := rank(ql, store.Str(e, "name"), strList(e["aliases"])); r >= 0 {
			ent = append(ent, ranked{r, quickHit{store.Str(e, "id"), store.Str(e, "name"),
				basic.String(w.className(store.Str(e, "class_id")))}})
		}
	}
	facts, err := w.facts(factQuery{q: asked, state: "live", sort: "-confidence", limit: 6, usable: true})
	if err != nil {
		return nil, err
	}
	docs, err := w.documents(asked, "", 0, 6)
	if err != nil {
		return nil, err
	}
	return &quickHits{Classes: top(cls), Properties: top(prp), Entities: top(ent), Facts: facts.Items,
		Documents: docs.Items}, nil
}

// ranked is a search hit with its rank.
type ranked struct {
	rank int
	hit  quickHit
}

// rank is 0 for an exact name, 1 for a prefix, 2 for a substring, -1 for no match.
func rank(ql, label string, aliases []string) int {
	names := append([]string{strings.ToLower(label)}, aliases...)
	best := -1
	for i, n := range names {
		if i > 0 {
			n = strings.ToLower(n)
		}
		r := -1
		switch {
		case n == ql:
			r = 0
		case strings.HasPrefix(n, ql):
			r = 1
		case strings.Contains(n, ql):
			r = 2
		}
		if r >= 0 && (best < 0 || r < best) {
			best = r
		}
	}
	return best
}

// top is the six best hits by rank, then label.
func top(rows []ranked) []quickHit {
	slices.SortStableFunc(rows, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank),
			cmp.Compare(strings.ToLower(a.hit.Label), strings.ToLower(b.hit.Label)))
	})
	out := []quickHit{}
	for _, r := range page(rows, 0, 6) {
		out = append(out, r.hit)
	}
	return out
}

// Documents as the calls show them. They come from the document store as typed values, and leave as the JSON
// objects the workbench reads, with the state that the knowledge layer keeps of them.

// documentRow is a document as a JSON object.
func documentRow(d documents.Document) store.Row {
	meta := d.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	return store.Row{"id": d.ID, "source_type": d.SourceType, "source_ref": d.SourceRef, "title": d.Title,
		"revision": d.Revision, "body": d.Body, "meta": meta, "created_at": d.CreatedAt}
}

// segmentRows are the segments of a document as JSON objects.
func segmentRows(ctx context.Context, d *documents.Document) []map[string]any {
	out := make([]map[string]any, len(d.Segments))
	for i, s := range d.Segments {
		out[i] = withScope(ctx, store.Row{"id": s.ID, "doc_id": d.ID, "idx": s.Idx, "start": s.Start, "end": s.End,
			"kind": s.Kind, "speaker": basic.OrNil(s.Speaker), "role": basic.OrNil(s.Role),
			"heading": basic.OrNil(s.Heading), "t_start": basic.OrNil(s.TStart), "meta": s.Meta})
	}
	return out
}

// SPARQL over the knowledge base: one question at a point in time (the call RunSparql).

// routeRows is how many rows an answer returns.
const routeRows = 1000

// runSparql answers RunSparql.
func (g *API) runSparql(ctx context.Context, m *knowledgev1.RunSparqlRequest) (any, error) {
	if m.GetQuery() == "" {
		return nil, fault.Invalid("query is required")
	}
	a, err := g.d.SPARQL(ctx, m.GetQuery(), m.GetHistory())
	if errors.Is(err, fault.ErrInvalid) {
		return nil, fault.Invalid("%s", rdf.QueryMessage(err, 400))
	}
	if err != nil {
		return nil, err
	}
	return answerJSON(a, routeRows), nil
}

// answerJSON is an answer as callers read it, with at most limit rows.
func answerJSON(a *rdf.Answer, limit int) map[string]any {
	if a.Ask {
		return map[string]any{"ask": a.Yes}
	}
	return map[string]any{"vars": a.Vars, "rows": a.Rows[:min(len(a.Rows), limit)]}
}
