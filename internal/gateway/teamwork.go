// The rest of the team routes (team.py): the work queue, the conflicts screen, quality, saved views, the
// glossary, discussions in one place, the full inbox and managing people.

package gateway

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// teamWorkRoutes registers the team routes beyond the basics.
func (g *Gateway) teamWorkRoutes() {
	g.handle("POST /ui/team/members", g.addMember)
	g.handle("PATCH /ui/team/members/{id}", g.patchMember)
	g.handle("POST /ui/team/members/{id}/token", g.rotateToken)
	g.handle("GET /ui/team/discussions", g.discussionsRoute)
	g.handle("GET /ui/team/activity", g.activity)
	g.handle("GET /ui/team/queue", g.teamQueue)
	g.handle("GET /ui/team/conflicts", g.conflicts)
	g.handle("GET /ui/team/compare", g.compare)
	g.handle("GET /ui/team/quality", g.quality)
	g.handle("GET /ui/team/views", g.views)
	g.handle("POST /ui/team/views", g.saveView)
	g.handle("DELETE /ui/team/views/{id}", g.deleteView)
	g.handle("GET /ui/team/proposals", g.proposals)
	g.handle("POST /ui/team/proposals/draft", g.draft)
	g.handle("POST /ui/team/proposals", g.propose)
	g.handle("GET /ui/team/proposals/{id}", g.proposal)
	g.handle("POST /ui/team/proposals/{id}/vote", g.vote)
	g.handle("POST /ui/team/proposals/{id}/{action}", g.decideProposal)
	g.handle("GET /ui/team/glossary", g.glossary)
	g.handle("GET /ui/team/export/{what}", g.exportList)
}

// describer names targets for one request, documents included.
type describer struct {
	c *call
	g *Gateway
	f func(kind, id string) (string, string, error)
}

// newDescriber reads the graph once for naming targets.
func (g *Gateway) newDescriber(c *call, r *review.Review) (*describer, error) {
	f, err := r.Describer(c.ctx)
	if err != nil {
		return nil, err
	}
	return &describer{c: c, g: g, f: f}, nil
}

// of is the label and link of a target.
func (d *describer) of(kind, id string) (string, string, error) {
	if kind != "document" {
		return d.f(kind, id)
	}
	in, err := d.g.D.G(d.c.ctx)
	if err != nil {
		return "", "", err
	}
	doc, err := in.Store().Get(d.c.ctx, ingest.Documents, id)
	if err != nil || doc == nil {
		return id, "#/sources/" + id, err
	}
	title := store.Str(doc, "title")
	if title == "" {
		title = store.Str(doc, "source_ref")
	}
	return title, "#/sources/" + id, nil
}

// addMember answers POST /ui/team/members.
func (g *Gateway) addMember(c *call) (any, error) {
	body := struct {
		Name  string `json:"name"`
		Role  string `json:"role"`
		Email string `json:"email"`
	}{Role: "curator"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	m, err := r.AddMember(c.ctx, body.Name, body.Role, body.Email, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": m["id"], "name": m["name"], "role": m["role"],
		"token": m["token"]}}, nil
}

// patchMember answers PATCH /ui/team/members/{id}.
func (g *Gateway) patchMember(c *call) (any, error) {
	var body review.MemberPatch
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.PatchMember(c.ctx, c.path("id"), body, c.actor()); err != nil {
		return nil, err
	}
	out := map[string]any{"id": c.path("id")}
	if body.Role != nil {
		out["role"] = *body.Role
	}
	if body.Active != nil {
		out["active"] = *body.Active
	}
	if body.Email != nil {
		out["email"] = *body.Email
	}
	return out, nil
}

// rotateToken answers POST /ui/team/members/{id}/token.
func (g *Gateway) rotateToken(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	m, err := r.Store().Get(c.ctx, review.Members, c.path("id"))
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, status(http.StatusNotFound, "not found: '%s'", c.path("id"))
	}
	tok, err := r.RotateToken(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "name": m["name"], "token": tok}, nil
}

// thread is one discussion as the discussions screen lists it.
type thread struct {
	m        map[string]any
	people   map[string]bool
	mentions map[string]bool
}

// discussions lists the threads in a state (open, resolved, all), only the actor's with who=me, latest first.
func (g *Gateway) discussions(c *call, r *review.Review, state, who, actor string) (map[string]any, error) {
	rows, err := r.Store().Rows(c.ctx, review.Comments, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(c, r)
	if err != nil {
		return nil, err
	}
	threads := map[string]*thread{}
	var order []string
	for _, cm := range rows {
		if store.Str(cm, "id") != store.Str(cm, "thread_id") {
			continue
		}
		label, link, err := d.of(store.Str(cm, "target_kind"), store.Str(cm, "target_id"))
		if err != nil {
			return nil, err
		}
		id := store.Str(cm, "id")
		threads[id] = &thread{m: map[string]any{"id": id, "target_kind": cm["target_kind"],
			"target_id": cm["target_id"], "label": label, "link": link, "resolved": store.Bool(cm, "resolved"),
			"author": cm["author"], "body": cm["body"], "created_at": cm["created_at"], "replies": 0,
			"last_at": cm["created_at"], "last_by": cm["author"]},
			people: map[string]bool{store.Str(cm, "author"): true}, mentions: setOf(store.Strings(cm, "mentions"))}
		order = append(order, id)
	}
	for _, cm := range rows {
		t := threads[store.Str(cm, "thread_id")]
		if t == nil || store.Str(cm, "id") == t.m["id"] {
			continue
		}
		t.m["replies"] = t.m["replies"].(int) + 1
		t.m["last_at"], t.m["last_by"] = cm["created_at"], cm["author"]
		t.people[store.Str(cm, "author")] = true
		for _, x := range store.Strings(cm, "mentions") {
			t.mentions[x] = true
		}
	}
	return threadList(threads, order, state, who, actor), nil
}

// threadList filters and orders the threads, with how many are open and resolved.
func threadList(threads map[string]*thread, order []string, state, who, actor string) map[string]any {
	counts := map[string]any{}
	out := []map[string]any{}
	for _, id := range order {
		t := threads[id]
		res := t.m["resolved"].(bool)
		k := map[bool]string{true: "resolved", false: "open"}[res]
		counts[k] = intOr(counts[k]) + 1
		mine := t.people[actor] || t.mentions[actor]
		if (state == "open" && res) || (state == "resolved" && !res) || (who == "me" && !mine) {
			continue
		}
		m := map[string]any{}
		for k, v := range t.m {
			m[k] = v
		}
		m["people"], m["mentions"] = sortedKeys(t.people), sortedKeys(t.mentions)
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return str(out[i]["last_at"]) > str(out[j]["last_at"]) })
	return map[string]any{"items": out, "counts": counts}
}

// sortedKeys lists a set in order.
func sortedKeys(s map[string]bool) []string {
	out := make([]string, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// discussionsRoute answers GET /ui/team/discussions.
func (g *Gateway) discussionsRoute(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return g.discussions(c, r, c.q("state", "open"), c.q("who_", ""), c.actor())
}

// inbox answers GET /ui/team/inbox: notifications, assigned work, owned classes with what is left to check in
// them, the actor's open discussions and the open proposals the actor may decide or wrote.
func (g *Gateway) inbox(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	actor := c.actor()
	notes, err := r.Notifications(c.ctx, actor)
	if err != nil {
		return nil, err
	}
	notes = page(notes, 0, 60)
	unread := 0
	shown := make([]map[string]any, 0, len(notes))
	for _, n := range notes {
		if !store.Bool(n, "read") {
			unread++
		}
		shown = append(shown, withScope(c.ctx, n))
	}
	work, err := g.assignedTo(c, r, actor)
	if err != nil {
		return nil, err
	}
	owned, err := g.ownedWork(c, r, actor)
	if err != nil {
		return nil, err
	}
	talks, err := g.discussions(c, r, "open", "me", actor)
	if err != nil {
		return nil, err
	}
	props, err := g.inboxProposals(c, r, actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"notifications": shown, "unread": unread, "assigned": work, "owned": owned,
		"discussions": talks["items"], "proposals": props}, nil
}

// assignedTo is the open work assigned to the actor, each with its label and link.
func (g *Gateway) assignedTo(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(c, r)
	if err != nil {
		return nil, err
	}
	work := []map[string]any{}
	for _, a := range open {
		if store.Str(a, "assignee") != actor {
			continue
		}
		label, link, err := d.of(store.Str(a, "target_kind"), store.Str(a, "target_id"))
		if err != nil {
			return nil, err
		}
		work = append(work, map[string]any{"id": a["id"], "target_kind": a["target_kind"],
			"target_id": a["target_id"], "label": label, "link": link, "note": a["note"],
			"by": a["assigned_by"], "at": a["created_at"]})
	}
	return work, nil
}

// ownedWork lists the accepted classes the actor owns with their unreviewed entities and facts.
func (g *Gateway) ownedWork(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	own, err := r.OwnerMap(c.ctx, w.o)
	if err != nil {
		return nil, err
	}
	var mine []string
	for cid, who := range own {
		if cl, ok := w.o.Classes[cid]; ok && who == actor && cl.Status == "accepted" {
			mine = append(mine, cid)
		}
	}
	if len(mine) == 0 {
		return []map[string]any{}, nil
	}
	ents, facts, err := w.unreviewedIn(setOf(mine))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(mine, func(i, j int) bool { return w.o.Classes[mine[i]].Label < w.o.Classes[mine[j]].Label })
	out := []map[string]any{}
	for _, cid := range mine {
		out = append(out, map[string]any{"id": cid, "label": w.o.Classes[cid].Label, "entities": ents[cid],
			"facts": facts[cid], "review": w.elementReview(cid, w.o.Classes[cid].Origin)})
	}
	return out, nil
}

// unreviewedIn counts the unreviewed active entities and live facts of each class in a set.
func (w *wb) unreviewedIn(classes map[string]bool) (map[string]int, map[string]int, error) {
	ents, facts := map[string]int{}, map[string]int{}
	for _, e := range w.c.Ents {
		if store.Str(e, "status") == "active" && classes[store.Str(e, "class_id")] && w.tagOf(e) == "UNREVIEWED" {
			ents[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, nil, err
	}
	for _, a := range rows {
		s := knowledgeResolve(w, store.Str(a, "subject_id"))
		if s != nil && classes[store.Str(s, "class_id")] && w.tagOf(a) == "UNREVIEWED" {
			facts[store.Str(s, "class_id")]++
		}
	}
	return ents, facts, nil
}

// elementReview is the review tag of a class or property: its tag, else REVIEWED when a person or the seed made it.
func (w *wb) elementReview(id, origin string) string {
	if t, ok := w.c.Tags[id]; ok && t != "" {
		return t
	}
	if origin == "human" || origin == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// inboxProposals are the open proposals a steward may decide, or the actor wrote.
func (g *Gateway) inboxProposals(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	me, err := meOf(c, r, actor)
	if err != nil {
		return nil, err
	}
	steward := me["can"].(map[string]any)["steward"].(bool)
	all, err := proposalList(c, r, "open")
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, p := range all {
		if steward || p["author"] == actor {
			out = append(out, p)
		}
	}
	return out, nil
}

// teamQueue answers GET /ui/team/queue.
func (g *Gateway) teamQueue(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 25)
	if err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	res, err := r.WorkQueue(c.ctx, review.QueueQuery{Actor: c.actor(), Scope: c.q("scope", "all"),
		Kind: c.q("kind", ""), Offset: offset, Limit: min(limit, 200), Order: c.q("order", "active")})
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for _, it := range res.Items {
		items = append(items, queueItemJSON(it))
	}
	facets := map[string]any{}
	for k, n := range res.Facets {
		facets[k] = n
	}
	var learned any
	if res.Learned != nil {
		learned = res.Learned
	}
	return map[string]any{"total": res.Total, "items": items, "facets": map[string]any{"kind": facets},
		"order": res.Order, "learned": learned}, nil
}

// queueItemJSON is a queue item as team.work_queue returns it.
func queueItemJSON(it *review.QueueItem) map[string]any {
	m := map[string]any{"kind": it.Kind, "id": it.ID, "score": it.Score, "reasons": orNoStrings(it.Reasons),
		"assignee": nilIfEmpty(it.Assignee), "owner": nilIfEmpty(it.Owner), "parts": it.Parts}
	for k, v := range it.Detail {
		m[k] = v
	}
	if it.Learn != nil {
		m["spot"], m["learn"] = it.Spot, it.Learn
	}
	return m
}

// orNoStrings keeps a nil list as an empty one.
func orNoStrings(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// quality answers GET /ui/team/quality.
func (g *Gateway) quality(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Quality(c.ctx)
}

// views answers GET /ui/team/views.
func (g *Gateway) views(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Views(c.ctx, c.actor())
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		out = append(out, withScope(c.ctx, v))
	}
	return out, nil
}

// saveView answers POST /ui/team/views.
func (g *Gateway) saveView(c *call) (any, error) {
	var body struct {
		Name   string         `json:"name"`
		View   string         `json:"view"`
		Query  map[string]any `json:"query"`
		Shared bool           `json:"shared"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	id, err := r.SaveView(c.ctx, body.Name, body.View, body.Query, body.Shared, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": id}}, nil
}

// deleteView answers DELETE /ui/team/views/{id}.
func (g *Gateway) deleteView(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	me, err := meOf(c, r, c.actor())
	if err != nil {
		return nil, err
	}
	steward := me["can"].(map[string]any)["steward"].(bool)
	if err := r.DeleteView(c.ctx, c.path("id"), c.actor(), steward); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": c.path("id")}, nil
}

// glossary answers GET /ui/team/glossary.
func (g *Gateway) glossary(c *call) (any, error) {
	return g.glossaryTerms(c)
}

// glossaryTerms lists every active class and property as a term, by label.
func (g *Gateway) glossaryTerms(c *call) ([]map[string]any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	own, err := w.r.OwnerMap(c.ctx, w.o)
	if err != nil {
		return nil, err
	}
	inst, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	marks, err := g.marks(c)
	if err != nil {
		return nil, err
	}
	talk := marks.(map[string]map[string]any)
	out := []map[string]any{}
	for _, cl := range w.o.ActiveClasses() {
		ctxt := "top-level class"
		if cl.Parent != nil && *cl.Parent != "" {
			ctxt = "a kind of " + w.classLabel(*cl.Parent)
		}
		out = append(out, term(w, cl.ID, "class", cl.Label, cl.Definition, cl.Aliases, cl.Examples, cl.Locked,
			cl.Origin, inst[cl.ID], ctxt, own, talk))
	}
	for _, p := range w.o.ActiveProperties("") {
		card := "many values"
		if p.Cardinality == "one" {
			card = "one value"
		}
		ctxt := w.classLabel(p.Domain) + " to " + w.classLabel(p.Range) + ", " + card
		out = append(out, term(w, p.ID, "property", p.Label, p.Definition, p.Aliases, nil, p.Locked, p.Origin,
			facts[p.ID], ctxt, own, talk))
	}
	sort.SliceStable(out, func(i, j int) bool { return lower(str(out[i]["label"])) < lower(str(out[j]["label"])) })
	return out, nil
}

// term is one glossary entry.
func term(w *wb, id, kind, label, def string, aliases, examples []string, locked bool, origin string, uses int,
	ctxt string, own map[string]string, talk map[string]map[string]any) map[string]any {
	return map[string]any{"id": id, "kind": kind, "label": label, "definition": def, "aliases": orNoStrings(aliases),
		"examples": orNoStrings(examples), "owner": nilIfEmpty(own[id]), "locked": locked,
		"review": w.elementReview(id, origin), "uses": uses, "open": intOr(talk[id]["open"]), "context": ctxt}
}

// classLabel is a class's label, else the id itself.
func (w *wb) classLabel(id string) string {
	if c, ok := w.o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// uses counts the active entities of each class and the live facts of each property.
func (w *wb) uses() (map[string]int, map[string]int, error) {
	inst := map[string]int{}
	for _, e := range w.c.Ents {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, nil, err
	}
	facts := map[string]int{}
	for _, a := range rows {
		facts[store.Str(a, "property_id")]++
	}
	return inst, facts, nil
}

// activity answers GET /ui/team/activity: one feed of corrections from the op log and the talk around them.
func (g *Gateway) activity(c *call) (any, error) {
	limit, err := c.qint("limit", 80)
	if err != nil {
		return nil, err
	}
	who, kind := c.q("member", ""), c.q("kind", "")
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	if kind == "" || kind == "edits" {
		if out, err = w.editFeed(); err != nil {
			return nil, err
		}
	}
	if kind != "edits" {
		ev, err := w.eventFeed(kind)
		if err != nil {
			return nil, err
		}
		out = append(out, ev...)
	}
	return foldFeed(out, who, min(limit, 300)), nil
}

// editFeed is one line for each folded run of people's corrections.
func (w *wb) editFeed() ([]map[string]any, error) {
	h, err := w.history(histQuery{humansOnly: true, limit: 200})
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, gr := range h["items"].([]map[string]any) {
		entries, _ := gr["entries"].([]map[string]any)
		if len(entries) == 0 {
			continue
		}
		first := entries[0]
		link := "#/history?tab=log&people=1"
		if e := str(first["entity"]); e != "" {
			link = "#/entities/" + e
		} else if gr["layer"] == "tbox" && str(gr["version"]) != "" {
			link = "#/history/" + str(gr["version"])
		}
		text := []rune(str(first["text"]))
		t := ""
		if len(text) > 0 {
			t = strings.ToLower(string(text[:1])) + string(text[1:])
		}
		if n := intOr(gr["count"]); n > 1 {
			t += " and " + pyStr(n-1) + " more"
		}
		out = append(out, map[string]any{"kind": "edit", "actor": gr["author"], "text": t, "link": link,
			"at": gr["at"]})
	}
	return out, nil
}

// eventFeed is the team's events, newest first, at most 200.
func (w *wb) eventFeed(kind string) ([]map[string]any, error) {
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("kind", kind)
	}
	rows, err := w.reviewRows(review.Events, where, expr.Desc("created_at"), expr.Desc("id"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, e := range page(rows, 0, 200) {
		out = append(out, map[string]any{"kind": e["kind"], "actor": e["actor"], "text": e["text"], "link": e["link"],
			"at": e["created_at"]})
	}
	return out, nil
}

// foldFeed orders the feed newest first and folds a run of one person's corrections into one line.
func foldFeed(out []map[string]any, who string, limit int) map[string]any {
	if who != "" {
		kept := []map[string]any{}
		for _, e := range out {
			if e["actor"] == who {
				kept = append(kept, e)
			}
		}
		out = kept
	}
	sort.SliceStable(out, func(i, j int) bool { return str(out[i]["at"]) > str(out[j]["at"]) })
	people := map[string]bool{}
	var feed []map[string]any
	for _, e := range out {
		people[str(e["actor"])] = true
		if n := len(feed); n > 0 && e["kind"] == "edit" && feed[n-1]["kind"] == "edit" &&
			feed[n-1]["actor"] == e["actor"] {
			feed[n-1]["more"] = intOr(feed[n-1]["more"]) + 1
			continue
		}
		cp := map[string]any{}
		for k, v := range e {
			cp[k] = v
		}
		feed = append(feed, cp)
	}
	for _, e := range feed {
		if n := intOr(e["more"]); n > 0 {
			s := ""
			if n > 1 {
				s = "s"
			}
			e["text"] = str(e["text"]) + ", and " + pyStr(n) + " more correction" + s + " before that"
			e["link"] = "#/history?tab=log&people=1"
		}
	}
	return map[string]any{"items": orEmpty(page(feed, 0, limit)), "people": sortedKeys(people)}
}

// sevenDays is the instant seven days ago, as the store writes times.
func sevenDays() string {
	return time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02T15:04:05.000") + "+00:00"
}

// weekCounts count each person's corrections and comments of the last seven days.
func (g *Gateway) weekCounts(c *call, r *review.Review) (map[string]int, map[string]int, error) {
	since := sevenDays()
	acts, err := g.actions(c, r, since)
	if err != nil {
		return nil, nil, err
	}
	done := map[string]int{}
	for _, a := range acts {
		done[a[0]]++
	}
	cs, err := r.Store().Rows(c.ctx, review.Comments, store.Query{Where: expr.Gt("created_at", since)})
	if err != nil {
		return nil, nil, err
	}
	said := map[string]int{}
	for _, cm := range cs {
		said[store.Str(cm, "author")]++
	}
	return done, said, nil
}

// actions are (person, day) for every correction since then: the op logs and the status marks that leave no op.
func (g *Gateway) actions(c *call, r *review.Review, since string) ([][2]string, error) {
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	k, err := g.D.K(c.ctx)
	if err != nil {
		return nil, err
	}
	where := expr.And(expr.Eq("author_kind", "human"), expr.Ge("created_at", since))
	t, err := reg.St.Rows(c.ctx, registry.OpLog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	a, err := k.Store().Rows(c.ctx, knowledge.Oplog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, row := range append(t, a...) {
		out = append(out, [2]string{store.Str(row, "author"), firstN(store.Str(row, "created_at"), 10)})
	}
	tags, err := r.Store().Rows(c.ctx, review.ReviewTags, store.Query{Where: expr.Ge("at", since)})
	if err != nil {
		return nil, err
	}
	for _, tg := range tags {
		if tg["target_kind"] != "fact" || tg["tag"] == "REVIEWED" || tg["tag"] == "UNREVIEWED" {
			out = append(out, [2]string{store.Str(tg, "by"), firstN(store.Str(tg, "at"), 10)})
		}
	}
	kept := out[:0]
	for _, x := range out {
		if x[0] != "" {
			kept = append(kept, x)
		}
	}
	return kept, nil
}

// firstN is the first n bytes of s.
func firstN(s string, n int) string {
	return s[:min(n, len(s))]
}
